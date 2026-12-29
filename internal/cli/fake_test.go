package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/client"
	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/daemon"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/openspec"
	"github.com/prajpold/flow/internal/sock"
	"github.com/prajpold/flow/internal/state"
)

type world struct {
	t    *testing.T
	home string

	head     string
	files    map[string]map[string]string
	main     string
	diff     engine.Diff
	conflict bool
	tree     string
	pushed   string
	removed  bool

	verdict state.Verdict
	log     string
	onPlan  func(ctx context.Context) error

	user   config.User
	asked  host.NewTask
	env    Env
	stdout bytes.Buffer
	stderr bytes.Buffer

	stop func()
}

const slug = "feat-x-1"

func newHost(t *testing.T) *world {
	base, err := filepath.EvalSymlinks("/tmp")
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.MkdirTemp(base, "flow-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	h := &world{t: t, home: home, files: map[string]map[string]string{}, head: "c0", main: "c0", verdict: state.Pass, user: config.DefaultUser(), stop: func() {}}
	h.env = Env{
		Interactive: true,
		Host:        host.Host{Home: h.home, Config: func() (config.User, error) { return h.user, nil }},
		Engine:      func(context.Context, host.Target) (*engine.Engine, error) { return h.engine(), nil },
		Client:      &client.Client{Home: h.home, Program: "/usr/bin/false"},
	}
	t.Cleanup(func() { h.stop() })
	return h
}

func (h *world) serve() {
	h.t.Helper()
	if h.env.Client.Program == "" {
		return
	}
	h.env.Client.Program = ""
	dir := host.DataDir(h.home)
	if err := sock.Dir(dir); err != nil {
		h.t.Fatal(err)
	}
	l, err := sock.Listen(dir)
	if err != nil {
		h.t.Fatal(err)
	}
	s := &daemon.Server{Host: h.env.Host, Engine: h.env.Engine, Log: io.Discard, StopFor: time.Second, New: func(_ context.Context, n host.NewTask) (*host.Created, error) {
		n.Progress = nil
		h.asked = n
		return &host.Created{Engine: h.engine()}, nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, l) }()
	h.stop = func() {
		cancel()
		<-done
		h.stop = func() {}
		h.env.Client = &client.Client{Home: h.home, Program: "/usr/bin/false"}
	}
}

func (h *world) commit(name string, edit func(files map[string]string)) {
	files := map[string]string{}
	maps.Copy(files, h.files[h.head])
	edit(files)
	h.head = name
	h.files[name] = files
}

func (h *world) store() state.Store { return h.env.Host.Store() }

func (h *world) engine() *engine.Engine {
	return &engine.Engine{
		Store: state.Store{Root: host.DataDir(h.home)}, Slug: slug, Timeouts: h.user.Timeouts, Host: h,
		New: state.State{Branch: "feat/x", Repos: []state.Repo{{
			ID: "project-1", Name: "project", Main: true, Dir: "project", BaseBranch: "main", BaseCommit: "c0", ImportedCommit: "c0",
		}}},
		NewConfigs: []config.Repo{{TestCmd: "make test", MaxLoops: 2, BaseBranch: "main"}},
	}
}

func (h *world) Tools(state.State) *engine.Tools {
	return &engine.Tools{Sandbox: box{h}, Claude: fakeClaude{h}, Repos: []engine.RepoTools{{Git: repo{h}, Agent: agent{h}}}}
}

func (h *world) run(stdin string, args ...string) int {
	h.t.Helper()
	h.serve()
	h.stdout.Reset()
	h.stderr.Reset()
	h.env.Stdin, h.env.Stdout, h.env.Stderr = strings.NewReader(stdin), &h.stdout, &h.stderr
	return Run(h.t.Context(), h.env, args)
}

func (h *world) want(code int, stdin string, args ...string) {
	h.t.Helper()
	if got := h.run(stdin, args...); got != code {
		h.t.Fatalf("flow %v: code %d, want %d\nstdout: %s\nstderr: %s", args, got, code, &h.stdout, &h.stderr)
	}
}

func (h *world) wantPhase(p state.Phase) state.State {
	h.t.Helper()
	st, err := h.store().Task(slug).Load()
	if err != nil || st.Phase != p {
		h.t.Fatalf("phase %s (%v), want %s", st.Phase, err, p)
	}
	return st
}

func (h *world) contains(out *bytes.Buffer, want ...string) {
	h.t.Helper()
	for _, w := range want {
		if !strings.Contains(out.String(), w) {
			h.t.Fatalf("missing %q in:\n%s", w, out)
		}
	}
}

type box struct{ h *world }

func (b box) Prepare(context.Context, []config.Repo, io.Writer) (string, error) {
	return "2.1.300", nil
}
func (b box) Check(context.Context) error { return nil }
func (b box) RunTests(_ context.Context, _ string, _ int, _ string, out io.Writer) (int, error) {
	fmt.Fprintln(out, "tests: ok")
	return 0, nil
}
func (b box) Shell(context.Context, []int, *os.File, *os.File, *os.File) error { return nil }
func (b box) End(context.Context) error                                        { return nil }
func (b box) Remove(context.Context) error                                     { b.h.removed = true; return nil }

func (h *world) Use(context.Context) (func() error, error) { return func() error { return nil }, nil }
func (h *world) Setup(context.Context) (func(), error)     { return func() {}, nil }

func (b box) Guides(context.Context, string, map[string]string) ([]openspec.Guide, error) {
	return nil, nil
}
func (b box) CheckChange(context.Context, string, map[string]string) ([]string, error) {
	return nil, nil
}

type agent struct{ h *world }

func (a agent) WriteFiles(_ context.Context, dir string, files map[string]string, _ string) error {
	a.h.commit(a.h.head+"+plan", func(all map[string]string) {
		for name, text := range files {
			all[dir+"/"+name] = text
		}
	})
	return nil
}
func (a agent) ArchiveChange(_ context.Context, change, _ string) (string, error) {
	a.h.commit(a.h.head+"+archive", func(all map[string]string) {
		for name, text := range maps.Clone(all) {
			if rest, ok := strings.CutPrefix(name, openspec.ChangeDir(change)+"/"); ok {
				delete(all, name)
				all[openspec.ArchiveDir+"/2026-12-26-"+change+"/"+rest] = text
			}
		}
	})
	return "", nil
}
func (a agent) ReadFile(_ context.Context, name string) (string, error) {
	return a.h.files[a.h.head][name], nil
}

func (a agent) State(context.Context, string) (engine.Work, error) {
	return engine.Work{Head: a.h.head, OnBranch: true}, nil
}
func (a agent) CommitLeftovers(context.Context, string) error  { return nil }
func (a agent) Import(context.Context, string) (string, error) { return a.h.head, nil }
func (a agent) UpdateBase(context.Context, string) error       { return nil }

type repo struct{ h *world }

func (r repo) Files(_ context.Context, commit, dir string) (map[string]string, error) {
	files := map[string]string{}
	maps.Copy(files, r.h.files[commit])
	maps.DeleteFunc(files, func(name, _ string) bool { return !strings.HasPrefix(name, dir+"/") })
	return files, nil
}
func (r repo) File(_ context.Context, _, name string) (string, bool, error) {
	return "package main\n", name == "main.go", nil
}
func (r repo) Exists(_ context.Context, _, name string) (bool, error) {
	return name == "main.go", nil
}
func (r repo) Changed(_ context.Context, from, to string) (out []string, err error) {
	for name, text := range r.h.files[to] {
		if r.h.files[from][name] != text {
			out = append(out, name)
		}
	}
	return out, nil
}

func (r repo) Resolve(context.Context, string) (string, error)           { return r.h.head, nil }
func (r repo) Digests(context.Context, string, string) ([]string, error) { return nil, nil }
func (r repo) OriginHead(context.Context, string) (string, error)        { return r.h.main, nil }
func (r repo) UpdateBase(context.Context, string) (string, error)        { return r.h.main, nil }
func (r repo) MergeBase(context.Context, string, string) (string, error) { return "c0", nil }
func (r repo) CommitTree(_ context.Context, c string) (string, error)    { return c + r.h.tree, nil }
func (r repo) IsAncestor(_ context.Context, a, c string) (bool, error) {
	return a == c || a == "c0", nil
}
func (r repo) CheckMerge(context.Context, string, string) error {
	if r.h.conflict {
		return engine.ErrMergeConflict
	}
	return nil
}
func (r repo) Diff(context.Context, string, string, string) (engine.Diff, error) {
	return r.h.diff, nil
}
func (r repo) CountCommits(context.Context, string, string) (int, error) { return 3, nil }
func (r repo) Merge(context.Context, string, string, string, string) (string, error) {
	if r.h.conflict {
		return "", engine.ErrMergeConflict
	}
	r.h.main = "merged"
	return r.h.main, nil
}
func (r repo) Push(_ context.Context, commit, branch string) error {
	r.h.pushed = commit + " " + branch
	return nil
}
func (r repo) CompareURL(base, branch string) string {
	return "https://github.com/me/project/compare/" + base + "..." + branch
}

type fakeClaude struct{ h *world }

func (fakeClaude) Preflight(context.Context) error { return nil }

func (c fakeClaude) Plan(ctx context.Context, r engine.PlanRequest) ([]byte, error) {
	fmt.Fprint(r.Log, c.h.log)
	if c.h.onPlan != nil {
		return nil, c.h.onPlan(ctx)
	}
	return []byte(`{"goal":"Make the\u001b]0;swapped title\u0007 task work","questions":[],"decisions":[],"steps":[{"ref":null,"repo":"project","change":"modify",
		"text":"Start it","track":"work","files":["main.go"],"new_files":[],"needs":[],"evidence":[{"file":"main.go","start":1,"end":1,"focus_start":1,"focus_end":1,"focus_text":"package main","reason":"Here"}]}],
		"api_db":[],"tests":[{"ref":null,"repo":"project","step":1,"text":"it runs"}],"out_of_scope":[],"behavior":[]}`), nil
}
func (c fakeClaude) Implement(context.Context, engine.ImplementRequest) (string, error) {
	c.h.commit("c1", func(files map[string]string) {
		for name, text := range files {
			files[name] = openspec.MarkAll(text)
		}
		files["main.go"] = "changed"
	})
	return "", nil
}
func (c fakeClaude) Fix(context.Context, engine.FixRequest) ([]api.Reply, error) {
	c.h.commit(c.h.head+"+fix", func(map[string]string) {})
	return nil, nil
}
func (c fakeClaude) Review(context.Context, engine.ReviewRequest) (engine.Review, error) {
	return engine.Review{Verdict: c.h.verdict, Summary: "summary"}, nil
}
