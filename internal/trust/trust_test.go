package trust

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/prajpold/flow/internal/engine"
)

var _ engine.Trust = Store{}

func setup(t *testing.T, files map[string]string) Store {
	t.Helper()
	s := Store{Dir: filepath.Join(t.TempDir(), "trust"), Workspace: t.TempDir()}
	for name, text := range files {
		put(t, s, name, text)
	}
	return s
}

func put(t *testing.T, s Store, name, text string) {
	t.Helper()
	path := filepath.Join(s.Workspace, name)
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func approve(t *testing.T, s Store) Snapshot {
	t.Helper()
	now, err := s.Files()
	if err != nil {
		t.Fatal(err)
	}
	hash, err := s.Approve(now)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Check(t.Context(), hash); err != nil {
		t.Fatal(err)
	}
	return now
}

func untrusted(t *testing.T, s Store) {
	t.Helper()
	if _, err := s.Current(t.Context()); !errors.Is(err, engine.ErrUntrusted) {
		t.Fatalf("Current: %v", err)
	}
}

func TestParseJSONC(t *testing.T) {
	got, err := ParseJSONC([]byte("\xef\xbb\xbf" + `{
		// komentarz z "cudzysłowem"
		"url": "http://x//y", /* blok, } */
		"tekst": "\"// nie komentarz\\",
		"lista": [1, 2, /* koniec */ ], // tak
		"przecinek": ",]",
	}`))
	want := map[string]any{"url": "http://x//y", "tekst": `"// nie komentarz\`, "przecinek": ",]"}
	list := got["lista"]
	delete(got, "lista")
	if err != nil || !reflect.DeepEqual(got, want) || len(list.([]any)) != 2 {
		t.Fatal(got, list, err)
	}
	for _, bad := range []string{``, `[]`, `null`, `{"a":1} x`, `{"a":1 /* `, `{"a`, `{,}`, `{"a\`} {
		if bad == `{,}` {
			continue // jsonc-parser też to przyjmuje
		}
		if v, err := ParseJSONC([]byte(bad)); err == nil {
			t.Errorf("przyjęto %q: %v", bad, v)
		}
	}
}

func TestEveryTrustedFileCounts(t *testing.T) {
	files := map[string]string{
		".flow/config.json": `{"test_cmd":"x"}`,
		".devcontainer/devcontainer.json": `{ // compose
			"dockerComposeFile": ["../compose.yml", "extra.yaml"], "service": "app", }`,
		".devcontainer/scripts/post.sh": "echo",
		".devcontainer/extra.yaml":      "services: {db: {image: x}}",
		"compose.yml": `
include: [inc/a.yml, {path: [inc/b.yml], env_file: inc/b.env}]
x-build: &build {context: docker, dockerfile: App.Dockerfile}
services:
  app: {build: *build, env_file: [{path: app.env}]}
  web: {build: ./web, extends: {file: base.yml, service: web}}
`,
		".env": "DIR=/tmp", "app.env": "A=1", "inc/a.yml": "services: {}", "inc/b.yml": "services: {}", "inc/b.env": "B=1",
		"docker/App.Dockerfile": "FROM x", "web/Dockerfile": "FROM y",
		"base.yml": "services: {web: {image: z, build: base}}", "base/Dockerfile": "FROM z",
	}
	s := setup(t, files)
	put(t, s, "kod.go", "package x")
	untrusted(t, s)
	snap := approve(t, s)
	var want []string
	for name := range files {
		want = append(want, name)
	}
	slices.Sort(want)
	if !slices.Equal(snap.names(), want) {
		t.Fatalf("pliki:\n%v\nchcę:\n%v", snap.names(), want)
	}
	put(t, s, "kod.go", "package y")
	if err := s.Check(t.Context(), snap.Fingerprint()); err != nil {
		t.Fatal("zwykły kod wpływa na odcisk", err)
	}
	for name, text := range files {
		put(t, s, name, text+"\n# zmiana")
		untrusted(t, s)
		put(t, s, name, text)
		if err := s.Check(t.Context(), snap.Fingerprint()); err != nil {
			t.Fatal(name, err)
		}
	}
	put(t, s, ".devcontainer/nowy", "")
	untrusted(t, s)
	os.Remove(filepath.Join(s.Workspace, ".devcontainer/nowy"))
	os.Chmod(filepath.Join(s.Workspace, ".devcontainer/scripts/post.sh"), 0o700)
	untrusted(t, s)
}

func TestRejects(t *testing.T) {
	const image = `{"image":"x"}`
	cases := map[string]func(t *testing.T, s Store){
		"brak konfiguracji": func(t *testing.T, s Store) { os.RemoveAll(filepath.Join(s.Workspace, ".devcontainer")) },
		"zły JSON":          func(t *testing.T, s Store) { put(t, s, ".devcontainer/devcontainer.json", "{") },
		"dowiązanie": func(t *testing.T, s Store) {
			os.Symlink("/etc/hosts", filepath.Join(s.Workspace, ".devcontainer/hosts"))
		},
		"dowiązany katalog": func(t *testing.T, s Store) {
			os.Rename(filepath.Join(s.Workspace, ".devcontainer"), filepath.Join(s.Workspace, "inny"))
			os.Symlink("inny", filepath.Join(s.Workspace, ".devcontainer"))
		},
		"potok": func(t *testing.T, s Store) {
			syscall.Mkfifo(filepath.Join(s.Workspace, ".devcontainer/potok"), 0o600)
		},
		"Dockerfile poza projektem": func(t *testing.T, s Store) {
			put(t, s, ".devcontainer/devcontainer.json", `{"build":{"dockerfile":"../../Dockerfile"}}`)
		},
		"Dockerfile ze zmienną": func(t *testing.T, s Store) {
			put(t, s, ".devcontainer/devcontainer.json", `{"build":{"dockerfile":"${localEnv:X}"}}`)
		},
		"brak Dockerfile": func(t *testing.T, s Store) {
			put(t, s, ".devcontainer/devcontainer.json", `{"dockerFile":"Dockerfile"}`)
		},
		"zdalny include": func(t *testing.T, s Store) {
			put(t, s, ".devcontainer/devcontainer.json", `{"dockerComposeFile":"c.yml"}`)
			put(t, s, ".devcontainer/c.yml", "include: ['https://example.com/x.git']")
		},
		"Dockerfile przez dowiązany katalog": func(t *testing.T, s Store) {
			put(t, s, "a/Dockerfile", "FROM x")
			os.Symlink("a", filepath.Join(s.Workspace, "b"))
			put(t, s, ".devcontainer/devcontainer.json", `{"build":{"dockerfile":"../b/Dockerfile"}}`)
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			s := setup(t, map[string]string{".devcontainer/devcontainer.json": image})
			approve(t, s)
			change(t, s)
			if _, err := s.Files(); err == nil {
				t.Fatal("przyjęto")
			}
			untrusted(t, s)
		})
	}
}

// Agent nie zmieni konfiguracji zadania samym plikiem w workspace.
func TestRepoConfigIsApprovedCopy(t *testing.T) {
	s := setup(t, map[string]string{".devcontainer.json": `{"image":"x"}`, ".flow/config.json": "stary"})
	if _, err := s.RepoConfig(t.Context(), "abc"); !errors.Is(err, engine.ErrUntrusted) {
		t.Fatal(err)
	}
	seen, _ := s.Files()
	put(t, s, ".flow/config.json", "podmieniony po obejrzeniu")
	hash, err := s.Approve(seen)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.RepoConfig(t.Context(), hash); string(got) != "stary" || err != nil {
		t.Fatal(string(got), err)
	}
	untrusted(t, s)

	path := filepath.Join(s.Dir, hash, approvedFile)
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatal(info.Mode())
	}
	data, _ := os.ReadFile(path)
	os.WriteFile(path, []byte(strings.Replace(string(data), `"exec":false`, `"exec":true`, 1)), 0o600)
	if _, err := s.Approved(hash); err == nil {
		t.Fatal("przyjęto uszkodzoną kopię")
	}
}

// Agent nie może wrócić do starszej zatwierdzonej wersji, a nowy worktree z tą
// samą treścią nie wymaga zgody.
func TestOldApprovalDoesNotCount(t *testing.T) {
	s := setup(t, map[string]string{".devcontainer.json": `{"image":"luźny"}`})
	old := approve(t, s)
	put(t, s, ".devcontainer.json", `{"image":"nowy"}`)
	now := approve(t, s)
	put(t, s, ".devcontainer.json", `{"image":"luźny"}`)
	if err := s.Check(t.Context(), now.Fingerprint()); !errors.Is(err, engine.ErrUntrusted) {
		t.Fatal(err)
	}
	if err := s.Check(t.Context(), old.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	other := setup(t, map[string]string{".devcontainer.json": `{"image":"nowy"}`})
	other.Dir = s.Dir
	if hash, err := other.Current(t.Context()); err != nil || hash != now.Fingerprint() {
		t.Fatal(hash, err)
	}
}

func TestDiffAndHostAccess(t *testing.T) {
	s := setup(t, map[string]string{
		".devcontainer/devcontainer.json": `{"dockerComposeFile":"c.yml","initializeCommand":"echo host","mounts":["source=/a,target=/b,type=bind"]}`,
		".devcontainer/c.yml":             "services: {app: {image: x, privileged: true, volumes: ['/:/host']}}",
	})
	old, err := s.Files()
	if err != nil {
		t.Fatal(err)
	}
	access, err := old.HostAccess()
	all := strings.Join(access, "\n")
	for _, want := range []string{"initializeCommand", "echo host", "source=/a", "usługa app, privileged", "/:/host"} {
		if err != nil || !strings.Contains(all, want) {
			t.Fatalf("brak %q w %s (%v)", want, all, err)
		}
	}
	if !old.HasInitializeCommand() {
		t.Fatal("initializeCommand")
	}
	diff, err := Diff(t.Context(), nil, old)
	if err != nil || !strings.Contains(diff, "+services:") {
		t.Fatal(diff, err)
	}
	put(t, s, ".devcontainer/c.yml", "services: {app: {image: inny}}")
	now, _ := s.Files()
	diff, err = Diff(t.Context(), old, now)
	if err != nil || !strings.Contains(diff, "+services: {app: {image: inny}}") || strings.Contains(diff, "initializeCommand") {
		t.Fatal(diff, err)
	}
	if diff, err = Diff(t.Context(), now, now); diff != "" || err != nil {
		t.Fatal(diff, err)
	}
}
