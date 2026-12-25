package trust

import (
	"reflect"
	"strings"
	"testing"
)

func TestFeatures(t *testing.T) {
	source := func(name, box, cfg string) Source {
		s := Source{Name: name, Files: Snapshot{}}
		if box != "" {
			s.Files[".devcontainer/devcontainer.json"] = File{Data: []byte(`{"features":` + box + `}`)}
		}
		if cfg != "" {
			s.Files[repoConfig] = File{Data: []byte(`{"test_cmd":"x","container_features":` + cfg + `}`)}
		}
		return s
	}
	main := source("api", `{"ghcr.io/f/java:1":{},"./local":{}}`, `{"ghcr.io/f/node:1":{"version":"22"}}`)
	web := source("web", `{"ghcr.io/f/node:1":{"version":"20"},"ghcr.io/f/deno":"2","./own":{},"https://x.test/a.tgz":{},"ghcr.io/f/java:1":{}}`,
		`{"GHCR.io/f/x":{}}`)
	if _, _, err := Features([]Source{main, web}); err == nil || !strings.Contains(err.Error(), "web") {
		t.Fatal(err)
	}
	web.Files[repoConfig] = File{Data: []byte(`{"test_cmd":"x","container_features":{"ghcr.io/f/ruby@sha256:` + strings.Repeat("a", 64) + `":{"version":"3"},"ghcr.io/f/java:2":{"version":"21"}}}`)}
	other := source("tools", `{"ghcr.io/f/deno:2":"2","ghcr.io/f/go:1":{}}`, "")
	got, warnings, err := Features([]Source{main, web, other})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"ghcr.io/f/java:1": map[string]any{}, "./local": map[string]any{},
		"ghcr.io/f/node:1": map[string]any{"version": "22"},
		"ghcr.io/f/ruby@sha256:" + strings.Repeat("a", 64): map[string]any{"version": "3"},
		"ghcr.io/f/deno": "2", "ghcr.io/f/go:1": map[string]any{},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	all := strings.Join(warnings, "\n")
	for _, w := range []string{
		"web: Feature ghcr.io/f/java:2 differs from the one set by api", "web: Feature ghcr.io/f/node:1 differs",
		"web: Feature ./own is not from a registry", "web: Feature https://x.test/a.tgz is not from a registry",
		"tools: Feature ghcr.io/f/deno:2 differs from the one set by web", "tools: Feature ghcr.io/f/go:1 has no version option",
	} {
		if !strings.Contains(all, w) {
			t.Errorf("missing %q in:\n%s", w, all)
		}
	}
	if len(warnings) != 6 {
		t.Errorf("%d warnings:\n%s", len(warnings), all)
	}
	if got, warnings, err := Features([]Source{{Name: "x", Files: Snapshot{}}}); len(got) != 0 || warnings != nil || err != nil {
		t.Fatal(got, warnings, err)
	}
}

func TestFeaturesKeepPins(t *testing.T) {
	pin := "@sha256:" + strings.Repeat("b", 64)
	files := Snapshot{
		".devcontainer/devcontainer.json": {Data: []byte(`{"features":{"ghcr.io/f/node:1":{},"ghcr.io/f/java:1":{},"ghcr.io/f/go:1":{}}}`)},
		dirLock:                           {Data: []byte(`{"features":{"ghcr.io/f/node:1":{"resolved":"ghcr.io/f/node` + pin + `"},"ghcr.io/f/java:1":{"resolved":"ghcr.io/other/java` + pin + `"}}}`)},
	}
	got, _, err := Features([]Source{{Name: "x", Files: files}})
	want := map[string]any{"ghcr.io/f/node" + pin: map[string]any{}, "ghcr.io/f/java:1": map[string]any{}, "ghcr.io/f/go:1": map[string]any{}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal(got, err)
	}
	files[dirLock] = File{Data: []byte("{")}
	if _, _, err := Features([]Source{{Name: "x", Files: files}}); err == nil {
		t.Fatal("a broken lock file was accepted")
	}
}
