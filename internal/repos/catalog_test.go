package repos

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/github"
	"github.com/prajpold/flow/internal/state"
)

type fakeGitHub struct {
	list   []github.Repository
	extra  []github.Repository
	err    error
	single int
}

func (f *fakeGitHub) Repositories(context.Context) ([]github.Repository, error) { return f.list, f.err }

func (f *fakeGitHub) Repository(_ context.Context, name string) (github.Repository, error) {
	f.single++
	for _, r := range append(f.list, f.extra...) {
		if r.FullName() == name {
			return r, f.err
		}
	}
	return github.Repository{}, github.ErrNotFound
}

type account struct {
	*testing.T
	Catalog
	hub *fakeGitHub
	now time.Time
	dir string
}

func newAccount(t *testing.T) *account {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	a := &account{T: t, hub: &fakeGitHub{}, dir: t.TempDir(), now: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)}
	a.Catalog = Catalog{Store: state.Store{Root: filepath.Join(a.dir, "state")}, GitHub: a.hub, Now: func() time.Time { return a.now }}
	return a
}

func (a *account) git(dir string, args ...string) string {
	a.T.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=T", "-c", "user.email=t@example.com", "-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		a.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (a *account) repo(id int64, owner, name string, files map[string]string) github.Repository {
	a.T.Helper()
	dir := filepath.Join(a.dir, "hub", owner, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		a.Fatal(err)
	}
	a.git(dir, "init", "-q", "-b", "main")
	a.commit(dir, files)
	r := github.Repository{ID: id, Owner: owner, Name: name, DefaultBranch: "main", CanPush: true, CloneURL: dir}
	a.hub.list = append(a.hub.list, r)
	return r
}

func (a *account) commit(dir string, files map[string]string) {
	a.T.Helper()
	for name, text := range files {
		path := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(path), 0o700)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			a.Fatal(err)
		}
	}
	a.git(dir, "add", "-A")
	a.git(dir, "commit", "-q", "--allow-empty", "-m", "x")
}

func (a *account) refresh() Known {
	a.T.Helper()
	a.now = a.now.Add(time.Minute)
	k, err := a.Refresh(a.Context())
	if err != nil {
		a.Fatal(err)
	}
	return k
}

func (a *account) entries() string {
	a.T.Helper()
	k, err := a.Load()
	if err != nil {
		a.Fatal(err)
	}
	var out []string
	for _, e := range k.Entries() {
		text := e.Label + ": " + string(e.Access)
		if e.Refusal != "" {
			text += " (refused)"
		}
		out = append(out, text)
	}
	return strings.Join(out, "; ")
}

func (a *account) find(name string) Entry {
	a.T.Helper()
	e, err := a.Find(a.Context(), name)
	if err != nil {
		a.Fatal(err)
	}
	return e
}

func (a *account) ensure(name string) {
	a.T.Helper()
	a.now = a.now.Add(time.Minute)
	if _, base, err := a.Ensure(a.Context(), a.find(name)); err != nil || base != "main" {
		a.Fatal(base, err)
	}
}

func TestStates(t *testing.T) {
	a := newAccount(t)
	if k, err := a.Load(); err != nil || !k.Stale(a.now) || len(k.Entries()) != 0 {
		t.Fatal(k, err)
	}
	a.repo(1, "me", "web", nil)
	a.repo(2, "org", "api", nil)
	a.repo(3, "org", "web", nil)
	a.hub.list = append(a.hub.list,
		github.Repository{ID: 4, Owner: "org", Name: "old", CanPush: true, Archived: true},
		github.Repository{ID: 5, Owner: "org", Name: "read"})
	k := a.refresh()
	if k.Stale(a.now.Add(refreshAfter-time.Second)) || !k.Stale(a.now.Add(refreshAfter)) || !k.Stale(a.now.Add(-time.Hour)) {
		t.Fatal("wrong refresh time")
	}
	a.ensure("org/web")
	want := "org/web: in container; api: GitHub only; old: GitHub only (refused); read: GitHub only (refused); me/web: GitHub only"
	if got := a.entries(); got != want {
		t.Fatal(got)
	}
	for _, name := range []string{"old", "read"} {
		if _, _, err := a.Ensure(t.Context(), a.find(name)); err == nil {
			t.Error("cloned", name)
		}
	}

	a.hub.err = errors.New("no network")
	if _, err := a.Refresh(t.Context()); err == nil {
		t.Fatal("no error")
	}
	if got := a.entries(); got != want {
		t.Fatal("a failed refresh changed the list:", got)
	}
	a.hub.err, a.hub.list = nil, a.hub.list[:2]
	a.refresh()
	if got := a.entries(); got != "org/web: no access (refused); api: GitHub only; me/web: GitHub only" {
		t.Fatal(got)
	}
}

