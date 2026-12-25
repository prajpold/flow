package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/state"
)

const branch = "feat/x"

// slug to katalog zadania z newWorld.
var slug = state.Slug("projekt-1", branch)

// gitWorld to atrapa jednego repozytorium na hoście i w kontenerze. Drzewo
// plików to po prostu tekst.
type gitWorld struct {
	t         *testing.T
	repo      state.Repo
	id        string // przedrostek commitów
	branch    string
	head      map[string]string   // branch -> commit
	parents   map[string][]string // commit -> rodzice
	trees     map[string]string   // commit -> drzewo
	work      string              // drzewo workspace
	agent     []string            // drzewa commitów agenta, jeszcze nieprzeniesione
	agentGone bool
	prepared  string // commit, od którego zaczął agent
	n         int
	conflict  bool
	mergeErr  error
	diff      Diff
	prefixes  []string

	testCode    []int // kolejne kody testów; ostatni się powtarza
	testCmds    []string
	importErr   error
	leftoverMsg []string
	repoConfig  string
	trustErr    error
	trustHash   string
}

// world to atrapa całego świata silnika: repozytoria, Docker i Claude.
type world struct {
	*gitWorld // główne repozytorium
	others    []*gitWorld
	dir       string

	// Kontener
	up       bool
	removed  bool
	upErr    error
	onTests  func(ctx context.Context) (int, error)
	alive    bool
	aliveErr error
	diesOn   syscall.Signal
	signals  []syscall.Signal
	stops    int
	stopErr  error

	// Claude
	calls       []string
	onPlan      func(ctx context.Context) (string, error)
	onImplement func(ctx context.Context) error
	onFix       func(ctx context.Context) error
	onReview    func(ctx context.Context) (Review, error)
	verdicts    []state.Verdict // kolejne werdykty; ostatni się powtarza
	fixes       []FixRequest
	reviews     []ReviewRequest
	impls       []ImplementRequest

	authErr error
}

func newGit(t *testing.T, name, id string) *gitWorld {
	c0 := id + "c0"
	return &gitWorld{
		t: t, id: id, branch: branch,
		repo:       state.Repo{ID: name + "-1", Name: name, Worktree: "/ws/" + name, GitDir: "/ws/" + name + "/.git"},
		head:       map[string]string{"main": c0, branch: c0},
		parents:    map[string][]string{c0: nil},
		trees:      map[string]string{c0: "start"},
		work:       "start",
		testCode:   []int{0},
		repoConfig: `{"test_cmd": "make test"}`,
		trustHash:  "zaufany",
	}
}

// newWorld: nazwy z others to dodatkowe repozytoria zadania.
func newWorld(t *testing.T, others ...string) (*world, *Engine) {
	w := &world{
		gitWorld: newGit(t, "projekt", ""), dir: t.TempDir(),
		verdicts: []state.Verdict{state.Pass}, diesOn: syscall.SIGINT,
	}
	for _, name := range others {
		w.others = append(w.others, newGit(t, name, name+"-"))
	}
	return w, w.engine()
}

func (w *world) all() []*gitWorld { return append([]*gitWorld{w.gitWorld}, w.others...) }

func (w *world) engine() *Engine {
	e := &Engine{
		Store: state.Store{Root: filepath.Join(w.dir, "state")}, Slug: slug,
		New: state.State{Branch: w.branch}, Timeouts: config.DefaultUser().Timeouts,
		Host: fakeHost{w}, Auth: fakeAuth{w},
	}
	for i, g := range w.all() {
		r := g.repo
		r.Main = i == 0
		e.New.Repos = append(e.New.Repos, r)
	}
	return e
}

type fakeHost struct{ w *world }

