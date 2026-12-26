package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/state"
)

type UsageError struct {
	Message string
	Verify  bool
}

func (e *UsageError) Error() string { return e.Message }

func usage(format string, args ...any) error {
	return &UsageError{Message: fmt.Sprintf(format, args...)}
}

func needsVerify(format string, args ...any) error {
	return &UsageError{Message: fmt.Sprintf(format, args...), Verify: true}
}

func notAllowed(st state.State, a state.Action) error {
	if st.Legacy() {
		return usage("task %s was made by an older flow, which kept plans in another format; you can only look at it with flow show-plan and flow review, and close it with flow reset and flow clean", st.Slug)
	}
	var names []string
	for _, x := range st.Allowed() {
		names = append(names, "flow "+string(x))
	}
	return usage("flow %s does not work in state %s; allowed: %s", a, st.Label(), strings.Join(names, ", "))
}

type BlockedError struct{ state.Block }

func (e *BlockedError) Error() string {
	return fmt.Sprintf("work stopped (%s): %s", e.Reason, e.Message)
}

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

type halt struct {
	reason     state.Reason
	message    string
	retryAfter time.Time
}

func (h *halt) Error() string { return h.message }

func stop(reason state.Reason, format string, args ...any) error {
	return &halt{reason: reason, message: fmt.Sprintf(format, args...)}
}

func asHalt(err error) *halt {
	var (
		h *halt
		c *ClaudeFailure
	)
	switch {
	case errors.As(err, &h):
		return &halt{reason: h.reason, message: err.Error(), retryAfter: h.retryAfter}
	case errors.As(err, &c):
		return &halt{reason: c.Reason, message: c.Message, retryAfter: c.RetryAfter}
	case errors.Is(err, ErrSandbox):
		return &halt{reason: state.EnvError, message: err.Error()}
	case errors.Is(err, context.Canceled):
		return &halt{reason: state.Interrupted, message: "interrupted by the user"}
	}
	return &halt{reason: state.InternalError, message: err.Error()}
}
