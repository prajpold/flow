// Package host łączy silnik z prawdziwym światem: Gitem, Dockerem, Claude'em
// i katalogami użytkownika. Korzystają z niego CLI i TUI.
package host

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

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

// StateDir i ConfigDir są takie same na macOS i Linuksie.
func StateDir(home string) string  { return filepath.Join(home, ".local", "state", "flow") }
func ConfigDir(home string) string { return filepath.Join(home, ".config", "flow") }

func (h Host) Store() state.Store { return state.Store{Root: StateDir(h.Home)} }

// Git zwraca worktree zapisany w stanie zadania.
func Git(r state.Repo) gitx.Repo {
	return gitx.Repo{Root: r.Worktree, GitDir: r.GitDir, Common: r.CommonDir}
}

func (h Host) Trust(r state.Repo) trust.Store {
	return trust.Store{Dir: filepath.Join(h.Store().RepoDir(r.ID), "trust"), Workspace: r.Worktree}
}

// Task zwraca silnik zadania o tym slugu.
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
		Store: h.Store(), Slug: slug, Timeouts: user.Timeouts,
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

// find znajduje worktree, do którego należy katalog. Pusty to bieżący.
func find(ctx context.Context, dir string) (gitx.Repo, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return gitx.Repo{}, err
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return gitx.Repo{}, &engine.UsageError{Message: "nie ma katalogu " + dir}
	}
	repo, err := gitx.Find(ctx, dir)
	if errors.Is(err, gitx.ErrNotRepo) {
		err = &engine.UsageError{Message: err.Error()}
	}
	return repo, err
}

// describe opisuje worktree jako repozytorium zadania.
func describe(r gitx.Repo) state.Repo {
	info := repos.Of(r)
	return state.Repo{ID: info.ID, Name: info.Name, Worktree: r.Root, GitDir: r.GitDir, CommonDir: r.Common}
}

// Here zwraca zadanie, do którego należy katalog, a gdy go nie ma, silnik
// gotowy na nowe zadanie na otwartym branchu.
func (h Host) Here(ctx context.Context, dir string) (*engine.Engine, error) {
	repo, err := find(ctx, dir)
	if err != nil {
		return nil, err
	}
	branch, err := repo.Branch(ctx)
	if err != nil {
		return nil, err
	}
	states, err := h.Store().States()
	if err != nil {
		return nil, err
	}
	for _, st := range states {
		if st.Branch == branch && st.Uses(repo.Root) {
			return h.Task(st.Slug)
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