func (f fakeHost) Tools(st state.State, _ io.Writer) *Tools {
	t := &Tools{Container: fakeContainer{f.w, st}, Claude: fakeClaude{f.w}}
	for _, r := range st.Repos {
		for _, g := range f.w.all() {
			if g.repo.ID == r.ID {
				t.Repos = append(t.Repos, RepoTools{Git: fakeRepo{g}, Agent: fakeAgentRepo{f.w, g}, Trust: fakeTrust{g}})
			}
		}
	}
	return t
}

func (w *gitWorld) commit(on, tree string) string {
	w.n++
	c := fmt.Sprintf("%sc%d", w.id, w.n)
	w.parents[c] = []string{w.head[on]}
	w.trees[c] = tree
	w.head[on] = c
	return c
}

// humanCommit to ręczna zmiana zacommitowana na hoście.
func (w *gitWorld) humanCommit(tree string) {
	w.work = tree
	w.commit(w.branch, tree)
}

// agentCommits to praca agenta: każdy tekst jest osobnym commitem.
func (w *gitWorld) agentCommits(trees ...string) {
	w.agent = append(w.agent, trees...)
	w.work = trees[len(trees)-1]
}

func (w *gitWorld) ancestor(a, c string) bool {
	return a == c || slices.ContainsFunc(w.parents[c], func(p string) bool { return w.ancestor(a, p) })
}

func pop[T any](q *[]T) T {
	v := (*q)[0]
	if len(*q) > 1 {
		*q = (*q)[1:]
	}
	return v
}

type fakeContainer struct {
	w  *world
	st state.State
}

func (f fakeContainer) Dirs() (out []string, err error) {
	for _, r := range f.st.Repos {
		out = append(out, "/workspaces/"+r.Name)
	}
	return out, nil
}

func (f fakeContainer) Remove(context.Context) error {
	f.w.up, f.w.removed = false, true
	return nil
}

func (f fakeContainer) Up(context.Context) (string, error) {
	if f.w.upErr != nil {
		return "", f.w.upErr
	}
	f.w.up = true
	return "box", nil
}

func (f fakeContainer) RunTests(ctx context.Context, _, dir, cmd string, out io.Writer) (int, error) {
	i := slices.IndexFunc(f.w.all(), func(g *gitWorld) bool { return dir == "/workspaces/"+g.repo.Name })
	g, call := f.w.all()[i], "tests"
	if i > 0 {
		call += " " + g.repo.Name
	}
	f.w.calls = append(f.w.calls, call)
	g.testCmds = append(g.testCmds, cmd)
	if f.w.onTests != nil {
		return f.w.onTests(ctx)
	}
	fmt.Fprintln(out, "wynik testów "+g.repo.Name)
	return pop(&g.testCode), nil
}

func (f fakeContainer) Alive(context.Context, string) (bool, error) {
	return f.w.alive && f.w.up, f.w.aliveErr
}

func (f fakeContainer) Signal(_ context.Context, _ string, sig syscall.Signal) error {
	f.w.signals = append(f.w.signals, sig)
	if sig == f.w.diesOn {
		f.w.alive = false
	}
	return nil
}

func (f fakeContainer) Stop(context.Context) error {
	f.w.stops++
	if f.w.stopErr == nil {
		f.w.up, f.w.alive = false, false
	}
	return f.w.stopErr
}

type fakeAgentRepo struct {
	w *world
	g *gitWorld
}

func (f fakeAgentRepo) Prepare(_ context.Context, b, head string) error {
	if !f.w.up {
		return ErrContainer
	}
	if len(f.g.agent) > 0 {
		f.g.t.Errorf("Prepare skasowałoby nieprzeniesione commity: %v", f.g.agent)
	}
	if b != branch || head != f.g.head[branch] {
		f.g.t.Errorf("Prepare(%s, %s)", b, head)
	}
	f.g.prepared = head
	return nil
}

func (f fakeAgentRepo) Remove() error { f.g.agentGone = true; return nil }

