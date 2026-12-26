package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/prajpold/flow/internal/state"
)

type MergeInfo struct {
	Branch string
	Repos  []RepoMerge
}

type RepoMerge struct {
	Name          string
	Base          string
	Commit        string
	BaseHead      string
	Commits       int
	CriticalFiles []string
	BaseMoved     bool
	AlreadyMerged bool
}

type Merged struct{ Name, Base, Commit string }

func (e *Engine) MergePreview(ctx context.Context) (info MergeInfo, err error) {
	err = e.withTask(ctx, state.ActMerge, func(ctx context.Context, s *session) error {
		info, err = s.mergeInfo(ctx, s.st.Repos)
		return err
	})
	return info, err
}

func (e *Engine) AcceptPreview(ctx context.Context) (info MergeInfo, err error) {
	err = e.accepting(ctx, func(ctx context.Context, s *session, repos []state.Repo) error {
		info, err = s.mergeInfo(ctx, repos)
		return err
	})
	return info, err
}

func (e *Engine) Merge(ctx context.Context, confirmed MergeInfo) (done []Merged, err error) {
	err = e.withTask(ctx, state.ActMerge, func(ctx context.Context, s *session) error {
		done, err = s.merge(ctx, confirmed, s.st.Repos, func() error { return nil })
		return err
	})
	return done, err
}

func (e *Engine) AcceptAndMerge(ctx context.Context, confirmed MergeInfo) (done []Merged, err error) {
	err = e.accepting(ctx, func(ctx context.Context, s *session, repos []state.Repo) error {
		before := s.st.Clone()
		done, err = s.merge(ctx, confirmed, repos, func() error { return s.approve(repos) })
		if errors.Is(err, ErrMergeConflict) && len(done) == 0 && before.Phase == state.HumanReview {
			err = errors.Join(err, s.update(func(st *state.State) { *st = before }))
		}
		return err
	})
	return done, err
}

func (e *Engine) accepting(ctx context.Context, fn func(context.Context, *session, []state.Repo) error) error {
	st, err := e.current()
	if err != nil {
		return err
	}
	if st.Phase == state.Done {
		return e.withTask(ctx, state.ActMerge, func(ctx context.Context, s *session) error { return fn(ctx, s, s.st.Repos) })
	}
	return e.withTask(ctx, state.ActDone, func(ctx context.Context, s *session) error {
		repos, err := s.approved(ctx, false)
		if err != nil {
			return err
		}
		return fn(ctx, s, repos)
	})
}

func (s *session) merge(ctx context.Context, confirmed MergeInfo, repos []state.Repo, approve func() error) (done []Merged, err error) {
	info, err := s.mergeInfo(ctx, repos)
	if err != nil {
		return nil, err
	}
	if !slices.EqualFunc(info.Repos, confirmed.Repos, func(a, b RepoMerge) bool {
		return a.Name == b.Name && a.Commit == b.Commit && a.Base == b.Base && a.BaseHead == b.BaseHead
	}) {
		return nil, usage("branch %s or the main branch changed after confirmation, confirm the merge again", info.Branch)
	}
	if err := approve(); err != nil {
		return nil, err
	}
	for _, m := range info.Repos {
		i := slices.IndexFunc(s.st.Repos, func(r state.Repo) bool { return r.Name == m.Name })
		commit, err := s.mergeRepo(ctx, i, m)
		if err != nil {
			if len(done) > 0 {
				err = fmt.Errorf("%w; already merged: %s, flow merge will finish the rest", err, names(done))
			}
			return done, s.named(i, err)
		}
		done = append(done, Merged{Name: m.Name, Base: m.Base, Commit: commit})
	}
	return done, nil
}

func names(done []Merged) string {
	var out []string
	for _, m := range done {
		out = append(out, m.Name)
	}
	return strings.Join(out, ", ")
}

func (s *session) mergeRepo(ctx context.Context, i int, m RepoMerge) (commit string, err error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	commit = m.BaseHead
	if !m.AlreadyMerged {
		lock, err := s.Store.LockRepo(ctx, s.st.Repos[i].ID)
		if err != nil {
			return "", err
		}
		defer lock.Release()
		commit, err = s.Repos[i].Git.Merge(ctx, m.Base, m.BaseHead, m.Commit, fmt.Sprintf("Merge branch '%s'", s.st.Branch))
		if err != nil {
			return "", refusedPush(m.Base, err)
		}
	}
	return commit, s.update(func(st *state.State) { st.Repos[i].MergeCommit = commit })
}

