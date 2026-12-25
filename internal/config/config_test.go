package config

import (
	"slices"
	"testing"
	"time"
)

func TestParseUser(t *testing.T) {
	u, err := ParseUser([]byte(`{"timeouts": {"tests": "5m"}, "claude_extra_args": ["--model", "opus"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if time.Duration(u.Timeouts.Tests) != 5*time.Minute || time.Duration(u.Timeouts.Implement) != time.Hour || u.AuthMode != Subscription || u.MaxParallelTasks != 2 {
		t.Fatalf("%+v", u)
	}
	for _, bad := range []string{
		`{"auth_mode": "api_key"}`, `{"claude_extra_args": ["--bare"]}`, `{"claude_extra_args": ["--settings=x"]}`,
		`{"timeouts": {"tests": "0s"}}`, `{"timeouts": {"tests": 5}}`, `{"unknown": 1}`, `{"editor_cmd": []}`, `{} {}`,
		`{"worktree_root": "trees"}`, `{"worktree_root": ""}`, `{"max_parallel_tasks": 0}`,
	} {
		if _, err := ParseUser([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestParseRepo(t *testing.T) {
	r, err := ParseRepo([]byte(`{"test_cmd": "make test"}`))
	if err != nil || r.MaxLoops != 2 || len(r.CriticalPathPatterns) != 6 {
		t.Fatalf("%+v %v", r, err)
	}
	for _, bad := range []string{
		``, `{"test_cmd": " "}`, `{"test_cmd": "x", "max_loops": 0}`, `{"test_cmd": "x", "max_loops": 11}`,
		`{"test_cmd": "x", "editor_cmd": ["sh"]}`, `{"test_cmd": "x", "critical_path_patterns": ["a/["]}`,
		`{"test_cmd": "x", "copy_files": ["../x"]}`, `{"test_cmd": "x", "copy_files": ["/x"]}`, `{"test_cmd": "x", "copy_files": [""]}`,
		`{"test_cmd": "x", "copy_files": ["a/../.git/config"]}`,
		`{"test_cmd": "x", "container_features": {"./own": {}}}`, `{"test_cmd": "x", "container_features": {"https://x.test/a.tgz": {}}}`,
		`{"test_cmd": "x", "container_features": {"node": "20"}}`, `{"test_cmd": "x", "container_features": {"owner/repo/node": {}}}`,
		`{"test_cmd": "x", "container_features": {"../../ghcr.io/a/b": {}}}`,
	} {
		if _, err := ParseRepo([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestCriticalFiles(t *testing.T) {
	r, _ := ParseRepo([]byte(`{"test_cmd": "x"}`))
	got := r.CriticalFiles([]string{"auth/a.go", "src/auth/b/c.go", "src/author.go", "CLAUDE.md", ".flow/config.json", "main.go"})
	if want := []string{"auth/a.go", "src/auth/b/c.go", "CLAUDE.md", ".flow/config.json"}; !slices.Equal(got, want) {
		t.Fatal(got)
	}
}