func (f fakeAgentRepo) CommitLeftovers(_ context.Context, msg string) error {
	last := f.g.trees[f.g.prepared]
	if n := len(f.g.agent); n > 0 {
		last = f.g.agent[n-1]
	}
	if f.g.work != last {
		f.g.leftoverMsg = append(f.g.leftoverMsg, msg)
		f.g.agent = append(f.g.agent, f.g.work)
	}
	return nil
}

func (f fakeAgentRepo) Import(_ context.Context, b, since string) (string, error) {
	switch {
	case !f.w.up:
		return "", ErrContainer
	case f.g.importErr != nil:
		return "", f.g.importErr
	case len(f.g.agent) == 0:
		return since, nil
	case f.g.head[b] != since:
		return "", errors.New("rozbieżna historia")
	}
	for _, tree := range f.g.agent {
		f.g.commit(b, tree)
	}
	f.g.agent = nil
	return f.g.head[b], nil
}

type fakeRepo struct{ w *gitWorld }

func (f fakeRepo) Branch(context.Context) (string, error)        { return f.w.branch, nil }
func (f fakeRepo) Head(context.Context) (string, error)          { return f.w.head[f.w.branch], nil }
func (f fakeRepo) DefaultBranch(context.Context) (string, error) { return "main", nil }
func (f fakeRepo) Resolve(_ context.Context, b string) (string, error) {
	return f.w.head[b], nil
}
func (f fakeRepo) Clean(context.Context) (bool, error) {
	return f.w.work == f.w.trees[f.w.head[f.w.branch]], nil
}
func (f fakeRepo) HasSubmodules(context.Context) (bool, error) { return false, nil }
func (f fakeRepo) IsAncestor(_ context.Context, a, c string) (bool, error) {
	return f.w.ancestor(a, c), nil
}
func (f fakeRepo) MergeBase(_ context.Context, a, b string) (string, error) {
	for c := a; ; c = f.w.parents[c][0] {
		if f.w.ancestor(c, b) {
			return c, nil
		}
	}
}
func (f fakeRepo) WorkTree(context.Context) (string, error) { return f.w.work, nil }
func (f fakeRepo) CommitTree(_ context.Context, c string) (string, error) {
	return f.w.trees[c], nil
}
func (f fakeRepo) Diff(_ context.Context, _, _, prefix string) (Diff, error) {
	f.w.prefixes = append(f.w.prefixes, prefix)
	return f.w.diff, nil
}
func (f fakeRepo) CountCommits(_ context.Context, from, to string) (int, error) {
	n := 0
	for ; to != from; to = f.w.parents[to][0] {
		n++
	}
	return n, nil
}
func (f fakeRepo) BehindOrigin(context.Context, string) (bool, error) { return false, nil }
func (f fakeRepo) RemoveWorktree(context.Context) error               { return nil }
func (f fakeRepo) CheckMerge(context.Context, string, string, string) error {
	if f.w.conflict {
		return ErrMergeConflict
	}
	return nil
}
func (f fakeRepo) Merge(_ context.Context, base, baseHead, commit, _ string) (string, error) {
	if f.w.mergeErr != nil {
		return "", f.w.mergeErr
	}
	if f.w.head[base] != baseHead {
		return "", errors.New("główny branch się zmienił")
	}
	c := f.w.commit(base, f.w.trees[commit])
	f.w.parents[c] = append(f.w.parents[c], commit)
	return c, nil
}

type fakeClaude struct{ w *world }

func (f fakeClaude) Plan(ctx context.Context, _ PlanRequest) (string, error) {
	f.w.calls = append(f.w.calls, "plan")
	if f.w.onPlan != nil {
		return f.w.onPlan(ctx)
	}
	return "# Plan", nil
}

func (f fakeClaude) Implement(ctx context.Context, r ImplementRequest) error {
	f.w.calls = append(f.w.calls, "implement")
	f.w.impls = append(f.w.impls, r)
	if f.w.onImplement != nil {
		return f.w.onImplement(ctx)
	}
	f.w.agentCommits("impl-1", "impl-2")
	return nil
}

