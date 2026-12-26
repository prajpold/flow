package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/prajpold/flow/internal/api"
	"github.com/prajpold/flow/internal/plan"
	"github.com/prajpold/flow/internal/state"
)

type UsageError struct {
	Message string
	Code    api.Code
}

func (e *UsageError) Error() string { return e.Message }

func usage(format string, args ...any) error {
	return coded(api.CodeUsage, format, args...)
}

func needsVerify(format string, args ...any) error {
	return coded(api.CodeNeedsVerify, format, args...)
}

func coded(code api.Code, format string, args ...any) error {
	return &UsageError{Message: fmt.Sprintf(format, args...), Code: code}
}

func notAllowed(st state.State, a state.Action) error {
	if st.Removing {
		return usage("task %s is being deleted", st.Slug)
	}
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

func Wire(err error) *api.Error {
	var (
		w *api.Error
		u *UsageError
		c *plan.Conflict
		l *state.LockedError
		b *BlockedError
	)
	switch {
	case err == nil:
		return nil
	case errors.As(err, &w):
		return w
	case errors.As(err, &u):
		code := u.Code
		if code == "" {
			code = api.CodeUsage
		}
		return &api.Error{Code: code, Message: err.Error()}
	case errors.As(err, &c):
		return &api.Error{Code: api.CodeNoteConflict, Message: err.Error(), Current: &api.Current{Text: c.Text, Version: c.Version, Gone: c.Gone}}
	case errors.As(err, &l):
		return &api.Error{Code: api.CodeLocked, Message: err.Error()}
	case errors.As(err, &b):
		return &api.Error{Code: api.CodeBlocked, Message: b.Error(), Block: &b.Block}
	case errors.Is(err, context.Canceled):
		return &api.Error{Code: api.CodeCanceled, Message: "interrupted"}
	}
	code := api.CodeInternal
	switch {
	case errors.Is(err, ErrMergeConflict):
		code = api.CodeMergeConflict
	case errors.Is(err, ErrProtected):
		code = api.CodeProtected
	case errors.Is(err, ErrSandbox):
		code = api.CodeSandbox
	}
	return &api.Error{Code: code, Message: err.Error()}
}

func WireError(err error) error {
	if err == nil {
		return nil
	}
	return Wire(err)
}

func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	return Wire(err).Exit()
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
		return &halt{reason: state.Interrupted, message: "flow was stopped during the work"}
	}
	return &halt{reason: state.InternalError, message: err.Error()}
}
