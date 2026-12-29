package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/openspec"
	"github.com/prajpold/flow/internal/state"
)

const branch = "feat/x"

var slug = state.Slug("project-1", branch)

type gitWorld struct {
	mu       sync.Mutex
	t        *testing.T
	repo     state.Repo
	id       string
	head     map[string]string
	parents  map[string][]string
	trees    map[string]string
	work     string
	agent    []string
	n        int
	conflict bool
	mergeErr error
	fetchErr error
	pushErr  error
	pushed   []string
	sentBase int
	diff     Diff
	digests  []string
	prefixes []string

	testCode    []int
	testCmds    []string
	importErr   error
	leftoverMsg []string
	config      string
	foreign     string
	detached    bool
	spec        map[string]map[string]string
	source      map[string]string
	lazy        bool
	refused     string
	skewed      string
}

type world struct {
	*gitWorld
	others []*gitWorld
	dir    string

	up         bool
	removed    int
	checks     int
	stops      int
	users      int
	setup      bool
	leaveErr   error
	shells     int
	prepareErr error
	onPrepare  func(ctx context.Context) error
	checkErr   error
	stopErr    error
	removeErr  error
	onTests    func(ctx context.Context) (int, error)

	calls       []string
	onPlan      func(ctx context.Context) (string, error)
	message     string
	problems    [][]string
	checked     []map[string]string
	guided      int
	onImplement func(ctx context.Context) error
	onFix       func(ctx context.Context) error
	replies     [][]api.Reply
	onReview    func(ctx context.Context) (Review, error)
	verdicts    []state.Verdict
	fixes       []FixRequest
	reviews     []ReviewRequest
	impls       []ImplementRequest
	plans       []PlanRequest

	authErr error
}

func newGit(t *testing.T, name, id string) *gitWorld {
	c0 := id + "c0"
	return &gitWorld{
		t: t, id: id,
		repo: state.Repo{
			ID: name + "-1", Name: name, Dir: name, BaseBranch: "main", BaseCommit: c0, ImportedCommit: c0,
		},
		head:     map[string]string{"main": c0, branch: c0},
		parents:  map[string][]string{c0: nil},
		trees:    map[string]string{c0: "start"},
		work:     "start",
		testCode: []int{0},
		config:   `{"test_cmd": "make test"}`,
		spec:     map[string]map[string]string{"start": {}},
		source:   map[string]string{"main.go": "package main\n\nfunc main() {}\n"},
	}
}

func newWorld(t *testing.T, others ...string) (*world, *Engine) {
	w := &world{gitWorld: newGit(t, "project", ""), dir: t.TempDir(), verdicts: []state.Verdict{state.Pass}}
	for _, name := range others {
		w.others = append(w.others, newGit(t, name, name+"-"))
	}
	return w, w.engine()
}

func (w *world) all() []*gitWorld { return append([]*gitWorld{w.gitWorld}, w.others...) }

func (w *world) engine() *Engine {
	e := &Engine{
		Store: state.Store{Root: filepath.Join(w.dir, "state")}, Slug: slug,
		New: state.State{Branch: branch}, Timeouts: config.DefaultUser().Timeouts,
		Host: fakeHost{w},
	}
	for i, g := range w.all() {
		r := g.repo
		r.Main = i == 0
		e.New.Repos = append(e.New.Repos, r)
		cfg, err := config.ParseRepo([]byte(g.config))
		must(w.t, err)
		e.NewConfigs = append(e.NewConfigs, cfg)
	}
	return e
}

type fakeHost struct{ w *world }

func (f fakeHost) Tools(st state.State) *Tools {
	t := &Tools{Sandbox: fakeSandbox{f.w}, Claude: fakeClaude{f.w}}
	for _, r := range st.Repos {
		for _, g := range f.w.all() {
			if g.repo.ID == r.ID {
				t.Repos = append(t.Repos, RepoTools{Git: fakeRepo{g}, Agent: fakeAgentRepo{f.w, g}})
			}
		}
	}
	return t
}

