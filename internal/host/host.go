package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/prajpold/flow/internal/auth"
	"github.com/prajpold/flow/internal/claude"
	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/devcontainer"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/repos"
	"github.com/prajpold/flow/internal/state"
	"github.com/prajpold/flow/internal/trust"
)

type Host struct {
	Home   string
	Config func() (config.User, error)
	Tokens auth.SecretStore
}

func StateDir(home string) string  { return filepath.Join(home, ".local", "state", "flow") }
func ConfigDir(home string) string { return filepath.Join(home, ".config", "flow") }

func (h Host) Store() state.Store { return state.Store{Root: StateDir(h.Home)} }

func Git(r state.Repo) gitx.Repo {
	return gitx.Repo{Root: r.Worktree, GitDir: r.GitDir, Common: r.CommonDir}
}

func (h Host) Trust(r state.Repo) trust.Store {
	return trust.Store{Dir: filepath.Join(h.Store().RepoDir(r.ID), "trust"), Workspace: r.Worktree, Main: r.Main}
}

func (h Host) Task(slug string) (*engine.Engine, error) {
	user, err := h.Config()
	if err != nil {
		return nil, err
	}
	provider, err := auth.New(user.AuthMode, h.Tokens)
	if err != nil {
		return nil, err
	}
	return &engine.Engine{
		Store: h.Store(), Slug: slug, Timeouts: user.Timeouts, Slots: user.MaxParallelTasks,
		Host: tools{h, user, provider}, Auth: provider,
	}, nil
}

type tools struct {
	Host
	user     config.User
	provider auth.Provider
}

func (h tools) Tools(st state.State, output io.Writer) *engine.Tools {
	box := &devcontainer.Container{
		Task: st.Slug, Home: h.Home, AllowUnsafe: h.user.AllowUnsafeContainer, Log: output,
		Private: []string{StateDir(h.Home), ConfigDir(h.Home)},
	}
	t := &engine.Tools{
		Container: box,
		Claude:    &claude.Claude{Box: box, Auth: h.provider, ExtraArgs: h.user.ClaudeExtraArgs},
	}
	for i, r := range st.Repos {
		if i == 0 {
			box.Trust, box.Hash = h.Trust(r), r.TrustHash
		}
		box.Repos = append(box.Repos, devcontainer.Repo{Git: Git(r), Name: r.Name, StateDir: h.Store().RepoDir(r.ID)})
		t.Repos = append(t.Repos, engine.RepoTools{Git: Git(r), Agent: devcontainer.AgentRepo{Box: box, I: i}, Trust: h.Trust(r)})
	}
	return t
}

func find(ctx context.Context, dir string) (gitx.Repo, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return gitx.Repo{}, err
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return gitx.Repo{}, &engine.UsageError{Message: "no such directory: " + dir}
	}
	repo, err := gitx.Find(ctx, dir)
	if errors.Is(err, gitx.ErrNotRepo) {
		err = &engine.UsageError{Message: err.Error()}
	}
	return repo, err
}

func describe(r gitx.Repo) state.Repo {
	info := repos.Of(r)
	return state.Repo{ID: info.ID, Name: info.Name, Worktree: r.Root, GitDir: r.GitDir, CommonDir: r.Common}
}

type Target struct {
	Dir    string
	Task   string
	Own    bool
	Action state.Action
}

func (h Host) Engine(ctx context.Context, t Target) (*engine.Engine, error) {
	states, err := h.Store().States()
	if err != nil {
		return nil, err
	}
	if t.Task != "" {
		if t.Dir != "" {
			return nil, &engine.UsageError{Message: "--task and --repo exclude each other"}
		}
		if !slices.ContainsFunc(states, func(st state.State) bool { return st.Slug == t.Task }) {
			return nil, &engine.UsageError{Message: fmt.Sprintf("there is no task %q, for a list run: flow status --all", t.Task)}
		}
		return h.Task(t.Task)
	}
	repo, err := find(ctx, t.Dir)
	if err != nil {
		return nil, err
	}
	branch, err := repo.Branch(ctx)
	if err != nil {
		return nil, err
	}
	if st, ok := inWorktree(states, repo.Root, branch); ok {
		return h.Task(st.Slug)
	}
	if !t.Own {
		id := repo.ID()
		var open []state.State
		for _, st := range states {
			fits := st.Phase != state.Idle && !st.Merged()
			if t.Action == state.ActClean {
				fits = st.Allows(state.ActClean) && st.Main().Created
			}
			if fits && slices.ContainsFunc(st.Repos, func(r state.Repo) bool { return r.ID == id }) {
				open = append(open, st)
			}
		}
		if len(open) == 1 {
			return h.Task(open[0].Slug)
		}
		if len(open) > 1 {
			return nil, &engine.UsageError{Message: "this repository has several tasks, choose one with --task <slug>:\n" + list(open)}
		}
	}
	r := describe(repo)
	r.Main = true
	e, err := h.Task(state.Slug(r.ID, branch))
	if err == nil {
		e.New = state.State{Branch: branch, Repos: []state.Repo{r}}
	}
	return e, err
}

func inWorktree(states []state.State, root, branch string) (state.State, bool) {
	var created state.State
	for _, st := range states {
		for _, r := range st.Repos {
			switch {
			case r.Worktree != root:
			case st.Branch == branch && (r.Created || st.Phase != state.Idle):
				return st, true
			case r.Created:
				created = st
			}
		}
	}
	return created, created.Slug != ""
}

func list(states []state.State) string {
	var lines []string
	for _, st := range states {
		lines = append(lines, fmt.Sprintf("  %s  %s", st.Slug, st.Label()))
	}
	return strings.Join(lines, "\n")
}
