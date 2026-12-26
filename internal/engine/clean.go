package engine

import (
	"context"
	"time"

	"github.com/prajpold/flow/internal/state"
)

func (e *Engine) Clean(ctx context.Context) error {
	return e.withTask(ctx, state.ActClean, func(ctx context.Context, s *session) error {
		if err := s.nothingToLose(ctx); err != nil {
			return err
		}
		if err := s.Sandbox.Remove(ctx); err != nil {
			return err
		}
		s.awake = false
		for _, name := range []string{state.ToolsFile, state.ClaudeHomeFile} {
			if err := s.task.Remove(name); err != nil {
				return err
			}
		}
		return s.task.Archive(time.Now())
	})
}

func (s *session) nothingToLose(ctx context.Context) error {
	if s.st.Abandoned || s.st.ClaudeVersion == "" && s.st.Phase == state.Idle && s.st.Round == 1 {
		return nil
	}
	const drop = "flow reset --force and then flow clean drops them"
	if s.st.ImportPending() {
		return usage("the task has agent commits that were not imported; %s", drop)
	}
	err := s.each(func(i int, _ state.Repo, _ Repo) error {
		_, changes, err := s.agent(i).State(ctx)
		if err != nil {
			return err
		}
		if len(changes) > 0 {
			return usage("uncommitted changes in the sandbox: %s; %s", listed(changes), drop)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := s.expectCommits(); err != nil {
		return err
	}
	return s.importCommits(ctx)
}
