package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/prajpold/flow/internal/state"
)

func (e *Engine) Clean(ctx context.Context) error {
	return e.withTask(ctx, state.ActClean, func(ctx context.Context, s *session) error {
		if saved, err := s.task.Load(); err != nil {
			return err
		} else if len(saved.Repos) == 0 {
			return usage("there is no task to clean here, for a list run: flow status --all")
		}
		if s.st.ImportPending() {
			return usage("the task has agent commits that were not imported, run flow resume or flow reset first")
		}
		states, err := e.Store.States()
		if err != nil {
			return err
		}
		shared := make([]bool, len(s.st.Repos))
		err = s.each(func(i int, r state.Repo, git Repo) error {
			shared[i] = slices.ContainsFunc(states, func(o state.State) bool {
				return o.Slug != s.st.Slug && o.Phase != state.Idle && o.Uses(r.Worktree)
			})
			if !r.Created || git.Gone() {
				return nil
			}
			if branch, err := git.Branch(ctx); err != nil {
				return err
			} else if branch == "" {
				return usage("directory %s has a detached HEAD, go back to a branch first", r.Worktree)
			}
			return s.requireClean(ctx, i)
		})
		if err != nil {
			return err
		}
		if err := s.Container.Remove(ctx); err != nil {
			return err
		}
		err = s.each(func(i int, r state.Repo, git Repo) error {
			if r.Created {
				if err := s.removeWorktree(ctx, r, git); err != nil {
					return err
				}
			}
			if shared[i] {
				return nil
			}
			return s.Repos[i].Agent.Remove()
		})
		if err != nil {
			return err
		}
		return s.task.Archive(time.Now())
	})
}

func (s *session) removeWorktree(ctx context.Context, r state.Repo, git Repo) error {
	lock, err := s.Store.LockRepo(ctx, r.ID)
	if err != nil {
		return err
	}
	defer lock.Release()
	if err := git.RemoveWorktree(ctx); err != nil {
		return err
	}
	_ = os.Remove(filepath.Dir(r.Worktree))
	return nil
}
