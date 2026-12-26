package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/github"
	"github.com/prajpold/flow/internal/sandbox/sbxtest"
)

func TestMain(m *testing.M) { sbxtest.Main(m) }

type hub struct {
	list []github.Repository
	err  error
}

func (h *hub) Repositories(context.Context) ([]github.Repository, error) { return h.list, h.err }

func (h *hub) Repository(_ context.Context, name string) (github.Repository, error) {
	for _, r := range h.list {
		if r.FullName() == name {
			return r, h.err
		}
	}
	return github.Repository{}, github.ErrNotFound
}

func withGitHub(t *testing.T) (*world, *hub) {
	t.Helper()
	h := newHost(t)
	t.Setenv("HOME", h.home)
	t.Setenv("XDG_CONFIG_HOME", h.home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	remote := filepath.Join(t.TempDir(), "api.git")
	config := []byte("[user]\nname = Test\nemail = test@example.com\n[init]\ndefaultBranch = main\n")
	if err := os.WriteFile(filepath.Join(h.home, ".gitconfig"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `git init -q --bare "$1" && cd "$1" && git update-ref refs/heads/main $(git commit-tree -m start $(git mktree </dev/null))`
	if out, err := exec.Command("sh", "-c", script, "sh", remote).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	hub := &hub{list: []github.Repository{
		{ID: 1, Owner: "me", Name: "api", DefaultBranch: "main", CanPush: true, CloneURL: remote},
		{ID: 2, Owner: "org", Name: "old", DefaultBranch: "main", CanPush: true, Archived: true},
	}}
	h.env.Host.GitHub = hub
	return h, hub
}

func TestRepoAndFiles(t *testing.T) {
	h, hub := withGitHub(t)
	h.want(0, "", "repo", "list")
	h.contains(&h.stdout, "GitHub only   me/api\n", "org/old  (")
	h.want(0, "", "repo", "list", "--local")
	h.contains(&h.stdout, "no repositories")
	h.want(2, "", "repo", "add", "me/none")
	h.want(2, "", "repo", "add", "org/old")
	h.want(0, "", "repo", "add", "me/api")
	h.want(0, "", "repo", "list", "--local", "--json")
	var list repoList
	if err := json.Unmarshal(h.stdout.Bytes(), &list); err != nil || len(list.Repos) != 1 || list.Repos[0].Access != "local" {
		t.Fatal(err, &h.stdout)
	}

	h.want(0, "SECRET=1\n", "files", "set", "--repo", "api", ".env")
	if strings.Contains(h.stdout.String()+h.stderr.String(), "SECRET") {
		t.Fatal("the content is on the screen")
	}
	h.want(2, "x", "files", "set", "--repo", "api", "../x")
	h.want(0, "", "files", "list", "--repo", "me/api")
	h.contains(&h.stdout, ".env\n")
	h.want(0, "", "files", "remove", "--repo", "api", ".env")
	h.want(2, "", "files", "remove", "--repo", "api", ".env")

	h.want(130, "no\n", "repo", "remove", "api")
	h.want(0, "yes\n", "repo", "remove", "api")
	h.want(2, "yes\n", "repo", "remove", "api")

	h.stop()
	hub.err = errors.New("no network")
	if err := os.RemoveAll(h.store().Root); err != nil {
		t.Fatal(err)
	}
	h.want(0, "", "repo", "list")
	h.contains(&h.stderr, "no older list", "no network")
}

func TestDoctor(t *testing.T) {
	h, _ := withGitHub(t)
	fake := sbxtest.New(t)
	h.env.Host.Sbx = fake.CLI()
	h.env.Host.Free = func(string) (uint64, error) { return 100 << 30, nil }
	h.want(0, "", "doctor")
	h.contains(&h.stdout, "ok      Docker login", "ok      git program: /", "Everything is ready")
	h.stop()
	h.env.Host.Sbx.Program = filepath.Join(h.home, "no-sbx")
	h.want(1, "", "doctor")
	h.contains(&h.stdout, "PROBLEM sbx version", "sbx policy init balanced")
}

func TestLoginGitHub(t *testing.T) {
	h, _ := withGitHub(t)
	bin := t.TempDir()
	state := filepath.Join(bin, "scopes")
	script := `#!/bin/sh
case "$1 $2" in
"auth login") echo "$*" >>"` + bin + `/logins"; echo "repo, workflow" >"` + state + `" ;;
*) [ -e "` + state + `" ] || exit 4; printf 'HTTP/2.0 200 OK\r\nX-Oauth-Scopes: %s\r\n\r\n{}' "$(cat "` + state + `")" ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	logins := func() int {
		data, _ := os.ReadFile(filepath.Join(bin, "logins"))
		return strings.Count(string(data), "--scopes workflow")
	}
	h.want(0, "", "login", "github")
	h.contains(&h.stdout, "flow sees 2 repositories")
	h.want(0, "", "login", "github")
	h.contains(&h.stdout, "already logged in", "flow sees 2 repositories")
	if logins() != 1 {
		t.Fatal("logged in again")
	}
	if err := os.WriteFile(state, []byte("repo"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.want(0, "", "login", "github")
	h.contains(&h.stdout, ".github/workflows")
	if logins() != 2 {
		t.Fatal("did not ask for the missing permission")
	}
}
