package engine

import (
	"context"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/state"
)

type RepoCode = api.RepoCode

func (e *Engine) Code(ctx context.Context) ([]RepoCode, error) {
	st, err := e.current()
	if err != nil {
		return nil, err
	}
	if st.Phase == state.Idle {
		return nil, usage("there is no task here")
	}
	s := &session{Engine: e, task: e.Store.Task(e.Slug), st: st, Tools: e.Host.Tools(st)}
	marks := s.task.Reviews().Code.Seen
	var out []RepoCode
	if s.cfg, err = s.configs(); err != nil {
		return nil, err
	}
	err = s.each(func(i int, r state.Repo, git Repo) error {
		c := RepoCode{Name: r.Name, Head: r.ImportedCommit}
		if st.Phase == state.Done && r.ApprovedCommit != "" {
			c.Head = r.ApprovedCommit
		}
		diff, err := git.Diff(ctx, r.BaseCommit, c.Head, "")
		if err != nil {
			return err
		}
		c.Diff, c.Files, c.Critical = diff.Text, diff.Files, s.cfg[i].CriticalFiles(diff.Files)
		if c.Digests, err = git.Digests(ctx, r.BaseCommit, c.Head); ctx.Err() != nil {
			return ctx.Err()
		} else if err != nil {
			c.Digests = nil
		}
		for _, f := range diff.Files {
			if isTestFile(f) {
				c.Tests = append(c.Tests, f)
			}
		}
		c.Since, err = sinceSeen(ctx, git, r, c.Head, marks)
		out = append(out, c)
		return err
	})
	placeRemarks(out, s.task.Remarks())
	return out, err
}