func (f fakeHost) Use(context.Context) (func() error, error) {
	f.w.users++
	return func() error { f.w.users--; return f.w.leaveErr }, nil
}

func (f fakeHost) Setup(context.Context) (func(), error) {
	if f.w.users == 0 || f.w.setup {
		f.w.t.Error("setup out of turn")
	}
	f.w.setup = true
	return func() { f.w.setup = false }, nil
}

func (w *gitWorld) commit(on, tree string) string {
	if w.spec[tree] == nil {
		w.spec[tree] = maps.Clone(w.spec[w.trees[w.head[on]]])
	}
	w.n++
	c := fmt.Sprintf("%sc%d", w.id, w.n)
	w.parents[c] = []string{w.head[on]}
	w.trees[c] = tree
	w.head[on] = c
	return c
}

func (w *gitWorld) agentCommits(trees ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, tree := range trees {
		files := maps.Clone(w.spec[w.last()])
		for name, text := range files {
			if path.Base(name) == openspec.TasksFile && !w.lazy {
				files[name] = openspec.MarkAll(text)
			}
		}
		w.spec[tree] = files
	}
	w.agent = append(w.agent, trees...)
	w.work = trees[len(trees)-1]
}

func (w *gitWorld) tick() { w.agentCommits(w.last() + "+plan") }

