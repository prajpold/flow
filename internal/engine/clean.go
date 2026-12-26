package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/prajpold/flow/internal/state"
)

func (e *Engine) Clean(ctx context.Context) error {
	return e.withTask(ctx, state.ActClean, func(ctx context.Context, s *session) error {
		if err := s.nothingToLose(ctx); err != nil {
			return err
		}
		return s.remove(ctx)
	})
}

func (e *Engine) Delete(ctx context.Context) (err error) {
	ctx, s, err := e.open(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.close(ctx)) }()
	if !s.neverUsed() {
		err := s.expectCommits()
		if err == nil {
			err = s.importCommits(ctx)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return fmt.Errorf("nothing was deleted, because the commits of the agent could not be saved: %w", err)
		}
	}
	err = s.update(func(st *state.State) {
		st.Phase, st.Blocked, st.Abandoned = state.Idle, nil, true
	})
	if err != nil {
		return err
	}
	if err := s.remove(ctx); err != nil {
		return err
	}
	return s.task.KeepAfterAll()
}

func (s *session) remove(ctx context.Context) error {
	if err := s.wake(ctx); err != nil {
		return err
	}
	release, err := s.Host.Setup(ctx)
	if err != nil {
		return err
	}
	defer release()
	if err := s.Sandbox.Remove(ctx); err != nil {
		return err
	}
	s.awake = false
	if err := s.task.Remove(state.ToolsFile); err != nil {
		return err
	}
	return s.task.Archive(time.Now())
}

func (s *session) neverUsed() bool {
	return s.st.Abandoned || s.st.Unprepared || s.st.ClaudeVersion == "" && s.st.Phase == state.Idle && s.st.Round == 1
}

func (s *session) nothingToLose(ctx context.Context) error {
	if s.neverUsed() {
		return nil
	}
	const drop = "flow reset --force and then flow clean drops them"
	if s.st.ImportPending() {
		return usage("the task has agent commits that were not imported; %s", drop)
	}
	err := s.each(func(i int, r state.Repo, _ Repo) error {
		w, err := s.work(ctx, i, r)
		if err != nil {
			return err
		}
		if len(w.Changes) > 0 {
			return usage("uncommitted changes in the sandbox: %s; %s", listed(w.Changes), drop)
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
