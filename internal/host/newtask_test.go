package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/state"
)

type lab struct {
	Host
	t     *testing.T
	root  string
	trees string
	user  *config.User
	block chan struct{}
}

func newLab(t *testing.T, names ...string) *lab {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	os.Mkdir(home, 0o700)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\nname = t\nemail = t@example.com\n[commit]\ngpgsign = false\n"), 0o600)
	user := config.DefaultUser()
	user.WorktreeRoot = filepath.Join(root, "worktrees")
	l := &lab{t: t, root: root, trees: user.WorktreeRoot, user: &user}
	l.Host = Host{Home: home, Config: func() (config.User, error) { return *l.user, nil }, Tokens: noTokens{}}
	for _, name := range names {
		l.repo(name, `{"test_cmd":"true"}`, name == names[0])
	}
	return l
}

type noTokens struct{}

func (noTokens) Load(context.Context) (string, error) { return "", errors.New("no token") }

func (l *lab) dir(name string) string { return filepath.Join(l.root, name) }

func (l *lab) git(dir string, args ...string) string {
	l.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		l.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (l *lab) write(dir, name, text string) {
	l.t.Helper()
	path := filepath.Join(dir, name)
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		l.t.Fatal(err)
	}
}

func (l *lab) repo(name, cfg string, box bool) string {
	l.t.Helper()
	dir := l.dir(name)
	os.MkdirAll(dir, 0o700)
	l.git(dir, "init", "-q", "-b", "main")
	l.write(dir, "file", "start\n")
	l.write(dir, ".gitignore", "secret*\nconfig/\n")
	l.write(dir, ".flow/config.json", cfg)
	if box {
		l.write(dir, ".devcontainer/devcontainer.json", `{"image":"x"}`)
	}
	l.save(dir)
	return dir
}

func (l *lab) save(dir string) {
	l.t.Helper()
	l.git(dir, "add", ".")
	l.git(dir, "commit", "-q", "-m", "change")
	l.approve(dir)
}

func (l *lab) approve(dir string) {
	l.t.Helper()
	repo, err := find(l.t.Context(), dir)
	if err != nil {
		l.t.Fatal(err)
	}
	store := l.Trust(describe(repo))
	files, err := store.Files()
	if err != nil {
		l.t.Fatal(err)
	}
	if _, err := store.Approve(files); err != nil {
		l.t.Fatal(err)
	}
}

func (l *lab) create(description string, names ...string) *Created {
	l.t.Helper()
	c, err := l.NewTask(l.t.Context(), l.task(description, names...))
	if err != nil {
		l.t.Fatal(err)
	}
	c.Host, c.Auth = fakeHost{l}, fakeHost{l}
	return c
}

func (l *lab) task(description string, names ...string) NewTask {
	n := NewTask{Description: description}
	for _, name := range names {
		n.Dirs = append(n.Dirs, l.dir(name))
	}
	return n
}

func (l *lab) refuse(n NewTask, want string) {
	l.t.Helper()
	_, err := l.NewTask(l.t.Context(), n)
	if err == nil || !strings.Contains(err.Error(), want) {
		l.t.Fatalf("error %v, want %q", err, want)
	}
}

func (l *lab) untouched(names ...string) {
	l.t.Helper()
	for _, name := range names {
		if got := l.git(l.dir(name), "branch", "--format=%(refname:short)"); got != "main" {
			l.t.Fatalf("branches in %s: %q", name, got)
		}
		if got := l.git(l.dir(name), "worktree", "list", "--porcelain"); strings.Count(got, "worktree ") != 1 {
			l.t.Fatalf("worktrees in %s: %s", name, got)
		}
	}
	if entries, _ := os.ReadDir(l.trees); len(entries) != 0 {
		l.t.Fatalf("left in the worktree root: %v", entries)
	}
	if slugs, err := l.Store().Slugs(); err != nil || len(slugs) != 0 {
		l.t.Fatalf("tasks left: %v %v", slugs, err)
	}
}

type fakeHost struct{ *lab }

func (f fakeHost) Preflight(context.Context, string) error { return nil }

func (f fakeHost) Tools(st state.State, _ io.Writer) *engine.Tools {
	b := fakeBox{f.lab, st}
	t := &engine.Tools{Container: b, Claude: b}
	for _, r := range st.Repos {
		t.Repos = append(t.Repos, engine.RepoTools{Git: Git(r), Agent: fakeAgent{Git(r)}, Trust: f.Trust(r)})
	}
	return t
}

type fakeAgent struct{ gitx.Repo }

func (a fakeAgent) Prepare(context.Context, string, string) error { return nil }
func (a fakeAgent) CommitLeftovers(context.Context, string) error { return nil }
func (a fakeAgent) Import(ctx context.Context, _, _ string) (string, error) {
	return a.Head(ctx)
}
func (a fakeAgent) Remove() error { return nil }