func (w *gitWorld) last() string {
	if n := len(w.agent); n > 0 {
		return w.agent[n-1]
	}
	return w.trees[w.head[branch]]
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

type fakeSandbox struct{ w *world }

func (f fakeSandbox) Guides(_ context.Context, change string, files map[string]string) ([]openspec.Guide, error) {
	f.w.up = true
	f.w.guided++
	return []openspec.Guide{{Artifact: "proposal", Instruction: "Write " + change, Context: files[openspec.Config]}}, nil
}

func (f fakeSandbox) CheckChange(_ context.Context, _ string, files map[string]string) ([]string, error) {
	f.w.up = true
	f.w.checked = append(f.w.checked, files)
	if len(f.w.problems) == 0 {
		return nil, nil
	}
	problems := f.w.problems[0]
	f.w.problems = f.w.problems[1:]
	return problems, nil
}

func (f fakeSandbox) Prepare(ctx context.Context, cfg []config.Repo, log io.Writer) (string, error) {
	f.w.up = true
	if len(cfg) != len(f.w.all()) {
		f.w.t.Errorf("%d configurations", len(cfg))
	}
	fmt.Fprintln(log, "preparing")
	if f.w.onPrepare != nil {
		return "", f.w.onPrepare(ctx)
	}
	return "2.1.300", f.w.prepareErr
}

func (f fakeSandbox) Check(context.Context) error {
	f.w.checks++
	return f.w.checkErr
}

func (f fakeSandbox) Remove(context.Context) error {
	if f.w.removeErr == nil {
		f.w.up = false
		f.w.removed++
	}
	return f.w.removeErr
}

func (f fakeSandbox) Shell(context.Context, []int, *os.File, *os.File, *os.File) error {
	f.w.up = true
	f.w.shells++
	return nil
}

func (f fakeSandbox) RunTests(ctx context.Context, _ string, i int, cmd string, out io.Writer) (int, error) {
	f.w.up = true
	g, call := f.w.all()[i], "tests"
	if i > 0 {
		call += " " + g.repo.Name
	}
	f.w.calls = append(f.w.calls, call)
	g.testCmds = append(g.testCmds, cmd)
	if f.w.onTests != nil {
		return f.w.onTests(ctx)
	}
	fmt.Fprintln(out, "test output "+g.repo.Name)
	return pop(&g.testCode), nil
}

func (f fakeSandbox) End(context.Context) error {
	f.w.stops++
	if f.w.stopErr == nil {
		f.w.up = false
	}
	return f.w.stopErr
}

type fakeAgentRepo struct {
	w *world
	g *gitWorld
}

func (f fakeAgentRepo) State(_ context.Context, since string) (Work, error) {
	f.w.up = true
	head := f.g.head[branch]
	if n := len(f.g.agent); n > 0 {
		head = fmt.Sprintf("agent-%d", n)
	}
	if f.g.foreign != "" {
		head = f.g.foreign
	}
	work := Work{Head: head, OnBranch: !f.g.detached}
	if head != since {
		work.Commits = []string{"abc1234 foreign"}
	}
	if f.g.work != f.g.last() {
		work.Changes = []string{f.g.work}
	}
	return work, nil
}

func (f fakeAgentRepo) change(suffix string, edit func(files map[string]string)) {
	f.w.up = true
	tree := f.g.last() + suffix
	files := maps.Clone(f.g.spec[f.g.last()])
	edit(files)
	f.g.spec[tree] = files
	f.g.agent, f.g.work = append(f.g.agent, tree), tree
}

func (f fakeAgentRepo) WriteFiles(_ context.Context, dir string, files map[string]string, _ string) error {
	f.change("+plan", func(all map[string]string) {
		maps.DeleteFunc(all, func(name, _ string) bool { return strings.HasPrefix(name, dir+"/") })
		for name, text := range files {
			all[dir+"/"+name] = text
		}
	})
	return nil
}

func (f fakeAgentRepo) ArchiveChange(_ context.Context, change, _ string) (string, error) {
	if f.g.refused != "" {
		return f.g.refused, nil
	}
	f.change("+archive", func(all map[string]string) {
		for name, text := range maps.Clone(all) {
			if rest, ok := strings.CutPrefix(name, openspec.ChangeDir(change)+"/"); ok {
				delete(all, name)
				all[openspec.ArchiveDir+"/2026-12-26-"+change+"/"+rest] = text
			}
		}
		if f.g.skewed != "" {
			all[f.g.skewed] = "surprise"
		}
	})
	return "", nil
}

func (f fakeAgentRepo) ReadFile(_ context.Context, name string) (string, error) {
	f.g.mu.Lock()
	defer f.g.mu.Unlock()
	return f.g.spec[f.g.last()][name], nil
}

func (f fakeAgentRepo) UpdateBase(context.Context, string) error {
	f.g.sentBase++
	return nil
}

func (f fakeAgentRepo) CommitLeftovers(_ context.Context, msg string) error {
	f.w.up = true
	if f.g.work != f.g.last() {
		if f.g.spec[f.g.work] == nil {
			f.g.spec[f.g.work] = maps.Clone(f.g.spec[f.g.last()])
		}
		f.g.leftoverMsg = append(f.g.leftoverMsg, msg)
		f.g.agent = append(f.g.agent, f.g.work)
	}
	return nil
}

func (f fakeAgentRepo) Import(_ context.Context, since string) (string, error) {
	b := branch
	f.w.up = true
	switch {
	case f.g.importErr != nil:
		return "", f.g.importErr
	case len(f.g.agent) == 0:
		return since, nil
	case f.g.head[b] != since:
		return "", errors.New("diverged history")
	}
	for _, tree := range f.g.agent {
		f.g.commit(b, tree)
	}
	f.g.agent = nil
	return f.g.head[b], nil
}

type fakeRepo struct{ w *gitWorld }

func (f fakeRepo) Resolve(_ context.Context, b string) (string, error) {
	return f.w.head[b], nil
}
func (f fakeRepo) UpdateBase(ctx context.Context, b string) (string, error) {
	if f.w.fetchErr != nil {
		return "", f.w.fetchErr
	}
	return f.Resolve(ctx, b)
}
func (f fakeRepo) OriginHead(ctx context.Context, b string) (string, error) { return f.Resolve(ctx, b) }
func (f fakeRepo) CompareURL(base, b string) string {
	return "https://github.com/me/" + f.w.repo.Name + "/compare/" + base + "..." + b
}
func (f fakeRepo) Push(_ context.Context, commit, b string) error {
	if f.w.pushErr == nil {
		f.w.pushed = append(f.w.pushed, commit+" "+b)
	}
	return f.w.pushErr
}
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
func (f fakeRepo) Files(_ context.Context, commit, dir string) (map[string]string, error) {
	out := map[string]string{}
	for name, text := range f.w.spec[f.w.trees[commit]] {
		if strings.HasPrefix(name, dir+"/") {
			out[name] = text
		}
	}
	return out, nil
}
func (f fakeRepo) File(_ context.Context, commit, name string) (string, bool, error) {
	text, found := f.w.spec[f.w.trees[commit]][name]
	if !found {
		text, found = f.w.source[name]
	}
	return text, found, nil
}
func (f fakeRepo) Exists(ctx context.Context, commit, name string) (bool, error) {
	_, found, err := f.File(ctx, commit, name)
	return found, err
}
func (f fakeRepo) Changed(_ context.Context, from, to string) (out []string, err error) {
	tree := func(name string) string {
		if t := f.w.trees[name]; t != "" {
			return t
		}
		return name
	}
	a, b := tree(from), tree(to)
	code := func(tree string) string { return strings.NewReplacer("+plan", "", "+archive", "").Replace(tree) }
	if code(a) != code(b) {
		out = append(out, "main.go")
	}
	old, now := f.w.spec[a], f.w.spec[b]
	for name, text := range now {
		if was, found := old[name]; !found || was != text {
			out = append(out, name)
		}
	}
	for name := range old {
		if _, found := now[name]; !found {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}
func (f fakeRepo) CommitTree(_ context.Context, c string) (string, error) {
	return f.w.trees[c], nil
}
func (f fakeRepo) Diff(_ context.Context, _, _, prefix string) (Diff, error) {
	f.w.prefixes = append(f.w.prefixes, prefix)
	return f.w.diff, nil
}
func (f fakeRepo) Digests(context.Context, string, string) ([]string, error) {
	return f.w.digests, nil
}
func (f fakeRepo) CountCommits(_ context.Context, from, to string) (int, error) {
	n := 0
	for ; to != from; to = f.w.parents[to][0] {
		n++
	}
	return n, nil
}
func (f fakeRepo) CheckMerge(context.Context, string, string) error {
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
		return "", errors.New("the main branch changed")
	}
	c := f.w.commit(base, f.w.trees[commit])
	f.w.parents[c] = append(f.w.parents[c], commit)
	return c, nil
}

type fakeClaude struct{ w *world }

func (w *world) answer(edit ...string) string {
	var steps, tests []string
	for i, g := range w.all()[:min(2, len(w.all()))] {
		steps = append(steps, fmt.Sprintf(`{"ref":null,"repo":%q,"change":"modify","text":"Change %s.","track":"work","files":["main.go"],"new_files":[],"needs":[],"evidence":[{"file":"main.go","start":1,"end":3,"focus_start":3,"focus_end":3,"focus_text":"func main() {}","reason":"It starts here."}]}`, g.repo.Name, g.repo.Name))
		tests = append(tests, fmt.Sprintf(`{"ref":null,"repo":%q,"step":%d,"text":"it runs"}`, g.repo.Name, i+1))
	}
	text := `{"goal":"Make it work.","questions":[],"decisions":[],"steps":[` + strings.Join(steps, ",") + `],"api_db":[],"tests":[` + strings.Join(tests, ",") + `],"out_of_scope":[],"behavior":[]}`
	return strings.NewReplacer(edit...).Replace(text)
}

func (f fakeClaude) Plan(ctx context.Context, r PlanRequest) ([]byte, error) {
	f.w.plans = append(f.w.plans, r)
	f.w.calls = append(f.w.calls, "plan")
	if f.w.onPlan != nil {
		text, err := f.w.onPlan(ctx)
		return []byte(text), err
	}
	return []byte(f.w.answer()), nil
}

func (f fakeClaude) Implement(ctx context.Context, r ImplementRequest) (string, error) {
	f.w.calls = append(f.w.calls, "implement")
	f.w.impls = append(f.w.impls, r)
	if f.w.onImplement != nil {
		return f.w.message, f.w.onImplement(ctx)
	}
	for _, g := range f.w.all() {
		g.agentCommits("impl-1", "impl-2")
	}
	return f.w.message, nil
}

func (f fakeClaude) Review(ctx context.Context, r ReviewRequest) (Review, error) {
	f.w.calls = append(f.w.calls, "review")
	f.w.reviews = append(f.w.reviews, r)
	if f.w.onReview != nil {
		return f.w.onReview(ctx)
	}
	return Review{Verdict: pop(&f.w.verdicts), Summary: "summary"}, nil
}

func (w *world) reply() []api.Reply {
	if len(w.replies) == 0 {
		return nil
	}
	return pop(&w.replies)
}

func (f fakeClaude) Fix(ctx context.Context, r FixRequest) ([]api.Reply, error) {
	f.w.calls = append(f.w.calls, "fix")
	f.w.fixes = append(f.w.fixes, r)
	if f.w.onFix != nil {
		return f.w.reply(), f.w.onFix(ctx)
	}
	f.w.agentCommits(fmt.Sprintf("fix-%d", len(f.w.fixes)))
	return f.w.reply(), nil
}

func (f fakeClaude) Preflight(context.Context) error { return f.w.authErr }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantCode(t *testing.T, err error, code int) {
	t.Helper()
	if got := ExitCode(err); got != code {
		t.Fatalf("exit code %d, want %d (error: %v)", got, code, err)
	}
}

func (w *world) state(e *Engine) state.State {
	w.t.Helper()
	st, running, err := e.Status(w.t.Context())
	must(w.t, err)
	if running {
		w.t.Fatal("the lock was not released")
	}
	return st
}

func (w *world) wantPhase(e *Engine, p state.Phase) state.State {
	w.t.Helper()
	st := w.state(e)
	if st.Phase != p {
		w.t.Fatalf("phase %s, want %s (blocked: %+v)", st.Phase, p, st.Blocked)
	}
	if st.Run.Active {
		w.t.Fatal("run.active was left on")
	}
	if w.users != 0 || w.setup {
		w.t.Fatal("the sandbox is still in use")
	}
	if w.up {
		w.t.Fatal("the sandbox was left running")
	}
	return st
}

func (w *world) wantBlocked(e *Engine, err error, r state.Reason) state.State {
	w.t.Helper()
	var b *BlockedError
	if !errors.As(err, &b) || b.Reason != r {
		w.t.Fatalf("error %v, want BLOCKED (%s)", err, r)
	}
	st := w.wantPhase(e, state.Blocked)
	if st.Blocked.Reason != r {
		w.t.Fatalf("reason %s, want %s", st.Blocked.Reason, r)
	}
	return st
}

func (w *world) wantCalls(want ...string) {
	w.t.Helper()
	if !slices.Equal(w.calls, want) {
		w.t.Fatalf("calls %v, want %v", w.calls, want)
	}
}

func (w *world) read(e *Engine, name string) string {
	w.t.Helper()
	data, err := os.ReadFile(e.Store.Task(slug).Path(name))
	must(w.t, err)
	return string(data)
}

func (w *world) planned(e *Engine) {
	w.t.Helper()
	must(w.t, e.Plan(w.t.Context(), "task"))
}

func (w *world) reviewed(e *Engine) {
	w.t.Helper()
	w.planned(e)
	must(w.t, approve(w.t.Context(), e))
	w.wantPhase(e, state.HumanReview)
}

func hang(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

var retryAt = time.Date(2027, 1, 1, 15, 0, 0, 0, time.UTC)

func approve(ctx context.Context, e *Engine) error {
	v, _, err := e.PlanView(ctx)
	if err != nil {
		return err
	}
	return e.Approve(ctx, api.PlanData{View: v}.Ref())
}

func accept(ctx context.Context, e *Engine, force bool) error {
	st, _, err := e.Status(ctx)
	if err != nil {
		return err
	}
	return e.Done(ctx, force, st.Commits())
}

func saveNotes(t *testing.T, task state.Task, notes []state.Note) {
	t.Helper()
	for i, n := range notes {
		n.ID = fmt.Sprint("n", i)
		_, err := task.SaveNote(n)
		must(t, err)
	}
}
