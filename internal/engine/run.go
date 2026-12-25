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
	// shortTimeout ogranicza krótkie operacje w kontenerze, na przykład
	// przeniesienie commitów, żeby zawieszony Docker nie zatrzymał flow.
	shortTimeout = 5 * time.Minute
	probeTimeout = 15 * time.Second
	signalGrace  = 10 * time.Second
	killGrace    = 2 * time.Second
	pollInterval = 200 * time.Millisecond
)

// start zapisuje przejście do fazy roboczej i prowadzi pracę, aż zadanie
// stanie w fazie, w której decyduje człowiek.
func (s *session) start(ctx context.Context, change func(*state.State)) error {
	err := s.update(func(st *state.State) {
		change(st)
		st.Blocked = nil
		st.Run = state.Run{Active: true, PID: os.Getpid(), StartedAt: time.Now().UTC()}
	})
	if err != nil {
		return err
	}
	for s.st.Phase.Working() {
		if err := s.next(ctx); err != nil {
			// Krok mógł już zapisać fazę końcową i nie udać się dopiero przy
			// porządkach. Takiego wyniku nie cofamy.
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

// next wykonuje jeden krok i zapisuje jego wynik.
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
	return fmt.Errorf("nieznany krok %q w fazie %s", s.st.Step, s.st.Phase)
}

// ready to kontrola przed każdym krokiem (§5.5 pkt 5) i start kontenera.
// Zatwierdzenie sprawdza przed startem, bo devcontainer up może wykonać
// komendę na hoście.
func (s *session) ready(ctx context.Context, needsClaude bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	branch, err := s.Repo.Branch(ctx)
	if err != nil {
		return err
	}
	if branch != s.st.Branch {
		return stop(state.GitChanged, "zmienił się branch, wróć na %s", s.st.Branch)
	}
	head, err := s.Repo.Head(ctx)
	if err != nil {
		return err
	}
	ok, err := s.Repo.IsAncestor(ctx, s.st.BaseCommit, head)
	if err != nil {
		return err
	}
	if !ok {
		return stop(state.GitChanged, "commit początkowy zadania %s nie należy już do brancha", s.st.BaseCommit)
	}
	if needsClaude {
		if err := s.Auth.Preflight(ctx, s.Workspace); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return stop(state.AuthError, "%v", err)
		}
	}
	return s.up(ctx)
}

func (s *session) up(ctx context.Context) error {
	if err := s.Trust.Check(ctx); err != nil {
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
			return stop(state.Timeout, "kontener nie wstał w czasie %s", time.Duration(s.Timeouts.Up))
		}
		return stop(state.ContainerError, "%v", err)
	}
	if id == s.st.Devcontainer.ContainerID {
		return nil
	}
	return s.update(func(st *state.State) { st.Devcontainer.ContainerID = id })
}

var errTimeout = errors.New("przekroczony limit czasu")

// exec uruchamia długą komendę w kontenerze. Gdy skończy się błędem, pilnuje,
// żeby nie został po niej działający proces.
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
			return stop(state.ContainerError, "nie udało się zatrzymać procesu w kontenerze: %v", killErr)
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

// claudeErr rozpoznaje błąd fazy Claude'a.
func claudeErr(err error, limit config.Duration) error {
	var (
		h *halt
		c *ClaudeFailure
	)
	switch {
	case errors.Is(err, errTimeout):
		return stop(state.Timeout, "faza nie skończyła się w czasie %s", time.Duration(limit))
	case errors.As(err, &h), errors.As(err, &c), errors.Is(err, ErrContainer), errors.Is(err, context.Canceled):
		return err
	}
	return stop(state.ClaudeError, "%v", err)
}

// terminate zatrzymuje grupę procesów: SIGINT, SIGTERM, SIGKILL, a na końcu
// cały kontener. Działa także po anulowaniu ctx.
func (e *Engine) terminate(ctx context.Context, runID string) error {
	ctx = context.WithoutCancel(ctx)
	gone := func() (bool, error) {
		c, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		alive, err := e.Container.Alive(c, runID)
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
			// Błąd sygnału nie przerywa: o wyniku decyduje sprawdzenie grupy.
			_ = e.Container.Signal(c, runID, step.sig)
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
	return e.Container.Stop(c)
}

// settle przenosi commity, które zostały w repozytorium agenta po przerwanej
// pracy. Zadanie jest wtedy w BLOCKED i przy błędzie w nim zostaje.
func (s *session) settle(ctx context.Context) error {
	if !s.st.ImportPending {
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
	c, cancel := context.WithTimeout(ctx, shortTimeout)
	defer cancel()
	head, err := s.AgentRepo.Import(c, s.st.Branch, s.st.ImportedCommit)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, ErrContainer) {
			return err
		}
		return stop(state.GitImportFailed, "nie udało się przenieść commitów agenta: %v", err)
	}
	return s.update(func(st *state.State) {
		st.ImportedCommit = head
		st.ImportPending = false
	})
}

// prepareAgentRepo daje agentowi aktualny branch, razem z commitami człowieka.
func (s *session) prepareAgentRepo(ctx context.Context) error {
	head, err := s.Repo.Head(ctx)
	if err != nil {
		return err
	}
	c, cancel := context.WithTimeout(ctx, shortTimeout)
	defer cancel()
	if err := s.AgentRepo.Prepare(c, s.st.Branch, head); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return stop(state.ContainerError, "nie udało się przygotować repozytorium agenta: %v", err)
	}
	return s.update(func(st *state.State) { st.ImportedCommit = head })
}

// agentWork prowadzi krok, w którym agent zmienia kod: implement albo fix.
// Commity trafiają na hosta także wtedy, gdy krok został przerwany.
func (s *session) agentWork(ctx context.Context, name string, limit config.Duration, fn func(context.Context, Call) error) error {
	if err := s.prepareAgentRepo(ctx); err != nil {
		return err
	}
	if err := s.update(func(st *state.State) { st.ImportPending = true }); err != nil {
		return err
	}
	if err := s.claude(ctx, limit, fn); err != nil {
		if !s.orphan {
			// Po niepowodzeniu ImportPending zostaje i przeniesienie
			// powtórzy następna komenda. Ważniejszy jest pierwszy powód.
			_ = s.importCommits(context.WithoutCancel(ctx))
		}
		return err
	}
	c, cancel := context.WithTimeout(ctx, shortTimeout)
	defer cancel()
	if err := s.AgentRepo.CommitLeftovers(c, "flow: pozostałe zmiany po "+name); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return stop(state.ContainerError, "nie udało się zacommitować zmian agenta: %v", err)
	}
	return s.importCommits(ctx)
}

// tee dopisuje do logu i pokazuje to samo człowiekowi.
func (e *Engine) tee(log io.Writer) io.Writer {
	if e.Output == nil {
		return log
	}
	return io.MultiWriter(log, e.Output)
}

// claude uruchamia jedną fazę Claude'a z logami zadania.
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
	fmt.Fprintf(log, "\n=== %s, runda %d, %s ===\n", s.st.Label(), s.st.Round, time.Now().Format(time.RFC3339))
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
