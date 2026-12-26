package engine

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/state"
)

const shortTimeout = 5 * time.Minute

var errTimeout = errors.New("time limit exceeded")

func (s *session) start(ctx context.Context, change func(*state.State)) error {
	err := s.update(func(st *state.State) {
		change(st)
		st.Blocked = nil
		st.Run = active()
	})
	if err != nil {
		return err
	}
	if s.sent {
		if err := s.task.Archive(time.Now(), state.NotesFile); err != nil {
			return s.block(asHalt(err))
		}
	}
	s.freeNotes()
	release, err := s.slot(ctx)
	if err != nil {
		return s.block(asHalt(err))
	}
	defer release()
	return s.loop(ctx)
}

func active() state.Run {
	return state.Run{Active: true, PID: os.Getpid(), StartedAt: time.Now().UTC()}
}

func (s *session) slot(ctx context.Context) (release func(), err error) {
	if s.Slots < 1 {
		return func() {}, nil
	}
	release, err = s.Store.Slot(ctx, s.Slots, s.fixedPorts(), func() error {
		return s.update(func(st *state.State) { st.Run.Queued = true })
	})
	if err != nil {
		return nil, err
	}
	if s.st.Run.Queued {
		if err := s.update(func(st *state.State) { st.Run.Queued = false }); err != nil {
			release()
			return nil, err
		}
	}
	return release, nil
}

func (s *session) fixedPorts() []int {
	var out []int
	for _, c := range s.cfg {
		out = append(out, c.FixedPorts...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (s *session) loop(ctx context.Context) error {
	for s.st.Phase.Working() {
		err := s.next(ctx)
		if restErr := s.rest(ctx); restErr != nil {
			if err == nil {
				err = stop(state.EnvError, "%v", restErr)
			} else {
				err = fmt.Errorf("%w; %v", err, restErr)
			}
		}
		if err != nil {
			if !s.st.Phase.Working() {
				return err
			}
			return s.block(asHalt(err))
		}
	}
	if s.st.Phase == state.Blocked {
		return &BlockedError{Block: *s.st.Blocked}
	}
	return nil
}

func (s *session) rest(ctx context.Context) error {
	if !s.awake {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shortTimeout)
	defer cancel()
	if err := s.Sandbox.End(ctx); err != nil {
		return fmt.Errorf("could not end the processes of the task: %w", err)
	}
	s.awake = false
	return nil
}

func (s *session) next(ctx context.Context) error {
	switch s.st.Phase {
	case state.Plan:
		return s.plan(ctx)
	case state.Implement:
		return s.implement(ctx)
	}
	switch s.st.Step {
	case state.StepTests:
		return s.tests(ctx)
	case state.StepReview:
		return s.review(ctx)
	case state.StepArchive:
		return s.archive(ctx)
	case state.StepFix:
		return s.fix(ctx)
	}
	return fmt.Errorf("unknown step %q in phase %s", s.st.Step, s.st.Phase)
}

func (s *session) ready(ctx context.Context, needsClaude bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.wake(ctx); err != nil {
		return err
	}
	if err := s.Sandbox.Check(ctx); err != nil {
		return envErr(ctx, err)
	}
	if !needsClaude {
		return nil
	}
	err := s.Claude.Preflight(ctx)
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, ErrSandbox):
		return err
	}
	return stop(state.AuthError, "%v", err)
}

func envErr(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return stop(state.EnvError, "%v", err)
}

func (s *session) exec(ctx context.Context, limit config.Duration, fn func(ctx context.Context, runID string) error) error {
	runID := rand.Text()
	err := s.update(func(st *state.State) {
		st.Run = active()
		st.Run.RunID, st.Run.Deadline = runID, st.Run.StartedAt.Add(time.Duration(limit))
	})
	if err != nil {
		return err
	}
	if err := s.wake(ctx); err != nil {
		return err
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(limit))
	defer cancel()
	err = fn(runCtx, runID)
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case runCtx.Err() != nil:
		return errTimeout
	}
	return err
}

func claudeErr(err error, limit config.Duration) error {
	var (
		h *halt
		c *ClaudeFailure
	)
	switch {
	case errors.Is(err, errTimeout):
		return stop(state.Timeout, "the phase did not finish within %s", time.Duration(limit))
	case errors.As(err, &h), errors.As(err, &c), errors.Is(err, ErrSandbox), errors.Is(err, context.Canceled):
		return err
	}
	return stop(state.ClaudeError, "%v", err)
}

