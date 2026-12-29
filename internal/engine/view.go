package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
	"github.com/prajpold/flow/internal/state"
)

func (e *Engine) PlanView(ctx context.Context) (v plan.View, found bool, err error) {
	st, err := e.current()
	if err != nil {
		return v, false, err
	}
	task := e.Store.Task(e.Slug)
	if v.Plan, v.SHA, found, err = task.Plan(); err != nil || !found {
		return v, false, err
	}
	if v.Comments, err = task.Comments(); err != nil {
		return v, false, err
	}
	if v.Done, v.All, err = task.Progress(); err != nil {
		return v, false, err
	}
	v.Moved = map[string]bool{}
	tools := e.Host.Tools(st)
	for i, r := range st.Repos {
		if err := moved(ctx, tools.Repos[i].Git, r, v); err != nil {
			return v, false, fmt.Errorf("%s: %w", r.Name, err)
		}
	}
	return v, true, nil
}

func moved(ctx context.Context, git Repo, r state.Repo, v plan.View) error {
	files := map[string]bool{}
	for _, s := range v.Plan.Steps {
		for _, e := range s.Evidence {
			files[e.File] = files[e.File] || s.Repo == r.Name
		}
	}
	if len(files) == 0 {
		return nil
	}
	head, err := git.OriginHead(ctx, r.BaseBranch)
	if err != nil || head == r.BaseCommit {
		return err
	}
	names, err := git.Changed(ctx, r.BaseCommit, head)
	for _, name := range names {
		if files[name] {
			v.Moved[r.Name+"/"+name] = true
		}
	}
	return err
}

func (e *Engine) noting(ctx context.Context, a state.Action, fn func(task state.Task) error) error {
	lock, err := e.Store.LockNotes(ctx, e.Slug)
	if err != nil {
		return err
	}
	defer lock.Release()
	st, err := e.current()
	if err != nil {
		return err
	}
	if !st.Allows(a) {
		return notAllowed(st, a)
	}
	return fn(e.Store.Task(e.Slug))
}

func (e *Engine) Draft(ctx context.Context, c plan.Comment) (comments plan.Comments, err error) {
	err = e.noting(ctx, state.ActReplan, func(task state.Task) error {
		p, _, _, err := task.Plan()
		if err != nil {
			return err
		}
		if c.Revision != p.Revision {
			return coded(api.CodeStale, "the plan changed since you saw it, look at it again before you comment")
		}
		if comments, err = task.Comments(); err != nil {
			return err
		}
		if err := comments.Draft(p, c); err != nil {
			return err
		}
		return task.SaveComments(comments)
	})
	return comments, err
}

func (e *Engine) Notes() ([]api.Note, error) { return e.Store.Task(e.Slug).Notes() }

func (e *Engine) SaveNote(ctx context.Context, n api.Note) (notes []api.Note, err error) {
	err = e.noting(ctx, state.ActRework, func(task state.Task) error {
		notes, err = task.SaveNote(n)
		return err
	})
	return notes, err
}

func (e *Engine) SaveReview(ctx context.Context, c api.ReviewChange) (all api.Reviews, err error) {
	if c.Kind != api.PlanKind && c.Kind != api.CodeKind {
		return all, usage("there is no such review")
	}
	lock, err := e.Store.LockNotes(ctx, e.Slug)
	if err != nil {
		return all, err
	}
	defer lock.Release()
	st, err := e.current()
	if err != nil {
		return all, err
	}
	if st.Phase == state.Idle || st.Removing {
		return all, usage("there is nothing to review here")
	}
	return e.Store.Task(e.Slug).SaveReview(c, time.Now().UTC())
}
