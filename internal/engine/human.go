package engine

import (
	"context"
	"os"

	"github.com/prajpold/flow/internal/state"
)

func (e *Engine) Check(ctx context.Context, a state.Action) error {
	return e.withTask(ctx, a, func(context.Context, *session) error { return nil })
}

func (e *Engine) PlanPath(ctx context.Context) (path string, err error) {
	err = e.withTask(ctx, state.ActEditPlan, func(_ context.Context, s *session) error {
		path = s.task.Path(state.PlanFile)
		return nil
	})
	return path, err
}

func (e *Engine) Shell(ctx context.Context, ports []int, in, out, errOut *os.File) error {
	return e.withTask(ctx, state.ActShell, func(ctx context.Context, s *session) error {
		if err := s.wake(ctx); err != nil {
			return err
		}
		if err := s.Sandbox.Check(ctx); err != nil {
			return err
		}
		return s.Sandbox.Shell(ctx, ports, in, out, errOut)
	})
}
