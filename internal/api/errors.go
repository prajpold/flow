package api

import (
	"context"
	"errors"
)

const Protocol = 1

type Code string

const (
	CodeUsage          Code = "usage"
	CodeNeedsVerify    Code = "needs_verify"
	CodeStale          Code = "stale"
	CodeNoteConflict   Code = "note_conflict"
	CodeNotesChanged   Code = "notes_changed"
	CodeLocked         Code = "locked"
	CodeBlocked        Code = "blocked"
	CodeCanceled       Code = "canceled"
	CodeMergeConflict  Code = "merge_conflict"
	CodeProtected      Code = "protected"
	CodeSandbox        Code = "sandbox"
	CodeInternal       Code = "internal"
	CodeProtocol       Code = "protocol"
	CodeBusy           Code = "busy"
	CodeClosing        Code = "closing"
	CodeLost           Code = "lost"
	CodeNoSuchWork     Code = "no_such_work"
	CodeUnknownRequest Code = "unknown_request"
)

type Error struct {
	Code    Code     `json:"code"`
	Message string   `json:"message"`
	Block   *Block   `json:"block,omitempty"`
	Current *Current `json:"current,omitempty"`
	Items   []string `json:"items,omitempty"`
}

type Current struct {
	Text    string `json:"text"`
	Version string `json:"version"`
	Gone    bool   `json:"gone"`
}

func (e *Error) Error() string { return e.Message }

func (e *Error) Is(target error) bool {
	return target == context.Canceled && e.Code == CodeCanceled
}

func (e *Error) Exit() int {
	switch e.Code {
	case CodeUsage, CodeNeedsVerify, CodeStale, CodeNoteConflict, CodeNotesChanged:
		return 2
	case CodeLocked:
		return 3
	case CodeCanceled:
		return 130
	case CodeBlocked:
		if e.Block != nil && (e.Block.Reason == Interrupted || e.Block.Reason == Stopped) {
			return 130
		}
	}
	return 1
}

func CodeOf(err error) Code {
	var e *Error
	switch {
	case err == nil:
		return ""
	case errors.As(err, &e):
		return e.Code
	case errors.Is(err, context.Canceled):
		return CodeCanceled
	}
	return CodeInternal
}

func ExitCode(err error) int {
	var e *Error
	switch {
	case err == nil:
		return 0
	case errors.As(err, &e):
		return e.Exit()
	case errors.Is(err, context.Canceled):
		return 130
	}
	return 1
}

func Usage(message string) error { return &Error{Code: CodeUsage, Message: message} }
