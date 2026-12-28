package adminaccess

// The daily raise of an overdue review (R2.9b, review_deadline.go) has no
// security audit event, so the append observer that derives the break-glass
// signals of ADR-0059 R2.4 (issue #2518) cannot see it. The reconciler runs
// the review-overdue hook instead, in the transaction of the raise, under a
// savepoint: the signal commits with the raise, and a failure or panic of
// the hook is rolled back to the savepoint, logged and dropped, so it never
// fails the pass or the raise. The move to unreviewed_no_reviewer has its
// own audit event and derives its signal from it, not from this hook.
//
// There is one hook per process, installed once at start-up
// (cmd/elitea-main, with the signal ingester). With none installed the raise
// behaves as it always did.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ReviewOverdueRaise is one daily raise of an overdue review.
type ReviewOverdueRaise struct {
	ElevationID uuid.UUID
	// UserID is the person elevated.
	UserID objectids.UserID
	Level  string
	Path   string
	// At is the reconciler's time of the raise.
	At time.Time
}

// ReviewOverdueHook sees one raise on a savepoint of the raise's
// transaction. Its error is dropped (after the savepoint is rolled back).
type ReviewOverdueHook func(ctx context.Context, tx pgx.Tx, raise ReviewOverdueRaise) error

var reviewOverdueHook atomic.Pointer[ReviewOverdueHook]

// InstallReviewOverdueHook makes hook the process's review-overdue hook and
// returns the function that puts the previous one back. A nil hook removes
// it. Tests install one with t.Cleanup(uninstall) and do not run in parallel
// with another test that installs one.
func InstallReviewOverdueHook(hook ReviewOverdueHook) (uninstall func()) {
	var next *ReviewOverdueHook
	if hook != nil {
		next = &hook
	}
	previous := reviewOverdueHook.Swap(next)
	return func() { reviewOverdueHook.Store(previous) }
}

// errReviewOverdueHookPanicked marks a panic of the hook.
var errReviewOverdueHookPanicked = errors.New("review-overdue hook panicked")

// runReviewOverdueHook runs the installed hook on tx under a savepoint. It
// never fails: an error, a panic or a savepoint failure leaves tx as it was
// before the call, and is logged: the hook's own error at Debug (the signal
// ingester has counted and logged it already, but another hook may not
// have), anything else at Error.
func runReviewOverdueHook(ctx context.Context, tx pgx.Tx, raise ReviewOverdueRaise) {
	hook := reviewOverdueHook.Load()
	if hook == nil {
		return
	}
	hooked, err := callReviewOverdueHook(ctx, tx, raise, *hook)
	switch {
	case err != nil:
		slog.ErrorContext(ctx, "review-overdue hook failed; the raise is unaffected",
			"elevation_id", raise.ElevationID.String(), "error", err)
	case hooked != nil:
		slog.DebugContext(ctx, "review-overdue hook refused the raise; the raise is unaffected",
			"elevation_id", raise.ElevationID.String(), "error", hooked)
	}
}

// callReviewOverdueHook answers the hook's own error (hooked) apart from a
// failure it could not report itself (err): a panic, or a failure to open
// or close the savepoint.
func callReviewOverdueHook(ctx context.Context, tx pgx.Tx, raise ReviewOverdueRaise, hook ReviewOverdueHook) (hooked, err error) {
	defer func() {
		if r := recover(); r != nil {
			// pgx.BeginFunc rolled the savepoint back before the panic
			// reached here.
			err = fmt.Errorf("%w: %v", errReviewOverdueHookPanicked, r)
		}
	}()
	err = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
		hooked = hook(ctx, savepoint, raise)
		return hooked
	})
	if err != nil && hooked != nil && errors.Is(err, hooked) {
		return hooked, nil
	}
	return hooked, err
}