type fakeBox struct {
	l  *lab
	st state.State
}

func (b fakeBox) Up(context.Context) (string, error) { return "box", nil }
func (b fakeBox) Dirs() (out []string, _ error) {
	for _, r := range b.st.Repos {
		out = append(out, r.Worktree)
	}
	return out, nil
}
func (b fakeBox) RunTests(context.Context, string, string, string, io.Writer) (int, error) {
	return 0, nil
}
func (b fakeBox) Alive(context.Context, string) (bool, error)          { return false, nil }
func (b fakeBox) Signal(context.Context, string, syscall.Signal) error { return nil }
func (b fakeBox) Stop(context.Context) error                           { return nil }
func (b fakeBox) Remove(context.Context) error                         { return nil }

func (b fakeBox) Plan(ctx context.Context, _ engine.PlanRequest) (string, error) {
	if b.l.block != nil {
		select {
		case <-b.l.block:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return "# Plan", nil
}

func (b fakeBox) Implement(_ context.Context, r engine.ImplementRequest) error {
	for _, repo := range r.Repos {
		if _, err := os.Stat(filepath.Join(repo.Dir, "../"+repo.Name, "file")); err != nil {
			return err
		}
		b.l.write(repo.Dir, "file", "changed\n")
		b.l.git(repo.Dir, "commit", "-qam", "agent work")
	}
	return nil
}

func (b fakeBox) Fix(context.Context, engine.FixRequest) error { return nil }
func (b fakeBox) Review(context.Context, engine.ReviewRequest) (engine.Review, error) {
	return engine.Review{Verdict: state.Pass}, nil
}

func TestBranchName(t *testing.T) {
	for in, want := range map[string]string{
		"Add risk rules": "add-risk-rules",
		"\u0105\u0107\u0119\u0142\u0144\u00f3\u015b\u017a\u017c in names": "acelnoszz-in-names",
		"one two three four five six seven":                               "one-two-three-four-five",
		"  -- \u65e5\u672c\u8a9e !! ":                                     "task",
		strings.Repeat("x", 90):                                           strings.Repeat("x", 40),
		"fix src/main.go: crash on ../../etc":                             "fix-src-main-go-crash",
	} {
		if got := branchName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestNewTaskNames(t *testing.T) {
	l := newLab(t, "api", "web")
	l.git(l.dir("web"), "branch", "add-search")
	l.git(l.dir("api"), "update-ref", "refs/remotes/origin/add-search-2", "main")
	c := l.create("Add search", "api", "web")
	if c.New.Branch != "add-search-3" {
		t.Fatal(c.New.Branch)
	}
	for _, r := range c.New.Repos {
		if r.Worktree != filepath.Join(l.trees, c.Slug, r.Name) || !r.Created || r.Main != (r.Name == "api") {
			t.Fatalf("%+v", r)
		}
		if got := l.git(r.Worktree, "branch", "--show-current"); got != c.New.Branch {
			t.Fatal(got)
		}
	}
	n := l.task("x", "api")
	n.Branch = "feat/own"
	if c, err := l.NewTask(t.Context(), n); err != nil || c.New.Branch != "feat/own" {
		t.Fatal(err)
	}
	n.Branch = "bad..name"
	l.refuse(n, "not a valid branch name")
	n.Branch = "-f"
	l.refuse(n, "not a valid branch name")
	l.refuse(l.task(" ", "api"), "task description")
	l.refuse(l.task("x", "api", "api"), "given twice")

	other := l.repo("nested/api", `{"test_cmd":"true"}`, false)
	c, err := l.NewTask(t.Context(), NewTask{Dirs: []string{l.dir("api"), other}, Description: "same names"})
	if err != nil || c.New.Repos[0].Name != "api" || !strings.HasPrefix(c.New.Repos[1].Name, "api-") {
		t.Fatal(c, err)
	}
}

func TestNewTaskStartsFromBase(t *testing.T) {
	l := newLab(t, "api")
	dir := l.dir("api")
	base := l.git(dir, "rev-parse", "main")
	l.git(dir, "switch", "-q", "-c", "other")
	l.write(dir, "file", "unfinished\n")
	l.write(dir, "new", "untracked\n")
	l.write(dir, ".flow/config.json", `{"test_cmd":"changed"}`)
	c := l.create("From base", "api")
	r := c.New.Main()
	if got := l.git(r.Worktree, "rev-parse", "HEAD"); got != base {
		t.Fatal(got)
	}
	if got := l.git(r.Worktree, "status", "--porcelain"); got != "" {
		t.Fatal(got)
	}
	if err := c.Plan(t.Context(), "From base"); err != nil {
		t.Fatal(err)
	}
	if err := c.Discard(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := c.Status(t.Context()); st.Phase != state.PlanReview || !st.Main().Created {
		t.Fatalf("%+v", st)
	}
	if _, err := os.Stat(r.Worktree); err != nil {
		t.Fatal(err)
	}

	ahead := l.git(dir, "commit-tree", "main^{tree}", "-p", "main", "-m", "remote")
	l.git(dir, "update-ref", "refs/remotes/origin/main", ahead)
	if c := l.create("Behind", "api"); len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "behind origin") {
		t.Fatal(c.Warnings)
	}
}

func TestNewTaskRefusals(t *testing.T) {
	l := newLab(t, "api", "web")
	l.refuse(l.task("x", "web", "api"), "not approved")
	l.refuse(l.task("x", "api", "missing"), "no such directory")
	web := l.dir("web")
	l.write(web, ".flow/config.json", `{"test_cmd":"other"}`)
	l.git(web, "commit", "-qam", "config")
	l.refuse(l.task("x", "api", "web"), "web: the configuration on branch main is not approved")
	l.untouched("api", "web")
	l.write(web, ".flow/config.json", `{}`)
	l.save(web)
	l.refuse(l.task("x", "api", "web"), "test_cmd")
	l.write(web, ".flow/config.json", `{"test_cmd":"x","base_branch":"release"}`)
	l.save(web)
	l.refuse(l.task("x", "api", "web"), "no local branch release")
	l.untouched("api", "web")
}

func TestCopyFiles(t *testing.T) {
	l := newLab(t, "api")
	dir := l.repo("web", `{"test_cmd":"x","copy_files":["secret.env","config/local.json","secret.none"]}`, false)
	l.write(dir, "secret.env", "A=1\n")
	l.write(dir, "config/local.json", "{}\n")
	c := l.create("Copy", "api", "web")
	r := c.New.Repos[1]
	if data, err := os.ReadFile(filepath.Join(r.Worktree, "secret.env")); err != nil || string(data) != "A=1\n" {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.Worktree, "config", "local.json")); err != nil {
		t.Fatal(err)
	}
	if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "secret.none") {
		t.Fatal(c.Warnings)
	}
	if err := c.Discard(t.Context()); err != nil {
		t.Fatal(err)
	}
	l.untouched("api", "web")

	os.Remove(filepath.Join(dir, "secret.env"))
	if err := os.Symlink("/etc/hosts", filepath.Join(dir, "secret.env")); err != nil {
		t.Fatal(err)
	}
	l.refuse(l.task("x", "api", "web"), "symbolic link")
	l.untouched("api", "web")
	l.write(dir, ".flow/config.json", `{"test_cmd":"x","copy_files":["file"]}`)
	l.save(dir)
	l.refuse(l.task("x", "api", "web"), "not ignored")
	l.untouched("api", "web")
}

func TestDiscardAfterFailedPlan(t *testing.T) {
	l := newLab(t, "api", "web")
	c := l.create("Fail", "api", "web")
	l.write(c.New.Main().Worktree, "file", "dirty\n")
	if err := c.Plan(t.Context(), "Fail"); err == nil {
		t.Fatal("plan accepted a dirty worktree")
	}
	if err := c.Discard(t.Context()); err != nil {
		t.Fatal(err)
	}
	l.untouched("api", "web")
}

func TestTwoReposToMergeAndClean(t *testing.T) {
	l := newLab(t, "api", "web")
	c := l.create("Both sides", "api", "web")
	ctx := t.Context()
	step := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	step(c.Plan(ctx, "Both sides"))
	if err := c.Clean(ctx); engine.ExitCode(err) != 2 {
		t.Fatalf("clean before merge: %v", err)
	}
	step(c.Approve(ctx))
	step(c.Done(ctx, false))
	info, err := c.MergePreview(ctx)
	step(err)
	if _, err := c.Merge(ctx, info); err != nil {
		t.Fatal(err)
	}
	st, _, err := c.Status(ctx)
	step(err)
	if !st.Merged() || !slices.Equal(st.Allowed()[:1], []state.Action{state.ActClean}) {
		t.Fatalf("%s %v", st.Phase, st.Allowed())
	}
	for _, name := range []string{"api", "web"} {
		if got := l.git(l.dir(name), "show", "main:file"); got != "changed" {
			t.Fatal(name, got)
		}
	}
	second := st.Repos[1].Worktree
	l.write(second, "leftover", "x")
	if err := c.Clean(ctx); engine.ExitCode(err) != 2 || !strings.Contains(err.Error(), "web") {
		t.Fatalf("clean with changes: %v", err)
	}
	if _, err := os.Stat(st.Main().Worktree); err != nil {
		t.Fatal("a refused clean removed a worktree")
	}
	os.Remove(filepath.Join(second, "leftover"))
	step(c.Clean(ctx))
	if entries, _ := os.ReadDir(l.trees); len(entries) != 0 {
		t.Fatal(entries)
	}
	l.git(l.dir("web"), "rev-parse", "--verify", "refs/heads/both-sides")
	if again := l.create("Both sides", "api", "web"); again.New.Branch != "both-sides-2" {
		t.Fatal(again.New.Branch)
	}
}

func TestCleanAfterReset(t *testing.T) {
	l := newLab(t, "api")
	c := l.create("Dropped", "api")
	if err := c.Plan(t.Context(), "Dropped"); err != nil {
		t.Fatal(err)
	}
	if err := c.Reset(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	e, err := l.Engine(t.Context(), Target{Dir: l.dir("api"), Action: state.ActClean})
	if err != nil || e.Slug != c.Slug {
		t.Fatal(e, err)
	}
	e.Host = fakeHost{l}
	if err := e.Clean(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.New.Main().Worktree); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestCleanKeepsForeignWorktree(t *testing.T) {
	l := newLab(t, "api")
	dir := l.dir("api")
	l.git(dir, "switch", "-q", "-c", "feat/x")
	e, err := l.Engine(t.Context(), Target{Dir: dir, Own: true})
	if err != nil {
		t.Fatal(err)
	}
	e.Host, e.Auth = fakeHost{l}, fakeHost{l}
	if err := errors.Join(e.Plan(t.Context(), "x"), e.Reset(t.Context(), false), e.Clean(t.Context())); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "file")); err != nil {
		t.Fatal(err)
	}
}

func TestChooseTask(t *testing.T) {
	l := newLab(t, "api", "web")
	pick := func(target Target) string {
		t.Helper()
		e, err := l.Engine(t.Context(), target)
		if err != nil {
			t.Fatal(err)
		}
		return e.Slug
	}
	a := l.create("First", "api", "web")
	if err := a.Plan(t.Context(), "First"); err != nil {
		t.Fatal(err)
	}
	if pick(Target{Dir: l.dir("web")}) != a.Slug {
		t.Fatal("the only task was not chosen")
	}
	if pick(Target{Dir: l.dir("web"), Own: true}) == a.Slug {
		t.Fatal("the main directory took a foreign task")
	}
	b := l.create("Second", "api")
	if err := b.Plan(t.Context(), "Second"); err != nil {
		t.Fatal(err)
	}
	_, err := l.Engine(t.Context(), Target{Dir: l.dir("api")})
	if engine.ExitCode(err) != 2 || !strings.Contains(err.Error(), a.Slug) || !strings.Contains(err.Error(), b.Slug) {
		t.Fatal(err)
	}
	if pick(Target{Dir: a.New.Repos[1].Worktree}) != a.Slug || pick(Target{Task: b.Slug}) != b.Slug {
		t.Fatal("wrong task")
	}
	for _, target := range []Target{{Task: "missing"}, {Task: b.Slug, Dir: l.dir("api")}} {
		if _, err := l.Engine(t.Context(), target); engine.ExitCode(err) != 2 {
			t.Fatal(err)
		}
	}
}

func TestThirdTaskWaits(t *testing.T) {
	l := newLab(t, "api")
	l.block = make(chan struct{})
	var tasks []*Created
	results := make([]chan error, 3)
	wait := func(c *Created, what string, ok func(state.State) bool) {
		t.Helper()
		for range 200 {
			if st, _, err := c.Status(t.Context()); err == nil && ok(st) {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("%s never happened for %s", what, c.Slug)
	}
	for i := range 3 {
		c := l.create(fmt.Sprintf("task %d", i), "api")
		tasks, results[i] = append(tasks, c), make(chan error, 1)
		go func() { results[i] <- c.Plan(context.Background(), "x") }()
		wait(c, "start", func(st state.State) bool {
			return st.Phase == state.Plan && st.Run.Queued == (i == 2) && (i == 2 || st.Run.RunID != "")
		})
	}
	if err := tasks[2].Cancel(); err != nil {
		t.Fatal(err)
	}
	var blocked *engine.BlockedError
	if err := <-results[2]; !errors.As(err, &blocked) || blocked.Block.Reason != state.Interrupted {
		t.Fatal(err)
	}
	st, _, _ := tasks[2].Status(t.Context())
	if st.LoopCount != 0 || st.Run.Queued || st.Blocked.ResumePhase != state.Plan {
		t.Fatalf("%+v", st)
	}
	go func() { results[2] <- tasks[2].Resume(context.Background(), "") }()
	wait(tasks[2], "queue after resume", func(st state.State) bool { return st.Run.Queued })
	close(l.block)
	for i, c := range tasks {
		if err := <-results[i]; err != nil {
			t.Fatal(i, err)
		}
		wait(c, "plan", func(st state.State) bool { return st.Phase == state.PlanReview })
	}
}
