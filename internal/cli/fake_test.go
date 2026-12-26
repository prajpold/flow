package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/prajpold/flow/internal/auth"
	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/host"
	"github.com/prajpold/flow/internal/state"
	"github.com/prajpold/flow/internal/trust"
)

type world struct {
	t    *testing.T
	root string
	ws   string
	id   string

	branch   string
	head     string
	main     string
	diff     engine.Diff
	behind   bool
	conflict bool

	verdict state.Verdict
	log     string
	onPlan  func(ctx context.Context) error

	user   config.User
	env    Env
	stdout bytes.Buffer
	stderr bytes.Buffer
	saved  string
}

func newHost(t *testing.T) *world {
	h := &world{
		t: t, root: t.TempDir(), ws: t.TempDir(), id: "project-1", branch: "feat/x", head: "c0", main: "c0",
		verdict: state.Pass, user: config.DefaultUser(),
	}
	h.env = Env{
		Interactive: true,
		Config:      func() (config.User, error) { return h.user, nil },
		Engine:      func(context.Context, host.Target) (*engine.Engine, error) { return h.engine(), nil },
		Tokens:      h,
		Trust:       func(state.Repo) trust.Store { return trust.Store{Workspace: h.ws} },
	}
	return h
}

func (h *world) slug(branch string) string { return state.Slug(h.id, branch) }

func (h *world) engine() *engine.Engine {
	return &engine.Engine{
		Store: state.Store{Root: h.root}, Slug: h.slug("feat/x"), Timeouts: h.user.Timeouts, Host: h, Auth: box{h},
		New: state.State{Branch: "feat/x", Repos: []state.Repo{{
			ID: h.id, Name: "project", Main: true, Worktree: h.ws, GitDir: filepath.Join(h.ws, ".git"), CommonDir: filepath.Join(h.ws, ".git"),
		}}},
	}
}

func (h *world) Tools(state.State, io.Writer) *engine.Tools {
	return &engine.Tools{Container: box{h}, Claude: fakeClaude{h}, Repos: []engine.RepoTools{{Git: repo{h}, Agent: agent{box{h}}, Trust: box{h}}}}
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
	st, err := state.Store{Root: h.root}.Task(h.slug("feat/x")).Load()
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

func (h *world) Load(context.Context) (string, error) {
	if h.saved == "" {
		return "", auth.ErrNoSecret
	}
	return h.saved, nil
}

func (h *world) Save(_ context.Context, token string) error {
	h.saved = token
	return nil
}

type box struct{ h *world }

func (b box) Up(context.Context) (string, error) { return "box", nil }
func (b box) RunTests(_ context.Context, _, _, _ string, out io.Writer) (int, error) {
	fmt.Fprintln(out, "tests: ok")
	return 0, nil
}
func (b box) Alive(context.Context, string) (bool, error)            { return false, nil }
func (b box) Signal(context.Context, string, syscall.Signal) error   { return nil }
func (b box) Stop(context.Context) error                             { return nil }
func (b box) Prepare(context.Context, string, string) error          { return nil }
func (b box) CommitLeftovers(context.Context, string) error          { return nil }
func (b box) Import(context.Context, string, string) (string, error) { return b.h.head, nil }
func (b box) Check(context.Context, string) error                    { return nil }
func (b box) Current(context.Context) (string, error)                { return "trusted", nil }
func (b box) Dirs() ([]string, error)                                { return []string{"/workspaces/project"}, nil }
func (b box) Preflight(context.Context, string) error                { return nil }
func (b box) RepoConfig(context.Context, string) ([]byte, error) {
	return []byte(`{"test_cmd": "make test"}`), nil
}

func (b box) Remove(context.Context) error { return nil }

type agent struct{ box }

func (agent) Remove() error { return nil }

type repo struct{ h *world }

func (r repo) Branch(context.Context) (string, error)          { return r.h.branch, nil }
func (r repo) Head(context.Context) (string, error)            { return r.h.head, nil }
func (r repo) DefaultBranch(context.Context) (string, error)   { return "main", nil }
func (r repo) Resolve(context.Context, string) (string, error) { return r.h.main, nil }

func (r repo) UpdateBase(ctx context.Context, b string) (string, error)  { return r.Resolve(ctx, b) }
func (r repo) Clean(context.Context) (bool, error)                       { return true, nil }
func (r repo) HasSubmodules(context.Context) (bool, error)               { return false, nil }
func (r repo) MergeBase(context.Context, string, string) (string, error) { return "c0", nil }
func (r repo) WorkTree(context.Context) (string, error)                  { return r.h.head, nil }
func (r repo) CommitTree(_ context.Context, c string) (string, error)    { return c, nil }
func (r repo) IsAncestor(_ context.Context, a, c string) (bool, error) {
	return a == c || a == "c0", nil
}
func (r repo) Gone() bool                           { return false }
func (r repo) RemoveWorktree(context.Context) error { return nil }
func (r repo) CheckMerge(context.Context, string, string, string) error {
	if r.h.conflict {
		return engine.ErrMergeConflict
	}
	return nil
}
func (r repo) Diff(context.Context, string, string, string) (engine.Diff, error) {
	return r.h.diff, nil
}
func (r repo) CountCommits(context.Context, string, string) (int, error) { return 3, nil }
func (r repo) BehindOrigin(context.Context, string) (bool, error)        { return r.h.behind, nil }
func (r repo) Merge(context.Context, string, string, string, string) (string, error) {
	if r.h.conflict {
		return "", engine.ErrMergeConflict
	}
	r.h.main = "merged"
	return r.h.main, nil
}

type fakeClaude struct{ h *world }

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
