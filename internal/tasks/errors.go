// Package tasks defines the task document model, its strict JSON codec,
// validation rules and the state machine shared by every command.
package tasks

import (
	"errors"
	"fmt"
)

// Code is a stable machine-readable error code reported to callers.
type Code string

// Error codes returned by domain refusals. Usage errors exit with status 2;
// every other code exits with status 1.
const (
	CodeUsage          Code = "usage"
	CodeNotFound       Code = "not_found"
	CodeInvalidTask    Code = "invalid_task"
	CodeWrongState     Code = "wrong_state"
	CodeLeaseHeld      Code = "lease_held"
	CodeLeaseActive    Code = "lease_active"
	CodeNotOwner       Code = "not_owner"
	CodeStoreLocked    Code = "store_locked"
	CodeStoreDirty     Code = "store_dirty"
	CodeDependsUnmet   Code = "depends_unmet"
	CodeSyncConflict   Code = "sync_conflict"
	CodeGitFailed      Code = "git_failed"
	CodeInvalidStore   Code = "invalid_store"
	CodeInvalidRouting Code = "invalid_routing"
	CodeInternal       Code = "internal"
)

// Error is a domain error carrying a stable code and an optional cause.
type Error struct {
	Code Code
	Msg  string
	Err  error
}

// Error implements the error interface.
func (e *Error) Error() string {
	if e.Err != nil {
		return e.Msg + ": " + e.Err.Error()
	}
	return e.Msg
}

// Unwrap returns the wrapped cause, if any.
func (e *Error) Unwrap() error { return e.Err }

// Errorf builds a coded error from a format string.
func Errorf(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// Wrap attaches a coded context message to a cause.
func Wrap(code Code, err error, format string, args ...any) *Error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, args...), Err: err}
}

// CodeOf extracts the code of err, or CodeInternal when it carries none.
func CodeOf(err error) Code {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return CodeInternal
}
