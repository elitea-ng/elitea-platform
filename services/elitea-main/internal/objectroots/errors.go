package objectroots

import (
	"errors"
	"fmt"
	"regexp"
	"time"
)

// The two kinds of failure of a root. Compare with errors.Is.
var (
	// ErrUnreachable: the root did not answer or is busy. Repeating later can work.
	ErrUnreachable = errors.New("object key root: not reachable")
	// ErrRefused: the root answered and refused. Repeating does not help.
	ErrRefused = errors.New("object key root: refused")
	// ErrMisconfigured is a refusal that our own configuration causes.
	ErrMisconfigured = fmt.Errorf("%w: the configuration cannot work", ErrRefused)
	// ErrRowRefused is a refusal that is about ONE wrapped key: the root works
	// and the identity is accepted, but this ciphertext does not open for this
	// project or version (AWS InvalidCiphertextException, IncorrectKeyException,
	// Google INVALID_ARGUMENT on decrypt, Transit 400 on decrypt, an Azure
	// binding mismatch). A move between roots counts the row and goes on; every
	// other refusal ends the pass, because it is the same for every row.
	ErrRowRefused = fmt.Errorf("%w: this wrapped key does not open", ErrRefused)
	// ErrNotUnderstood: the answer was a success status and not an answer of
	// the root (an HTML page of a proxy or a captive portal). It is tried once
	// more and then reported; it counts as the root being not reachable.
	ErrNotUnderstood = fmt.Errorf("%w: the answer is not understood", ErrUnreachable)
)

// Error is a failure of one call to a root. It carries no text of the root's
// answer and no key material.
type Error struct {
	Provider string
	Op       string
	// Reason is one of our fixed phrases.
	Reason string
	// Status is the HTTP status of the answer, 0 when there was none.
	Status int
	// Code is the name of the error that the vendor documents (for example
	// "KMSInternalException"), kept only when it looks like such a name.
	Code string
	// RetryAfter is the pause that the root asked for (Retry-After), 0 if none.
	RetryAfter time.Duration
	kind       error
}

var codePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// NewError builds the failure of op of provider. kind is ErrUnreachable,
// ErrRefused or ErrMisconfigured.
func NewError(kind error, provider, op, reason string, status int, code string) *Error {
	if !codePattern.MatchString(code) {
		code = ""
	}
	return &Error{Provider: provider, Op: op, Reason: reason, Status: status, Code: code, kind: kind}
}

// WithRetryAfter records the pause that the root asked for.
func (e *Error) WithRetryAfter(d time.Duration) *Error {
	if d > 0 {
		e.RetryAfter = d
	}
	return e
}

// Error implements error.
func (e *Error) Error() string {
	text := fmt.Sprintf("%v: %s %s: %s", e.kind, e.Provider, e.Op, e.Reason)
	if e.Status != 0 {
		text += fmt.Sprintf(" (status %d)", e.Status)
	}
	if e.Code != "" {
		text += " (" + e.Code + ")"
	}
	return text
}

// Unwrap gives the kind.
func (e *Error) Unwrap() error { return e.kind }

// Outcome names an error for the metric: ok, unreachable, refused or error.
func Outcome(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, ErrUnreachable):
		return "unreachable"
	case errors.Is(err, ErrRefused):
		return "refused"
	}
	return "error"
}

// StatusKind classifies an HTTP status the same way for every provider: 408,
// 425, 429 and every 5xx are a root that is busy or down, everything else that
// is not a success is a refusal.
func StatusKind(status int) error {
	switch {
	case status == 408 || status == 425 || status == 429 || status >= 500:
		return ErrUnreachable
	}
	return ErrRefused
}
