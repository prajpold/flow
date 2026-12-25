package engine

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"

	"github.com/prajpold/flow/internal/config"
	"github.com/prajpold/flow/internal/state"
)

const (
	shortTimeout = 5 * time.Minute
	probeTimeout = 15 * time.Second
	signalGrace  = 10 * time.Second
	killGrace    = 2 * time.Second
	pollInterval = 200 * time.Millisecond
)

func (s *session) start(ctx context.Context, change func(*state.State)) error {
	err := s.update(func(st *state.State) {
		change(st)
		st.Blocked = nil
		st.Run = state.Run{Active: true, PID: os.Getpid(), StartedAt: time.Now().UTC()}
	})
	if err != nil {
		return err
	}
	if s.sent {
		if err := s.task.Archive(time.Now(), state.NotesFile); err != nil {
			return s.block(asHalt(err))
		}
	}
	if s.Slots > 0 {
		slot, err := s.Store.Slot(ctx, s.Slots, func() error {
			return s.update(func(st *state.State) { st.Run.Queued = true })
		})
		if err != nil {
			return s.block(asHalt(err))
		}
		defer slot.Release()
		if s.st.Run.Queued {
			if err := s.update(func(st *state.State) { st.Run.Queued = false }); err != nil {
				return s.block(asHalt(err))
			}
		}
	}
	for s.st.Phase.Working() {
		if err := s.next(ctx); err != nil {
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
	case state.StepFix:
		return s.fix(ctx)
	}
	return fmt.Errorf("unknown step %q in phase %s", s.st.Step, s.st.Phase)
}

func (s *session) ready(ctx context.Context, needsClaude bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := s.each(func(_ int, r state.Repo, git Repo) error {
		branch, err := git.Branch(ctx)
		if err != nil {
			return err
		}
		if branch != s.st.Branch {
			return stop(state.GitChanged, "the branch changed, go back to %s", s.st.Branch)
		}
		head, err := git.Head(ctx)
		if err != nil {
			return err
		}
		ok, err := git.IsAncestor(ctx, r.BaseCommit, head)
		if err != nil {
			return err
		}
		if !ok {
			return stop(state.GitChanged, "the task's starting commit %s is no longer part of the branch", r.BaseCommit)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if needsClaude {
		err := s.each(func(_ int, r state.Repo, _ Repo) error {
			if err := s.Auth.Preflight(ctx, r.Worktree); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return stop(state.AuthError, "%v", err)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return s.up(ctx)
}

func (s *session) up(ctx context.Context) error {
	err := s.each(func(i int, r state.Repo, _ Repo) error { return s.Repos[i].Trust.Check(ctx, r.TrustHash) })
	if err != nil {
		return err
	}
	upCtx, cancel := context.WithTimeout(ctx, time.Duration(s.Timeouts.Up))
	defer cancel()
	id, err := s.Container.Up(upCtx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if upCtx.Err() != nil {
			return stop(state.Timeout, "the container did not start within %s", time.Duration(s.Timeouts.Up))
		}
		return stop(state.ContainerError, "%v", err)
	}
	if id == s.st.Devcontainer.ContainerID {
		return nil
	}
	return s.update(func(st *state.State) { st.Devcontainer.ContainerID = id })
}

var errTimeout = errors.New("time limit exceeded")

func (s *session) exec(ctx context.Context, limit config.Duration, fn func(ctx context.Context, runID string) error) error {
	now := time.Now().UTC()
	runID := rand.Text()
	err := s.update(func(st *state.State) {
		st.Run = state.Run{
			Active: true, PID: os.Getpid(), RunID: runID,
			StartedAt: now, Deadline: now.Add(time.Duration(limit)),
		}
	})
	if err != nil {
		return err
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(limit))
	defer cancel()
	err = fn(runCtx, runID)
	if err == nil {
		return nil
	}
	timedOut := runCtx.Err() != nil
	if killErr := s.terminate(ctx, runID); killErr != nil {
		s.orphan = true
		if ctx.Err() == nil {
			return stop(state.ContainerError, "could not stop the process in the container: %v", killErr)
		}
	}
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case timedOut:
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
	case errors.As(err, &h), errors.As(err, &c), errors.Is(err, ErrContainer), errors.Is(err, context.Canceled):
		return err
	}
	return stop(state.ClaudeError, "%v", err)
}

func (t *Tools) terminate(ctx context.Context, runID string) error {
	ctx = context.WithoutCancel(ctx)
	gone := func() (bool, error) {
		c, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		alive, err := t.Container.Alive(c, runID)
		return !alive, err
	}
	if ok, err := gone(); err == nil && ok {
		return nil
	} else if err == nil {
		for _, step := range []struct {
			sig   syscall.Signal
			grace time.Duration
		}{{syscall.SIGINT, signalGrace}, {syscall.SIGTERM, signalGrace}, {syscall.SIGKILL, killGrace}} {
			c, cancel := context.WithTimeout(ctx, probeTimeout)
			_ = t.Container.Signal(c, runID, step.sig)
			cancel()
			for end := time.Now().Add(step.grace); time.Now().Before(end); time.Sleep(pollInterval) {
				ok, err := gone()
				if err != nil {
					break
				}
				if ok {
					return nil
				}
			}
		}
	}
	c, cancel := context.WithTimeout(ctx, shortTimeout)
	defer cancel()
	return t.Container.Stop(c)
}

func (s *session) settle(ctx context.Context) error {
	if !s.st.ImportPending() {
		return nil
	}
	err := s.up(ctx)
	if err == nil {
		err = s.importCommits(ctx)
	}
	if err != nil {
		return s.block(asHalt(err))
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
	head, err := s.Repos[i].Agent.Import(c, s.st.Branch, r.ImportedCommit)
	if errors.Is(err, ErrContainer) {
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

func (s *session) prepareAgentRepos(ctx context.Context) error {
	return s.each(func(i int, _ state.Repo, git Repo) error {
		head, err := git.Head(ctx)
		if err != nil {
			return err
		}
		c, cancel := context.WithTimeout(ctx, shortTimeout)
		defer cancel()
		if err := s.Repos[i].Agent.Prepare(c, s.st.Branch, head); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return stop(state.ContainerError, "could not prepare the agent repository: %v", err)
		}
		return s.update(func(st *state.State) { st.Repos[i].ImportedCommit = head })
	})
}

func (s *session) agentWork(ctx context.Context, name string, limit config.Duration, fn func(context.Context, Call) error) error {
	if err := s.prepareAgentRepos(ctx); err != nil {
		return err
	}
	err := s.update(func(st *state.State) {
		for i := range st.Repos {
			st.Repos[i].ImportPending = true
		}
	})
	if err != nil {
		return err
	}
	if err := s.claude(ctx, limit, fn); err != nil {
		if !s.orphan {
			_ = s.importCommits(context.WithoutCancel(ctx))
		}
		return err
	}
	err = s.each(func(i int, _ state.Repo, _ Repo) error {
		c, cancel := context.WithTimeout(ctx, shortTimeout)
		defer cancel()
		if err := s.Repos[i].Agent.CommitLeftovers(c, "flow: remaining changes after "+name); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return stop(state.ContainerError, "could not commit the agent changes: %v", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return s.importCommits(ctx)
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
	var repos []CallRepo
	if len(s.st.Repos) > 1 {
		dirs, err := s.Container.Dirs()
		if err != nil {
			return stop(state.ContainerError, "%v", err)
		}
		for i, r := range s.st.Repos {
			repos = append(repos, CallRepo{Name: r.Name, Dir: dirs[i]})
		}
	}
	partial := s.partial
	s.partial = false
	err = s.exec(ctx, limit, func(ctx context.Context, runID string) error {
		return fn(ctx, Call{RunID: runID, Partial: partial, Log: log, Raw: raw, Repos: repos})
	})
	if err != nil {
		return claudeErr(err, limit)
	}
	return nil
}
