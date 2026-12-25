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
	"github.com/prajpold/flow/internal/state"
)

// host to atrapa świata: jeden branch zadania, a drzewo plików to tekst równy
// nazwie commita.
type host struct {
	t    *testing.T
	root string // stan flow
	ws   string

	branch   string
	head     string
	main     string
	diff     engine.Diff
	behind   bool
	conflict bool

	verdict state.Verdict
	log     string // to, co agent wypisuje w trakcie pracy
	onPlan  func(ctx context.Context) error

	user   config.User
	env    Env
	stdout bytes.Buffer
	stderr bytes.Buffer
	saved  string
}

func newHost(t *testing.T) *host {
	h := &host{
		t: t, root: t.TempDir(), ws: t.TempDir(), branch: "feat/x", head: "c0", main: "c0",
		verdict: state.Pass, user: config.DefaultUser(),
	}
	h.env = Env{
		Interactive: true,
		Config:      func() (config.User, error) { return h.user, nil },
		Engine:      func(context.Context, string) (*engine.Engine, error) { return h.engine(), nil },
		Tokens:      h,
	}
	return h
}

func (h *host) engine() *engine.Engine {
	return &engine.Engine{
		Store: state.Store{Root: h.root}, Workspace: h.ws, GitDir: filepath.Join(h.ws, ".git"),
		Timeouts:  h.user.Timeouts,
		Container: box{h}, AgentRepo: box{h}, Repo: repo{h}, Claude: fakeClaude{h}, Trust: box{h}, Auth: box{h},
	}
}

// run wykonuje komendę; stdin to odpowiedzi człowieka.
func (h *host) run(stdin string, args ...string) int {
	h.stdout.Reset()
	h.stderr.Reset()
	h.env.Stdin, h.env.Stdout, h.env.Stderr = strings.NewReader(stdin), &h.stdout, &h.stderr
	return Run(h.t.Context(), h.env, args)
}

func (h *host) want(code int, stdin string, args ...string) {
	h.t.Helper()
	if got := h.run(stdin, args...); got != code {
		h.t.Fatalf("flow %v: kod %d, chcę %d\nstdout: %s\nstderr: %s", args, got, code, &h.stdout, &h.stderr)
	}
}

func (h *host) wantPhase(p state.Phase) state.State {
	h.t.Helper()
	st, err := state.Store{Root: h.root}.Task(state.Slug("feat/x")).Load()
	if err != nil || st.Phase != p {
		h.t.Fatalf("faza %s (%v), chcę %s", st.Phase, err, p)
	}
	return st
}

func (h *host) contains(out *bytes.Buffer, want ...string) {
	h.t.Helper()
	for _, w := range want {
		if !strings.Contains(out.String(), w) {
			h.t.Fatalf("brak %q w:\n%s", w, out)
		}
	}
}

// script tworzy program zastępujący edytor lub narzędzie do review.
func (h *host) script(body string) string {
	h.t.Helper()
	path := filepath.Join(h.t.TempDir(), "program")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		h.t.Fatal(err)
	}
	return path
}

func (h *host) Load(context.Context) (string, error) {
	if h.saved == "" {
		return "", auth.ErrNoSecret
	}
	return h.saved, nil
}

func (h *host) Save(_ context.Context, token string) error {
	h.saved = token
	return nil
}

type box struct{ h *host }

func (b box) Up(context.Context) (string, error) { return "box", nil }
func (b box) RunTests(_ context.Context, _, _ string, out io.Writer) (int, error) {
	fmt.Fprintln(out, "testy: ok")
	return 0, nil
}
func (b box) Alive(context.Context, string) (bool, error)            { return false, nil }
func (b box) Signal(context.Context, string, syscall.Signal) error   { return nil }
func (b box) Stop(context.Context) error                             { return nil }
func (b box) Prepare(context.Context, string, string) error          { return nil }
func (b box) CommitLeftovers(context.Context, string) error          { return nil }
func (b box) Import(context.Context, string, string) (string, error) { return b.h.head, nil }
func (b box) Check(context.Context) error                            { return nil }
func (b box) Preflight(context.Context, string) error                { return nil }
func (b box) RepoConfig(context.Context) ([]byte, error) {
	return []byte(`{"test_cmd": "make test"}`), nil
}

type repo struct{ h *host }

func (r repo) Branch(context.Context) (string, error)                    { return r.h.branch, nil }
func (r repo) Head(context.Context) (string, error)                      { return r.h.head, nil }
func (r repo) DefaultBranch(context.Context) (string, error)             { return "main", nil }
func (r repo) Resolve(context.Context, string) (string, error)           { return r.h.main, nil }
func (r repo) Clean(context.Context) (bool, error)                       { return true, nil }
func (r repo) HasSubmodules(context.Context) (bool, error)               { return false, nil }
func (r repo) MergeBase(context.Context, string, string) (string, error) { return "c0", nil }
func (r repo) WorkTree(context.Context) (string, error)                  { return r.h.head, nil }
func (r repo) CommitTree(_ context.Context, c string) (string, error)    { return c, nil }
func (r repo) IsAncestor(_ context.Context, a, c string) (bool, error) {
	return a == c || a == "c0", nil
}
func (r repo) Diff(context.Context, string, string) (engine.Diff, error) { return r.h.diff, nil }
func (r repo) CountCommits(context.Context, string, string) (int, error) { return 3, nil }
func (r repo) BehindOrigin(context.Context, string) (bool, error)        { return r.h.behind, nil }
func (r repo) Merge(context.Context, string, string, string, string) (string, error) {
	if r.h.conflict {
		return "", engine.ErrMergeConflict
	}
	r.h.main = "scalony"
	return r.h.main, nil
}

type fakeClaude struct{ h *host }

func (c fakeClaude) Plan(ctx context.Context, r engine.PlanRequest) (string, error) {
	fmt.Fprint(r.Log, c.h.log)
	if c.h.onPlan != nil {
		return "", c.h.onPlan(ctx)
	}
	return "# Plan\x1b]0;podmieniony tytuł\x07 zadania", nil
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
	return engine.Review{Verdict: c.h.verdict, Summary: "podsumowanie"}, nil
}
