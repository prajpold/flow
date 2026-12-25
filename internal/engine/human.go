package engine

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/prajpold/flow/internal/state"
)

func (e *Engine) Check(ctx context.Context, a state.Action) error {
	return e.withTask(ctx, a, func(context.Context, *session) error { return nil })
}

func (e *Engine) PlanPath(ctx context.Context) (path string, err error) {
	err = e.withTask(ctx, state.ActEditPlan, func(ctx context.Context, s *session) error {
		path = s.task.Path(state.PlanFile)
		return nil
	})
	return path, err
}

type ReviewInfo struct {
	Name          string
	Worktree      string
	GitDir        string
	Base          string
	Head          string
	Changed       bool
	CriticalFiles []string
}

func (e *Engine) ReviewPreview(ctx context.Context) (out []ReviewInfo, err error) {
	err = e.withTask(ctx, state.ActReview, func(ctx context.Context, s *session) error {
		return s.each(func(i int, r state.Repo, git Repo) error {
			info := ReviewInfo{Name: r.Name, Worktree: r.Worktree, GitDir: r.GitDir, Base: r.BaseCommit}
			if info.Head, err = git.Head(ctx); err != nil {
				return err
			}
			tree, err := git.WorkTree(ctx)
			if err != nil {
				return err
			}
			base, err := git.CommitTree(ctx, info.Base)
			if err != nil {
				return err
			}
			info.Changed = tree != base
			if info.CriticalFiles, err = s.criticalFiles(ctx, i, tree); err != nil {
				return err
			}
			out = append(out, info)
			return nil
		})
	})
	return out, err
}

func (e *Engine) Up(ctx context.Context) error {
	return e.locked(ctx, func(ctx context.Context, s *session) error {
		if s.st.Phase == state.Idle {
			for i := range s.st.Repos {
				hash, err := s.Repos[i].Trust.Current(ctx)
				if err != nil {
					return s.named(i, usage("%v", err))
				}
				s.st.Repos[i].TrustHash = hash
			}
			s.Tools = e.Host.Tools(s.st, e.Output)
		} else if err := s.checkTrust(ctx); err != nil {
			return err
		}
		limit := time.Duration(e.Timeouts.Up)
		upCtx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		_, err := s.Container.Up(upCtx)
		if err != nil && ctx.Err() == nil && upCtx.Err() != nil {
			return fmt.Errorf("the container did not start within %s", limit)
		}
		return err
	})
}

func (e *Engine) Down(ctx context.Context) error {
	return e.locked(ctx, func(ctx context.Context, s *session) error {
		ctx, cancel := context.WithTimeout(ctx, shortTimeout)
		defer cancel()
		return s.Container.Stop(ctx)
	})
}

func (e *Engine) ApproveTrust(ctx context.Context, worktree string, save func() (hash string, err error)) error {
	return e.locked(ctx, func(_ context.Context, s *session) error {
		hash, err := save()
		if err != nil || s.st.Phase == state.Idle {
			return err
		}
		i := slices.IndexFunc(s.st.Repos, func(r state.Repo) bool { return r.Worktree == worktree })
		if i < 0 {
			return nil
		}
		return s.update(func(st *state.State) { st.Repos[i].TrustHash = hash })
	})
}

func (e *Engine) locked(ctx context.Context, fn func(context.Context, *session) error) error {
	ctx, s, err := e.open(ctx)
	if err != nil {
		return err
	}
	defer s.close()
	return fn(ctx, s)
}