func (f fakeClaude) Review(ctx context.Context, r ReviewRequest) (Review, error) {
	f.w.calls = append(f.w.calls, "review")
	f.w.reviews = append(f.w.reviews, r)
	if f.w.onReview != nil {
		return f.w.onReview(ctx)
	}
	return Review{Verdict: pop(&f.w.verdicts), Summary: "podsumowanie"}, nil
}

func (f fakeClaude) Fix(ctx context.Context, r FixRequest) error {
	f.w.calls = append(f.w.calls, "fix")
	f.w.fixes = append(f.w.fixes, r)
	if f.w.onFix != nil {
		return f.w.onFix(ctx)
	}
	f.w.agentCommits(fmt.Sprintf("fix-%d", len(f.w.fixes)))
	return nil
}

type fakeTrust struct{ g *gitWorld }

func (f fakeTrust) Current(context.Context) (string, error) { return f.g.trustHash, f.g.trustErr }
func (f fakeTrust) Check(_ context.Context, hash string) error {
	if f.g.trustErr == nil && hash != f.g.trustHash {
		return ErrUntrusted
	}
	return f.g.trustErr
}
func (f fakeTrust) RepoConfig(context.Context, string) ([]byte, error) {
	return []byte(f.g.repoConfig), nil
}

type fakeAuth struct{ w *world }

func (f fakeAuth) Preflight(context.Context, string) error { return f.w.authErr }

// Pomocnicze asercje.

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantCode(t *testing.T, err error, code int) {
	t.Helper()
	if got := ExitCode(err); got != code {
		t.Fatalf("kod wyjścia %d, chcę %d (błąd: %v)", got, code, err)
	}
}

func (w *world) state(e *Engine) state.State {
	w.t.Helper()
	st, running, err := e.Status(w.t.Context())
	must(w.t, err)
	if running {
		w.t.Fatal("blokada nie została zwolniona")
	}
	return st
}

func (w *world) wantPhase(e *Engine, p state.Phase) state.State {
	w.t.Helper()
	st := w.state(e)
	if st.Phase != p {
		w.t.Fatalf("faza %s, chcę %s (blocked: %+v)", st.Phase, p, st.Blocked)
	}
	if st.Run.Active {
		w.t.Fatal("run.active zostało włączone")
	}
	return st
}

func (w *world) wantBlocked(e *Engine, err error, r state.Reason) state.State {
	w.t.Helper()
	var b *BlockedError
	if !errors.As(err, &b) || b.Reason != r {
		w.t.Fatalf("błąd %v, chcę BLOCKED (%s)", err, r)
	}
	st := w.wantPhase(e, state.Blocked)
	if st.Blocked.Reason != r {
		w.t.Fatalf("powód %s, chcę %s", st.Blocked.Reason, r)
	}
	return st
}

func (w *world) wantCalls(want ...string) {
	w.t.Helper()
	if !slices.Equal(w.calls, want) {
		w.t.Fatalf("wywołania %v, chcę %v", w.calls, want)
	}
}

func (w *world) read(e *Engine, name string) string {
	w.t.Helper()
	data, err := os.ReadFile(e.Store.Task(slug).Path(name))
	must(w.t, err)
	return string(data)
}

// planned doprowadza zadanie do PLAN_REVIEW, a reviewed do HUMAN_REVIEW.
func (w *world) planned(e *Engine) {
	w.t.Helper()
	must(w.t, e.Plan(w.t.Context(), "zadanie"))
}

func (w *world) reviewed(e *Engine) {
	w.t.Helper()
	w.planned(e)
	must(w.t, e.Approve(w.t.Context()))
	w.wantPhase(e, state.HumanReview)
}

func hang(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

var retryAt = time.Date(2027, 1, 1, 15, 0, 0, 0, time.UTC)
