package engine

import (
	"context"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/state"
)

type RepoCode struct {
	Name     string
	Worktree string
	Head     string
	Diff     string
	Files    []string
	Critical []string
}

func (e *Engine) Code(ctx context.Context) ([]RepoCode, error) {
	st, err := e.current()
	if err != nil {
		return nil, err
	}
	if st.Phase == state.Idle {
		return nil, usage("there is no task here")
	}
	s := &session{Engine: e, task: e.Store.Task(e.Slug), st: st, Tools: e.Host.Tools(st, nil)}
	var out []RepoCode
	err = s.each(func(_ int, r state.Repo, git Repo) error {
		if git.Gone() {
			return usage("directory %s is gone", r.Worktree)
		}
		data, err := s.task.Read(state.ConfigPath(r.ID))
		if err != nil {
			return err
		}
		cfg, err := config.ParseRepo([]byte(data))
		if err != nil {
			return err
		}
		c := RepoCode{Name: r.Name, Worktree: r.Worktree}
		if c.Head, err = git.Head(ctx); err != nil {
			return err
		}
		to := r.ApprovedCommit
		if st.Phase != state.Done || to == "" {
			if to, err = git.WorkTree(ctx); err != nil {
				return err
			}
		}
		diff, err := git.Diff(ctx, r.BaseCommit, to, "")
		if err != nil {
			return err
		}
		c.Diff, c.Files, c.Critical = diff.Text, diff.Files, cfg.CriticalFiles(diff.Files)
		out = append(out, c)
		return nil
	})
	return out, err
}