func (s *session) updateBase(ctx context.Context, r state.Repo, git Repo) (string, error) {
	lock, err := s.Store.LockRepo(ctx, r.ID)
	if err != nil {
		return "", err
	}
	defer lock.Release()
	return git.UpdateBase(ctx, r.BaseBranch)
}

func refusedPush(base string, err error) error {
	switch {
	case errors.Is(err, ErrBaseMoved):
		return usage("branch %s changed on GitHub after confirmation, confirm the merge again", base)
	case errors.Is(err, ErrProtected):
		return fmt.Errorf("%w; GitHub requires a pull request, run: flow push", err)
	}
	return err
}

func (s *session) conflict(ctx context.Context, bases map[int]string) error {
	release, err := s.Host.Setup(ctx)
	if err != nil {
		return err
	}
	defer release()
	var steps []string
	for _, i := range slices.Sorted(maps.Keys(bases)) {
		c, cancel := context.WithTimeout(ctx, shortTimeout)
		agent, err := s.agent(c, i)
		if err == nil {
			err = agent.UpdateBase(c, bases[i])
		}
		cancel()
		if err != nil {
			return s.named(i, fmt.Errorf("%w; the new %s could not be sent to the sandbox: %v", ErrMergeConflict, bases[i], err))
		}
		git := "git"
		if !s.st.Repos[i].Main {
			git = "git -C ../" + s.st.Repos[i].Dir
		}
		steps = append(steps, git+" merge origin/"+bases[i])
	}
	return fmt.Errorf("%w: open flow shell, run %s, resolve the conflict and commit, then run flow verify, flow done and flow merge",
		ErrMergeConflict, strings.Join(steps, " and "))
}

func (s *session) mergeInfo(ctx context.Context, repos []state.Repo) (MergeInfo, error) {
	info := MergeInfo{Branch: s.st.Branch}
	conflicts := map[int]string{}
	if err := s.requireAllClean(ctx); err != nil {
		return info, err
	}
	err := s.each(func(i int, _ state.Repo, git Repo) error {
		r := repos[i]
		if !r.ToMerge() {
			return nil
		}
		m, err := s.repoMerge(ctx, i, r, git)
		if errors.Is(err, ErrMergeConflict) {
			conflicts[i] = r.BaseBranch
			return nil
		}
		info.Repos = append(info.Repos, m)
		return err
	})
	if err == nil && len(conflicts) > 0 {
		err = s.conflict(ctx, conflicts)
	}
	return info, err
}

func (s *session) repoMerge(ctx context.Context, i int, r state.Repo, git Repo) (RepoMerge, error) {
	m := RepoMerge{Name: r.Name, Base: r.BaseBranch, Commit: r.ApprovedCommit}
	head, err := git.Resolve(ctx, s.st.Branch)
	if err != nil {
		return m, err
	}
	if head != m.Commit || r.ImportedCommit != m.Commit {
		return m, usage("the branch changed after flow done, run: flow verify")
	}
	if m.BaseHead, err = s.updateBase(ctx, r, git); err != nil {
		return m, err
	}
	if m.AlreadyMerged, err = git.IsAncestor(ctx, m.Commit, m.BaseHead); err != nil {
		return m, err
	}
	if !m.AlreadyMerged {
		if err := git.CheckMerge(ctx, m.BaseHead, m.Commit); err != nil {
			return m, err
		}
	}
	if m.Commits, err = git.CountCommits(ctx, r.BaseCommit, m.Commit); err != nil {
		return m, err
	}
	if m.CriticalFiles, err = s.criticalFiles(ctx, i, m.Commit); err != nil {
		return m, err
	}
	contained, err := git.IsAncestor(ctx, m.BaseHead, m.Commit)
	m.BaseMoved = !contained
	return m, err
}

func (s *session) criticalFiles(ctx context.Context, i int, to string) ([]string, error) {
	diff, err := s.Repos[i].Git.Diff(ctx, s.st.Repos[i].BaseCommit, to, "")
	return s.cfg[i].CriticalFiles(diff.Files), err
}
