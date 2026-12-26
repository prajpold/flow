package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/state"
)

type world struct {
	t    *testing.T
	home string

	head     string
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
}

const slug = "feat-x-1"

func newHost(t *testing.T) *world {
	h := &world{t: t, home: t.TempDir(), head: "c0", main: "c0", verdict: state.Pass, user: config.DefaultUser()}
	h.env = Env{
		Interactive: true,
		Host:        host.Host{Home: h.home, Config: func() (config.User, error) { return h.user, nil }},
		Engine:      func(context.Context, host.Target) (*engine.Engine, error) { return h.engine(), nil },
		New: func(_ context.Context, n host.NewTask) (*host.Created, error) {
			h.asked = n
			return &host.Created{Engine: h.engine()}, nil
		},
	}
	return h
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

func (h *world) script(body string) string {
	h.t.Helper()
	path := filepath.Join(h.t.TempDir(), "program")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		h.t.Fatal(err)
	}
	return path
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

type agent struct{ h *world }

func (a agent) State(context.Context, string) (engine.Work, error) {
	return engine.Work{Head: a.h.head, OnBranch: true}, nil
}
func (a agent) CommitLeftovers(context.Context, string) error  { return nil }
func (a agent) Import(context.Context, string) (string, error) { return a.h.head, nil }
func (a agent) UpdateBase(context.Context, string) error       { return nil }

type repo struct{ h *world }

func (r repo) Resolve(context.Context, string) (string, error)           { return r.h.head, nil }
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

func (c fakeClaude) Plan(ctx context.Context, r engine.PlanRequest) (string, error) {
	fmt.Fprint(r.Log, c.h.log)
	if c.h.onPlan != nil {
		return "", c.h.onPlan(ctx)
	}
	return "# Task\x1b]0;swapped title\x07 plan", nil
}
func (c fakeClaude) Implement(context.Context, engine.ImplementRequest) error {
	c.h.head = "c1"
	return nil
}
func (c fakeClaude) Fix(context.Context, engine.FixRequest) error {
	c.h.head += "+fix"
	return nil
}
func (c fakeClaude) Review(context.Context, engine.ReviewRequest) (engine.Review, error) {
	return engine.Review{Verdict: c.h.verdict, Summary: "summary"}, nil
}
