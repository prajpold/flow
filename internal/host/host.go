package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/prajpold/flow/internal/auth"
	"github.com/prajpold/flow/internal/claude"
	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/engine"
	"github.com/prajpold/flow/internal/gitx"
	"github.com/prajpold/flow/internal/repos"
	"github.com/prajpold/flow/internal/sandbox"
	"github.com/prajpold/flow/internal/state"
)

const GitHubHelper = "!gh auth git-credential"

type Host struct {
	Home    string
	Config  func() (config.User, error)
	Sbx     sandbox.CLI
	GitHub  repos.GitHub
	Helper  string
	BoxHome func(name string) string
	Free    func(dir string) (bytes uint64, err error)
}

func DataDir(home string) string   { return filepath.Join(home, ".local", "share", "flow") }
func ConfigDir(home string) string { return filepath.Join(home, ".config", "flow") }

func (h Host) Store() state.Store { return state.Store{Root: DataDir(h.Home)} }

func (h Host) Catalog() repos.Catalog {
	return repos.Catalog{Store: h.Store(), GitHub: h.GitHub, Helper: h.Helper, Now: time.Now}
}

func (h Host) free() (uint64, error) {
	if h.Free != nil {
		return h.Free(h.Home)
	}
	var s syscall.Statfs_t
	err := syscall.Statfs(h.Home, &s)
	return uint64(s.Bavail) * uint64(s.Bsize), err
}

func (h Host) box(name, task string) sandbox.Box {
	b := sandbox.Box{CLI: h.Sbx, Name: name, Task: task}
	if h.BoxHome != nil {
		b.Home = h.BoxHome(name)
	}
	return b
}

func (Host) limits(u config.User) sandbox.Limits {
	return sandbox.Limits{Memory: u.Sandbox.Memory, CPUs: u.Sandbox.CPUs, Timeout: time.Duration(u.Timeouts.Setup)}
}

func (h Host) Task(slug string) (*engine.Engine, error) {
	user, err := h.Config()
	if err != nil {
		return nil, err
	}
	provider, err := auth.New(user.AuthMode)
	if err != nil {
		return nil, err
	}
	return &engine.Engine{
		Store: h.Store(), Slug: slug, Timeouts: user.Timeouts, Slots: user.MaxParallelTasks,
		Host: tasks{h, user, provider},
	}, nil
}

type tasks struct {
	Host
	user     config.User
	provider auth.Provider
}

func (h tasks) Tools(st state.State) *engine.Tools {
	task := h.Store().Task(st.Slug)
	b := &box{Box: h.box(st.Sandbox, st.Slug), host: h, st: st, task: task}
	b.env, b.envErr = readEnv(task)
	agent := &claude.Claude{
		Box: b.With(b.env.Claude...), Auth: h.provider, ExtraArgs: h.user.ClaudeExtraArgs,
		Home: func() ([]byte, error) {
			data, err := task.Read(state.ClaudeHomeFile)
			return []byte(data), err
		},
	}
	t := &engine.Tools{Sandbox: b, Claude: agent}
	for i, r := range st.Repos {
		git := gitx.Bare(h.Store().RepoGit(r.ID), gitx.Remote{URL: r.URL, Helper: h.Helper})
		clone := sandbox.Clone{Box: b.Box, Dir: b.Dir(r.Dir), Git: git, Tmp: filepath.Join(task.Dir, "tmp")}
		b.clones = append(b.clones, clone)
		t.Repos = append(t.Repos, engine.RepoTools{Git: git, Agent: clone})
		repo := claude.Repo{Name: r.Name, Dir: clone.Dir}
		if i < len(b.env.Repos) {
			repo.Tools = b.env.Repos[i].Hint
		}
		agent.Repos = append(agent.Repos, repo)
	}
	return t
}

type toolEnv struct {
	Claude []string  `json:"claude"`
	Repos  []repoEnv `json:"repos"`
}

type repoEnv struct {
	Env  []string `json:"env"`
	Hint string   `json:"hint,omitempty"`
}

func readEnv(task state.Task) (env toolEnv, err error) {
	data, err := task.Read(state.ToolsFile)
	if err != nil || data == "" {
		return env, err
	}
	if err := json.Unmarshal([]byte(data), &env); err != nil {
		return env, fmt.Errorf("corrupted file %s: %w", task.Path(state.ToolsFile), err)
	}
	return env, nil
}

type Target struct {
	Task   string
	Action state.Action
}

func (h Host) Engine(_ context.Context, t Target) (*engine.Engine, error) {
	all, err := repos.Tasks(h.Store(), time.Now())
	if err != nil {
		return nil, err
	}
	if t.Task != "" {
		slugs, err := h.Store().Slugs()
		if err != nil {
			return nil, err
		}
		if slices.Contains(slugs, t.Task) {
			return h.Task(t.Task)
		}
		return nil, usage("there is no task %q, for a list run: flow status --all", t.Task)
	}
	var open []state.State
	for _, x := range all.Tasks {
		fits := x.State.Unfinished()
		if t.Action == state.ActClean {
			fits = x.State.Allows(state.ActClean)
		}
		if fits {
			open = append(open, x.State)
		}
	}
	switch {
	case len(open) == 1:
		return h.Task(open[0].Slug)
	case len(open) > 1:
		return nil, usage("there are several tasks, choose one with --task <slug>:\n%s", list(open))
	case len(all.Errors) > 0:
		return nil, errors.New(strings.Join(all.Errors, "\n"))
	case t.Action == state.ActClean:
		return nil, usage("there is no finished task to clean, for a list run: flow status --all")
	}
	return nil, usage("there is no unfinished task, start one with: flow plan \"<description>\"")
}

func list(states []state.State) string {
	var lines []string
	for _, st := range states {
		lines = append(lines, fmt.Sprintf("  %s  %s", st.Slug, st.Label()))
	}
	return strings.Join(lines, "\n")
}

func usage(format string, args ...any) error {
	return &engine.UsageError{Message: fmt.Sprintf(format, args...)}
}
