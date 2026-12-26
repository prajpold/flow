package engine

import (
	"context"
	"errors"
	"slices"

	"github.com/prajpold/flow/internal/state"
)

type PushInfo struct {
	Branch string
	Repos  []RepoPush
}

type RepoPush struct {
	Name          string
	Commit        string
	Commits       int
	CriticalFiles []string
	Verified      bool
	Pushed        bool
	URL           string
}

func (e *Engine) PushPreview(ctx context.Context) (info PushInfo, err error) {
	err = e.withTask(ctx, state.ActPush, func(ctx context.Context, s *session) error {
		info, err = s.pushInfo(ctx)
		return err
	})
	return info, err
}

func (e *Engine) Push(ctx context.Context, confirmed PushInfo) (done []RepoPush, err error) {
	err = e.withTask(ctx, state.ActPush, func(ctx context.Context, s *session) error {
		info, err := s.pushInfo(ctx)
		if err != nil {
			return err
		}
		same := func(a, b RepoPush) bool { return a.Name == b.Name && a.Commit == b.Commit }
		if !slices.EqualFunc(info.Repos, confirmed.Repos, same) {
			return usage("branch %s changed after confirmation, confirm the push again", info.Branch)
		}
		for _, p := range info.Repos {
			i := slices.IndexFunc(s.st.Repos, func(r state.Repo) bool { return r.Name == p.Name })
			if err := s.pushRepo(ctx, i, p); err != nil {
				return s.named(i, err)
			}
			done = append(done, p)
		}
		return nil
	})
	return done, err
}

func (s *session) pushInfo(ctx context.Context) (PushInfo, error) {
	info := PushInfo{Branch: s.st.Branch}
	if s.st.Merged() {
		return info, usage("the task is already merged")
	}
	if err := s.requireAllClean(ctx); err != nil {
		return info, err
	}
	err := s.each(func(i int, r state.Repo, git Repo) error {
		commit := r.ImportedCommit
		if s.st.Phase == state.Done {
			commit = r.ApprovedCommit
		}
		if commit == r.BaseCommit || r.MergeCommit != "" {
			return nil
		}
		p := RepoPush{Name: r.Name, Commit: commit, Pushed: r.PushedCommit == commit, URL: git.CompareURL(r.BaseBranch, s.st.Branch)}
		tree, err := git.CommitTree(ctx, commit)
		if err != nil {
			return err
		}
		p.Verified = tree == r.VerifiedTree
		if p.Commits, err = git.CountCommits(ctx, r.BaseCommit, commit); err != nil {
			return err
		}
		p.CriticalFiles, err = s.criticalFiles(ctx, i, commit)
		info.Repos = append(info.Repos, p)
		return err
	})
	if err == nil && len(info.Repos) == 0 {
		return info, usage("there are no changes to push")
	}
	return info, err
}

func (s *session) pushRepo(ctx context.Context, i int, p RepoPush) error {
	if err := ctx.Err(); err != nil || p.Pushed {
		return err
	}
	lock, err := s.Store.LockRepo(ctx, s.st.Repos[i].ID)
	if err != nil {
		return err
	}
	defer lock.Release()
	err = s.Repos[i].Git.Push(ctx, p.Commit, s.st.Branch)
	if errors.Is(err, ErrBaseMoved) {
		return usage("branch %s on GitHub has commits that this task does not have, flow does not overwrite them", s.st.Branch)
	}
	if err != nil {
		return err
	}
	return s.update(func(st *state.State) { st.Repos[i].PushedCommit = p.Commit })
}