func (s *session) agent(ctx context.Context, i int) (AgentRepo, error) {
	return s.Repos[i].Agent, s.wake(ctx)
}

func (s *session) settle(ctx context.Context) error {
	if !s.st.ImportPending() {
		return nil
	}
	if err := s.importCommits(ctx); err != nil {
		if s.st.Phase == state.Blocked {
			return s.block(asHalt(err))
		}
		return err
	}
	return nil
}

func (s *session) importCommits(ctx context.Context) error {
	var first error
	for i, r := range s.st.Repos {
		if !r.ImportPending {
			continue
		}
		err := s.importRepo(ctx, i, r)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if first == nil {
			first = s.named(i, err)
		}
	}
	return first
}

func (s *session) importRepo(ctx context.Context, i int, r state.Repo) error {
	c, cancel := context.WithTimeout(ctx, shortTimeout)
	defer cancel()
	agent, err := s.agent(ctx, i)
	if err != nil {
		return err
	}
	head, err := agent.Import(c, r.ImportedCommit)
	if errors.Is(err, ErrSandbox) {
		return err
	}
	if err != nil {
		return stop(state.GitImportFailed, "could not import the agent commits: %v", err)
	}
	return s.update(func(st *state.State) {
		st.Repos[i].ImportedCommit = head
		st.Repos[i].ImportPending = false
	})
}

func (s *session) commitAndImport(ctx context.Context, message string) error {
	if err := s.expectCommits(); err != nil {
		return err
	}
	err := s.each(func(i int, _ state.Repo, _ Repo) error {
		c, cancel := context.WithTimeout(ctx, shortTimeout)
		defer cancel()
		agent, err := s.agent(ctx, i)
		if err != nil {
			return err
		}
		if err := agent.CommitLeftovers(c, message); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return stop(state.EnvError, "could not commit the changes: %v", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := s.importCommits(ctx); err != nil {
		return err
	}
	return s.protect(ctx)
}

func (s *session) expectCommits() error {
	return s.update(func(st *state.State) {
		for i := range st.Repos {
			st.Repos[i].ImportPending = true
		}
	})
}

func (s *session) flowCommit(ctx context.Context, i int, fn func(agent AgentRepo) error) error {
	if err := s.update(func(st *state.State) { st.Repos[i].ImportPending = true }); err != nil {
		return err
	}
	agent, err := s.agent(ctx, i)
	if err != nil {
		return err
	}
	if err := fn(agent); err != nil {
		return envErr(ctx, err)
	}
	if err := s.importRepo(ctx, i, s.st.Repos[i]); ctx.Err() == nil {
		return err
	}
	return ctx.Err()
}

func (s *session) agentWork(ctx context.Context, name string, limit config.Duration, fn func(context.Context, Call) error) error {
	if err := s.sameBranch(ctx); err != nil {
		return err
	}
	if err := s.expectCommits(); err != nil {
		return err
	}
	stopWatching, err := s.watchTasks(ctx)
	if err != nil {
		return err
	}
	err = s.claude(ctx, limit, fn)
	stopWatching()
	if err != nil {
		_ = s.importCommits(context.WithoutCancel(ctx))
		return err
	}
	return s.commitAndImport(ctx, "flow: remaining changes after "+name)
}

func (s *session) note(format string, args ...any) {
	file, err := s.task.OpenLog(state.AgentLog)
	if err != nil {
		return
	}
	defer file.Close()
	fmt.Fprintf(s.tee(file), "Note: "+format+"\n", args...)
}

func (e *Engine) tee(log io.Writer) io.Writer {
	if e.Output == nil {
		return log
	}
	return io.MultiWriter(log, e.Output)
}

func (s *session) claude(ctx context.Context, limit config.Duration, fn func(context.Context, Call) error) error {
	file, err := s.task.OpenLog(state.AgentLog)
	if err != nil {
		return err
	}
	defer file.Close()
	log := s.tee(file)
	raw, err := s.task.OpenLog(state.AgentJSONL)
	if err != nil {
		return err
	}
	defer raw.Close()
	fmt.Fprintf(log, "\n=== %s, round %d, %s ===\n", s.st.Label(), s.st.Round, time.Now().Format(time.RFC3339))
	partial := s.partial
	s.partial = false
	err = s.exec(ctx, limit, func(ctx context.Context, runID string) error {
		return fn(ctx, Call{RunID: runID, Partial: partial, Log: log, Raw: raw})
	})
	if err != nil {
		return claudeErr(err, limit)
	}
	return nil
}