func TestRenameKeepsTheClone(t *testing.T) {
	a := newAccount(t)
	a.repo(7, "me", "web", nil)
	a.refresh()
	a.ensure("web")
	id := a.find("web").ID
	a.hub.list[0].Owner, a.hub.list[0].Name = "org", "site"
	a.refresh()
	if e := a.find("org/site"); e.ID != id || e.Access != InContainer {
		t.Fatalf("%+v", e)
	}
	a.ensure("site")
	if k, _ := a.Load(); len(k.Clones) != 1 {
		t.Fatal(k.Clones)
	}
	if id != state.RepoID("web", "7") {
		t.Fatal(id)
	}
}

func TestFind(t *testing.T) {
	a := newAccount(t)
	a.repo(1, "me", "web", nil)
	a.repo(2, "org", "web", nil)
	hidden := a.repo(3, "org", "hidden", nil)
	a.hub.list, a.hub.extra = a.hub.list[:2], []github.Repository{hidden}
	a.refresh()
	var several *AmbiguousError
	if _, err := a.Find(t.Context(), "web"); !errors.As(err, &several) || strings.Join(several.Matches, " ") != "me/web org/web" {
		t.Fatal(err)
	}
	if e := a.find("ORG/Web"); e.Repository.ID != 2 {
		t.Fatal(e)
	}
	if a.hub.single != 0 {
		t.Fatal("asked GitHub about a known repository")
	}
	if e := a.find("org/hidden"); e.Repository.ID != 3 || e.Access != GitHubOnly {
		t.Fatal(e)
	}
	for _, name := range []string{"nothing", "org/nothing"} {
		if _, err := a.Find(t.Context(), name); !errors.Is(err, ErrUnknown) {
			t.Error(name, err)
		}
	}
}

func TestFailedCloneLeavesNothing(t *testing.T) {
	a := newAccount(t)
	r := a.repo(1, "me", "web", nil)
	a.refresh()
	hidden := r.CloneURL + ".moved"
	if err := os.Rename(r.CloneURL, hidden); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.Ensure(t.Context(), a.find("web")); err == nil {
		t.Fatal("cloned a missing repository")
	}
	if list, _ := os.ReadDir(filepath.Join(a.Store.Root, "repos")); len(list) != 0 {
		t.Fatal(list)
	}
	if got := a.entries(); got != "web: GitHub only" {
		t.Fatal(got)
	}
	if err := os.Rename(hidden, r.CloneURL); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(a.Store.Root, "repos", ".clone-"+a.find("web").ID, "git"), 0o700); err != nil {
		t.Fatal(err)
	}
	a.ensure("web")
	if list, _ := os.ReadDir(filepath.Join(a.Store.Root, "repos")); len(list) != 1 {
		t.Fatal(list)
	}
	if err := a.Remove(t.Context(), a.find("web")); err != nil {
		t.Fatal(err)
	}
	if list, _ := os.ReadDir(filepath.Join(a.Store.Root, "repos")); len(list) != 0 || a.entries() != "web: GitHub only" {
		t.Fatal(list, a.entries())
	}
	if _, err := os.Stat(r.CloneURL); err != nil {
		t.Fatal("removing the clone touched GitHub")
	}
}

func TestReadBase(t *testing.T) {
	a := newAccount(t)
	r := a.repo(1, "me", "web", map[string]string{"file": "x"})
	a.refresh()
	read := func() (Base, error) {
		t.Helper()
		git, base, err := a.Ensure(t.Context(), a.find("web"))
		if err != nil {
			t.Fatal(err)
		}
		return ReadBase(t.Context(), git, base)
	}
	if _, err := read(); !errors.Is(err, ErrNoConfig) {
		t.Fatal(err)
	}
	a.commit(r.CloneURL, map[string]string{configFile: `{}`})
	if _, err := read(); err == nil || !strings.Contains(err.Error(), "test_cmd") {
		t.Fatal(err)
	}
	a.commit(r.CloneURL, map[string]string{configFile: `{"test_cmd":"make test"}`})
	b, err := read()
	if err != nil || b.Branch != "main" || b.Config.TestCmd != "make test" || b.Commit != a.git(r.CloneURL, "rev-parse", "main") {
		t.Fatalf("%+v %v", b, err)
	}

	a.commit(r.CloneURL, map[string]string{configFile: `{"test_cmd":"make main","base_branch":"dev"}`})
	if _, err := read(); err == nil || !strings.Contains(err.Error(), "no branch dev") {
		t.Fatal(err)
	}
	a.git(r.CloneURL, "switch", "-q", "-c", "dev")
	a.commit(r.CloneURL, map[string]string{configFile: `{"test_cmd":"make dev"}`})
	a.git(r.CloneURL, "switch", "-q", "main")
	if b, err := read(); err != nil || b.Branch != "dev" || b.Config.TestCmd != "make dev" {
		t.Fatalf("%+v %v", b, err)
	}

	a.git(r.CloneURL, "rm", "-q", configFile)
	if err := os.MkdirAll(filepath.Join(r.CloneURL, ".flow"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../file", filepath.Join(r.CloneURL, configFile)); err != nil {
		t.Fatal(err)
	}
	a.commit(r.CloneURL, nil)
	if _, err := read(); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatal(err)
	}
}
