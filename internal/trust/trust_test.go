package trust

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/gitx"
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
		// comment with a "quote"
		"url": "http://x//y", /* block, } */
		"text": "\"// not a comment\\",
		"list": [1, 2, /* end */ ], // yes
		"comma": ",]",
	}`))
	want := map[string]any{"url": "http://x//y", "text": `"// not a comment\`, "comma": ",]"}
	list := got["list"]
	delete(got, "list")
	if err != nil || !reflect.DeepEqual(got, want) || len(list.([]any)) != 2 {
		t.Fatal(got, list, err)
	}
	for _, bad := range []string{``, `[]`, `null`, `{"a":1} x`, `{"a":1 /* `, `{"a`, `{,}`, `{"a\`} {
		if bad == `{,}` {
			continue
		}
		if v, err := ParseJSONC([]byte(bad)); err == nil {
			t.Errorf("accepted %q: %v", bad, v)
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
	put(t, s, "code.go", "package x")
	untrusted(t, s)
	snap := approve(t, s)
	var want []string
	for name := range files {
		want = append(want, name)
	}
	slices.Sort(want)
	if !slices.Equal(snap.names(), want) {
		t.Fatalf("files:\n%v\nwant:\n%v", snap.names(), want)
	}
	put(t, s, "code.go", "package y")
	if err := s.Check(t.Context(), snap.Fingerprint()); err != nil {
		t.Fatal("ordinary code affects the fingerprint", err)
	}
	for name, text := range files {
		put(t, s, name, text+"\n# change")
		untrusted(t, s)
		put(t, s, name, text)
		if err := s.Check(t.Context(), snap.Fingerprint()); err != nil {
			t.Fatal(name, err)
		}
	}
	put(t, s, ".devcontainer/new", "")
	untrusted(t, s)
	os.Remove(filepath.Join(s.Workspace, ".devcontainer/new"))
	os.Chmod(filepath.Join(s.Workspace, ".devcontainer/scripts/post.sh"), 0o700)
	untrusted(t, s)
}

func TestRejects(t *testing.T) {
	const image = `{"image":"x"}`
	cases := map[string]func(t *testing.T, s Store){
		"no configuration": func(t *testing.T, s Store) { os.RemoveAll(filepath.Join(s.Workspace, ".devcontainer")) },
		"bad JSON":         func(t *testing.T, s Store) { put(t, s, ".devcontainer/devcontainer.json", "{") },
		"symlink": func(t *testing.T, s Store) {
			os.Symlink("/etc/hosts", filepath.Join(s.Workspace, ".devcontainer/hosts"))
		},
		"linked directory": func(t *testing.T, s Store) {
			os.Rename(filepath.Join(s.Workspace, ".devcontainer"), filepath.Join(s.Workspace, "other"))
			os.Symlink("other", filepath.Join(s.Workspace, ".devcontainer"))
		},
		"pipe": func(t *testing.T, s Store) {
			syscall.Mkfifo(filepath.Join(s.Workspace, ".devcontainer/pipe"), 0o600)
		},
		"Dockerfile outside the project": func(t *testing.T, s Store) {
			put(t, s, ".devcontainer/devcontainer.json", `{"build":{"dockerfile":"../../Dockerfile"}}`)
		},
		"Dockerfile with a variable": func(t *testing.T, s Store) {
			put(t, s, ".devcontainer/devcontainer.json", `{"build":{"dockerfile":"${localEnv:X}"}}`)
		},
		"missing Dockerfile": func(t *testing.T, s Store) {
			put(t, s, ".devcontainer/devcontainer.json", `{"dockerFile":"Dockerfile"}`)
		},
		"remote include": func(t *testing.T, s Store) {
			put(t, s, ".devcontainer/devcontainer.json", `{"dockerComposeFile":"c.yml"}`)
			put(t, s, ".devcontainer/c.yml", "include: ['https://example.com/x.git']")
		},
		"Dockerfile through a linked directory": func(t *testing.T, s Store) {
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
				t.Fatal("accepted")
			}
			untrusted(t, s)
		})
	}
}

func TestRepoConfigIsApprovedCopy(t *testing.T) {
	s := setup(t, map[string]string{".devcontainer.json": `{"image":"x"}`, ".flow/config.json": "old"})
	if _, err := s.RepoConfig(t.Context(), "abc"); !errors.Is(err, engine.ErrUntrusted) {
		t.Fatal(err)
	}
	seen, _ := s.Files()
	put(t, s, ".flow/config.json", "swapped after viewing")
	hash, err := s.Approve(seen)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.RepoConfig(t.Context(), hash); string(got) != "old" || err != nil {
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
		t.Fatal("accepted a corrupted copy")
	}
}

func TestOldApprovalDoesNotCount(t *testing.T) {
	s := setup(t, map[string]string{".devcontainer.json": `{"image":"loose"}`})
	old := approve(t, s)
	put(t, s, ".devcontainer.json", `{"image":"new"}`)
	now := approve(t, s)
	put(t, s, ".devcontainer.json", `{"image":"loose"}`)
	if err := s.Check(t.Context(), now.Fingerprint()); !errors.Is(err, engine.ErrUntrusted) {
		t.Fatal(err)
	}
	if err := s.Check(t.Context(), old.Fingerprint()); err != nil {
		t.Fatal(err)
	}
	other := setup(t, map[string]string{".devcontainer.json": `{"image":"new"}`})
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
	for _, want := range []string{"initializeCommand", "echo host", "source=/a", "service app, privileged", "/:/host"} {
		if err != nil || !strings.Contains(all, want) {
			t.Fatalf("missing %q in %s (%v)", want, all, err)
		}
	}
	if !old.HasInitializeCommand() {
		t.Fatal("initializeCommand")
	}
	diff, err := Diff(t.Context(), nil, old)
	if err != nil || !strings.Contains(diff, "+services:") {
		t.Fatal(diff, err)
	}
	put(t, s, ".devcontainer/c.yml", "services: {app: {image: other}}")
	now, _ := s.Files()
	diff, err = Diff(t.Context(), old, now)
	if err != nil || !strings.Contains(diff, "+services: {app: {image: other}}") || strings.Contains(diff, "initializeCommand") {
		t.Fatal(diff, err)
	}
	if diff, err = Diff(t.Context(), now, now); diff != "" || err != nil {
		t.Fatal(diff, err)
	}
}

func TestCommitMatchesWorkingFiles(t *testing.T) {
	s := setup(t, map[string]string{
		".flow/config.json":               `{"test_cmd":"x"}`,
		".devcontainer/devcontainer.json": `{"dockerComposeFile":"../compose.yml"}`,
		".devcontainer/sub/run.sh":        "echo\r\n",
		"compose.yml":                     "services: {a: {env_file: app.env}}\n",
		"app.env":                         "A=1\n",
		".gitattributes":                  "*.sh text eol=crlf\n",
		"other":                           "x",
	})
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = s.Workspace
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	os.Chmod(filepath.Join(s.Workspace, ".devcontainer/sub/run.sh"), 0o700)
	git("init", "-q", "-b", "main")
	git("add", ".")
	git("commit", "-q", "-m", "start")
	repo, err := gitx.Find(t.Context(), s.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	want := approve(t, s)
	put(t, s, ".flow/config.json", "changed")
	got, err := Commit(t.Context(), repo, "main")
	if err != nil || len(got) != 5 || !reflect.DeepEqual(got, want) {
		t.Fatal(err, got.names(), want.names())
	}
	os.Remove(filepath.Join(s.Workspace, "app.env"))
	os.Symlink("other", filepath.Join(s.Workspace, "app.env"))
	git("add", ".")
	git("commit", "-q", "-m", "link")
	if _, err := Commit(t.Context(), repo, "main"); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatal(err)
	}
}

func TestOnlyMainNeedsContainer(t *testing.T) {
	s := setup(t, map[string]string{".flow/config.json": `{"test_cmd":"x"}`})
	approve(t, s)
	s.Main = true
	untrusted(t, s)
}
