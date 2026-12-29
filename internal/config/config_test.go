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
	if time.Duration(u.Timeouts.Tests) != 5*time.Minute || time.Duration(u.Timeouts.Plan) != 30*time.Minute || time.Duration(u.Timeouts.Implement) != time.Hour || u.AuthMode != Subscription || u.MaxParallelAgents != 2 || u.MaxTracksPerTask != 4 {
		t.Fatalf("%+v", u)
	}
	for _, bad := range []string{
		`{"auth_mode": "api_key"}`, `{"claude_extra_args": ["--bare"]}`, `{"claude_extra_args": ["--settings=x"]}`,
		`{"timeouts": {"tests": "0s"}}`, `{"timeouts": {"tests": 5}}`, `{"unknown": 1}`, `{"editor_cmd": []}`, `{} {}`,
		`{"worktree_root": "~/x"}`, `{"max_parallel_tasks": 0}`, `{"max_parallel_agents": 0}`, `{"max_parallel_agents": 2, "max_parallel_tasks": 2}`, `{"max_tracks_per_task": 0}`, `{"max_tracks_per_task": 13}`, `{"sandbox": {"memory": "4"}}`, `{"sandbox": {"cpus": 0}}`,
		`{"timeouts": {"up": "5m"}}`, `{"allow_unsafe_container": true}`, `{"claude_extra_args": ["--add-dir=/"]}`,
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
		`{"test_cmd": "x", "copy_files": [".GIT/config"]}`, `{"test_cmd": "x", "container_features": {}}`,
		`{"test_cmd": "x", "tools": {"node": ""}}`, `{"test_cmd": "x", "tools": {"node": 22}}`, `{"test_cmd": "x", "tools": {"--x": "1"}}`,
		`{"test_cmd": "x", "allow_hosts": ["*"]}`, `{"test_cmd": "x", "allow_hosts": ["*.example.com:443"]}`,
		`{"test_cmd": "x", "allow_hosts": ["10.0.0.1:443"]}`, `{"test_cmd": "x", "allow_hosts": ["[::1]:443"]}`,
		`{"test_cmd": "x", "allow_hosts": ["localhost:80"]}`, `{"test_cmd": "x", "allow_hosts": ["a.localhost:80"]}`,
		`{"test_cmd": "x", "allow_hosts": ["host.docker.internal:80"]}`, `{"test_cmd": "x", "allow_hosts": ["example.com"]}`,
		`{"test_cmd": "x", "allow_hosts": ["example.com:99999"]}`, `{"test_cmd": "x", "allow_hosts": ["a.com:1,b.com:2"]}`,
	} {
		if _, err := ParseRepo([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestRepoKeys(t *testing.T) {
	r, err := ParseRepo([]byte(`{"test_cmd": "npm test", "setup_cmd": "npm ci", "tools": {"node": "22"},
		"allow_hosts": ["repo.example.com:443"], "copy_files": ["config/.env"]}`))
	if err != nil || r.SetupCmd != "npm ci" || r.Tools["node"] != "22" || r.AllowHosts[0] != "repo.example.com:443" {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestCriticalFiles(t *testing.T) {
	r, _ := ParseRepo([]byte(`{"test_cmd": "x"}`))
	got := r.CriticalFiles([]string{"auth/a.go", "src/auth/b/c.go", "src/author.go", "CLAUDE.md", ".flow/config.json", "mise.toml", "main.go"})
	if want := []string{"auth/a.go", "src/auth/b/c.go", "CLAUDE.md", ".flow/config.json", "mise.toml"}; !slices.Equal(got, want) {
		t.Fatal(got)
	}
}
