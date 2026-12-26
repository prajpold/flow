package engine

import (
	"context"
	"fmt"

	"github.com/prajpold/flow/internal/plan"
	"github.com/prajpold/flow/internal/state"
)

func (e *Engine) PlanView(ctx context.Context) (v plan.View, found bool, err error) {
	st, err := e.current()
	if err != nil {
		return v, false, err
	}
	task := e.Store.Task(e.Slug)
	if v.Plan, _, found, err = task.Plan(); err != nil || !found {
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

func (e *Engine) Draft(id, text string) (plan.Comments, error) {
	lock, err := e.Store.Lock(e.Slug)
	if err != nil {
		return plan.Comments{}, err
	}
	defer lock.Release()
	st, err := e.current()
	if err != nil {
		return plan.Comments{}, err
	}
	if !st.Allows(state.ActReplan) {
		return plan.Comments{}, notAllowed(st, state.ActReplan)
	}
	task := e.Store.Task(e.Slug)
	p, _, _, err := task.Plan()
	if err != nil {
		return plan.Comments{}, err
	}
	comments, err := task.Comments()
	if err != nil {
		return comments, err
	}
	comments.Draft(p, id, text)
	return comments, task.SaveComments(comments)
}
