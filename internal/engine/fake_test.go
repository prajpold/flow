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

// world to atrapa całego świata silnika: Git na hoście i w kontenerze, Docker,
// Claude i zatwierdzenia. Drzewo plików to po prostu tekst.
type world struct {
	t   *testing.T
	dir string

	// Git
	branch   string
	head     map[string]string   // branch -> commit
	parents  map[string][]string // commit -> rodzice
	trees    map[string]string   // commit -> drzewo
	work     string              // drzewo workspace
	agent    []string            // drzewa commitów agenta, jeszcze nieprzeniesione
	prepared string              // commit, od którego zaczął agent
	n        int
	conflict bool
	diff     Diff

	// Kontener
	up          bool
	upErr       error
	testCode    []int // kolejne kody testów; ostatni się powtarza
	testCmds    []string
	onTests     func(ctx context.Context) (int, error)
	alive       bool
	aliveErr    error
	diesOn      syscall.Signal
	signals     []syscall.Signal
	stops       int
	stopErr     error
	importErr   error
	leftoverMsg []string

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

	repoConfig string
	trustErr   error
	authErr    error
}

func newWorld(t *testing.T) (*world, *Engine) {
	w := &world{
		t: t, dir: t.TempDir(), branch: branch,
		head:       map[string]string{"main": "c0", branch: "c0"},
		parents:    map[string][]string{"c0": nil},
		trees:      map[string]string{"c0": "start"},
		work:       "start",
		verdicts:   []state.Verdict{state.Pass},
		testCode:   []int{0},
		diesOn:     syscall.SIGINT,
		repoConfig: `{"test_cmd": "make test"}`,
	}
	return w, w.engine()
}

func (w *world) engine() *Engine {
	return &Engine{
		Store: state.Store{Root: filepath.Join(w.dir, "state")}, Workspace: "/ws", GitDir: "/ws/.git",
		Timeouts:  config.DefaultUser().Timeouts,
		Container: fakeContainer{w}, AgentRepo: fakeAgentRepo{w}, Repo: fakeRepo{w},
		Claude: fakeClaude{w}, Trust: fakeTrust{w}, Auth: fakeAuth{w},
	}
}

func (w *world) commit(on, tree string) string {
	w.n++
	c := fmt.Sprintf("c%d", w.n)
	w.parents[c] = []string{w.head[on]}
	w.trees[c] = tree
	w.head[on] = c
	return c
}

// humanCommit to ręczna zmiana zacommitowana na hoście.
func (w *world) humanCommit(tree string) {
	w.work = tree
	w.commit(w.branch, tree)
}

// agentCommits to praca agenta: każdy tekst jest osobnym commitem.
func (w *world) agentCommits(trees ...string) {
	w.agent = append(w.agent, trees...)
	w.work = trees[len(trees)-1]
}

func (w *world) ancestor(a, c string) bool {
	return a == c || slices.ContainsFunc(w.parents[c], func(p string) bool { return w.ancestor(a, p) })
}

func pop[T any](q *[]T) T {
	v := (*q)[0]
	if len(*q) > 1 {
		*q = (*q)[1:]
	}
	return v
}

type fakeContainer struct{ w *world }

func (f fakeContainer) Up(context.Context) (string, error) {
	if f.w.upErr != nil {
		return "", f.w.upErr
	}
	f.w.up = true
	return "box", nil
}

func (f fakeContainer) RunTests(ctx context.Context, _, cmd string, out io.Writer) (int, error) {
	f.w.calls = append(f.w.calls, "tests")
	f.w.testCmds = append(f.w.testCmds, cmd)
	if f.w.onTests != nil {
		return f.w.onTests(ctx)
	}
	fmt.Fprintln(out, "wynik testów")
	return pop(&f.w.testCode), nil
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

type fakeAgentRepo struct{ w *world }

func (f fakeAgentRepo) Prepare(_ context.Context, b, head string) error {
	if !f.w.up {
		return ErrContainer
	}
	if len(f.w.agent) > 0 {
		f.w.t.Errorf("Prepare skasowałoby nieprzeniesione commity: %v", f.w.agent)
	}
	if b != branch || head != f.w.head[branch] {
		f.w.t.Errorf("Prepare(%s, %s)", b, head)
	}
	f.w.prepared = head
	return nil
}

func (f fakeAgentRepo) CommitLeftovers(_ context.Context, msg string) error {
	last := f.w.trees[f.w.prepared]
	if n := len(f.w.agent); n > 0 {
		last = f.w.agent[n-1]
	}
	if f.w.work != last {
		f.w.leftoverMsg = append(f.w.leftoverMsg, msg)
		f.w.agent = append(f.w.agent, f.w.work)
	}
	return nil
}

func (f fakeAgentRepo) Import(_ context.Context, b, since string) (string, error) {
	switch {
	case !f.w.up:
		return "", ErrContainer
	case f.w.importErr != nil:
		return "", f.w.importErr
	case len(f.w.agent) == 0:
		return since, nil
	case f.w.head[b] != since:
		return "", errors.New("rozbieżna historia")
	}
	for _, tree := range f.w.agent {
		f.w.commit(b, tree)
	}
	f.w.agent = nil
	return f.w.head[b], nil
}

type fakeRepo struct{ w *world }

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
func (f fakeRepo) Diff(context.Context, string, string) (Diff, error) { return f.w.diff, nil }
func (f fakeRepo) CountCommits(_ context.Context, from, to string) (int, error) {
	n := 0
	for ; to != from; to = f.w.parents[to][0] {
		n++
	}
	return n, nil
}
func (f fakeRepo) BehindOrigin(context.Context, string) (bool, error) { return false, nil }
func (f fakeRepo) Merge(_ context.Context, base, baseHead, commit, _ string) (string, error) {
	if f.w.conflict {
		return "", ErrMergeConflict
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

type fakeTrust struct{ w *world }

func (f fakeTrust) Check(context.Context) error { return f.w.trustErr }
func (f fakeTrust) RepoConfig(context.Context) ([]byte, error) {
	return []byte(f.w.repoConfig), nil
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
	data, err := os.ReadFile(e.Store.Task(state.Slug(branch)).Path(name))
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
