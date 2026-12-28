package upgrade

import (
	"errors"
	"fmt"
)

// Exit codes of "elitea-migrate upgrade". The codes 4 and 5 of
// "elitea-migrate switch" stay with that command.
const (
	// ExitOK: finished, fresh install, or already converted.
	ExitOK = 0
	// ExitFailed: failed before the window, nothing was fenced. A retry is fine.
	ExitFailed = 1
	// ExitUsage: the command line or the environment is wrong.
	ExitUsage = 2
	// ExitRefused: a check found something that no rule can settle. No retry.
	ExitRefused = 3
	// ExitReturned: the window failed and the platform is back in the old state.
	// No retry by itself.
	ExitReturned = 6
	// ExitHeld: the names were swapped and the last step failed. The platform
	// stays in maintenance and goes forward only.
	ExitHeld = 7
)

var (
	// ErrRefused marks a stop that needs a person: a stored secret that does not
	// open, two objects that share a GUID, a required reference to nothing, an
	// audit export that stays behind. Wrap it with Refuse.
	ErrRefused = errors.New("upgrade: refused")
	// ErrUsage marks a wrong command line or environment.
	ErrUsage = errors.New("upgrade: usage")
	// ErrNotWired marks a part that this binary does not carry. It is found
	// before anything is changed.
	ErrNotWired = errors.New("upgrade: a part of the upgrade is not built into this binary")
	// ErrLockLost is the cause when this instance no longer holds the run lock.
	// The instance stops and does not return: another one may be at work.
	ErrLockLost = errors.New("upgrade: the run lock was lost")
	// ErrStaleEpoch is the error of a write by an instance that a newer one
	// replaced.
	ErrStaleEpoch = errors.New("upgrade: a newer instance took over this run")
	// ErrBusy is the error when the run lock stays held by another instance.
	ErrBusy = errors.New("upgrade: another instance holds the run lock")
	// ErrWindowExceeded is the cause when the rest of the window cannot fit the
	// work that is left.
	ErrWindowExceeded = errors.New("upgrade: the window ran out")
	// ErrFenceBroken is the cause when the watcher or a proof finds a writer.
	ErrFenceBroken = errors.New("upgrade: a writer is running inside the window")
	// ErrInterrupted is the cause when the process was told to stop (SIGTERM,
	// SIGINT). The record stays and the next instance resumes. Nothing returns.
	ErrInterrupted = errors.New("upgrade: stopped by a signal; the next instance resumes")
)

// Refuse marks err as a stop that needs a person.
func Refuse(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrRefused, err)
}

// Refusef is Refuse with a message.
func Refusef(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrRefused, fmt.Sprintf(format, args...))
}

// ExitError carries the exit code of the command.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("exit %d", e.Code)
	}
	return e.Err.Error()
}

func (e *ExitError) Unwrap() error { return e.Err }

func exit(code int, err error) error {
	if code == ExitOK && err == nil {
		return nil
	}
	return &ExitError{Code: code, Err: err}
}

// ExitCode is the exit code for err: 0 for nil, the code of an ExitError, 3 for
// a refusal, 2 for a usage error, else 1.
func ExitCode(err error) int {
	if err == nil {
		return ExitOK
	}
	var coded *ExitError
	switch {
	case errors.As(err, &coded):
		return coded.Code
	case errors.Is(err, ErrRefused):
		return ExitRefused
	case errors.Is(err, ErrUsage):
		return ExitUsage
	default:
		return ExitFailed
	}
}
