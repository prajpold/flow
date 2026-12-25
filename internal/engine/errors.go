package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/state"
)

// UsageError to odmowa: złe użycie albo niedozwolone przejście. Stan się nie
// zmienił.
type UsageError struct{ Message string }

func (e *UsageError) Error() string { return e.Message }

func usage(format string, args ...any) error {
	return &UsageError{Message: fmt.Sprintf(format, args...)}
}

func notAllowed(st state.State, a state.Action) error {
	var names []string
	for _, x := range st.Allowed() {
		names = append(names, "flow "+string(x))
	}
	return usage("flow %s nie działa w stanie %s; dozwolone: %s", a, st.Label(), strings.Join(names, ", "))
}

// BlockedError oznacza, że zadanie przeszło w BLOCKED.
type BlockedError struct{ state.Block }

func (e *BlockedError) Error() string {
	return fmt.Sprintf("praca zatrzymana (%s): %s", e.Reason, e.Message)
}

// ExitCode zamienia błąd silnika na kod wyjścia z §7.
func ExitCode(err error) int {
	var (
		u *UsageError
		l *state.LockedError
		b *BlockedError
	)
	switch {
	case err == nil:
		return 0
	case errors.As(err, &u):
		return 2
	case errors.As(err, &l):
		return 3
	case errors.As(err, &b):
		if b.Reason == state.Interrupted {
			return 130
		}
		return 1
	case errors.Is(err, context.Canceled):
		return 130
	}
	return 1
}

// halt to wewnętrzny sygnał kroku: zatrzymaj pracę z tym powodem.
type halt struct {
	reason     state.Reason
	message    string
	retryAfter time.Time
}

func (h *halt) Error() string { return h.message }

func stop(reason state.Reason, format string, args ...any) error {
	return &halt{reason: reason, message: fmt.Sprintf(format, args...)}
}

// asHalt nadaje powód każdemu błędowi, który przerwał krok.
func asHalt(err error) *halt {
	var (
		h *halt
		c *ClaudeFailure
	)
	switch {
	case errors.As(err, &h):
		// err może mieć na początku nazwę repozytorium.
		return &halt{reason: h.reason, message: err.Error(), retryAfter: h.retryAfter}
	case errors.As(err, &c):
		return &halt{reason: c.Reason, message: c.Message, retryAfter: c.RetryAfter}
	case errors.Is(err, ErrUntrusted):
		return &halt{reason: state.TrustChanged, message: err.Error()}
	case errors.Is(err, ErrContainer):
		return &halt{reason: state.ContainerError, message: err.Error()}
	case errors.Is(err, context.Canceled):
		return &halt{reason: state.Interrupted, message: "przerwane przez użytkownika"}
	}
	return &halt{reason: state.InternalError, message: err.Error()}
}
