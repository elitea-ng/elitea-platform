package delegationnotice

// The refused-delegation hook (ADR-0058 E2.7, issue #2366). A refused notice
// that Main accepts from the worker is also a security signal
// (access.delegation_refused). The projection lives in a package the
// internal listener reaches, which must not import the signal package, so
// the composition root installs the signal producer here and the projection
// runs it in the transaction that accepts the frame.
//
// The hook is best-effort by contract: it runs under a savepoint of the
// projection's transaction, and an error or a panic rolls back to that
// savepoint and is dropped (the producer counts its own failures), so the
// frame is accepted and the notice stored whatever the hook does.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

// Refusal is one refused notice as the projection accepted it.
type Refusal struct {
	Notice      Notice
	ProjectID   objectids.ProjectID
	ExecutionID string
	// At is when Main accepted the frame, never the worker's own timestamp:
	// a skewed or replayed frame does not move the signal in time.
	At time.Time
}

// RefusalHook sees one refused notice in a savepoint of the projection's
// transaction. Its error is dropped (after the savepoint is rolled back).
type RefusalHook func(ctx context.Context, tx pgx.Tx, r Refusal) error

var refusalHook atomic.Pointer[RefusalHook]

// InstallRefusalHook makes hook the process's refused-delegation hook and
// returns the function that puts the previous one back. nil removes it.
// cmd/elitea-main installs it once at start-up; tests use t.Cleanup.
func InstallRefusalHook(hook RefusalHook) (uninstall func()) {
	var next *RefusalHook
	if hook != nil {
		next = &hook
	}
	previous := refusalHook.Swap(next)
	return func() { refusalHook.Store(previous) }
}

// errRefusalHookPanicked marks a panic of the hook.
var errRefusalHookPanicked = errors.New("delegation refusal hook panicked")

// RunRefusalHook runs the installed hook on r under a savepoint of tx, for a
// refused notice only. It never fails: an error, a panic or a failure of the
// savepoint leaves tx as it was before the call.
func RunRefusalHook(ctx context.Context, tx pgx.Tx, r Refusal) {
	hook := refusalHook.Load()
	if hook == nil || tx == nil || r.Notice.Kind != "refused" {
		return
	}
	if err := runRefusalHook(ctx, tx, r, *hook); err != nil {
		slog.ErrorContext(ctx, "delegation refusal hook failed; the notice is unaffected",
			"execution_id", r.ExecutionID, "error", err)
	}
}

func runRefusalHook(ctx context.Context, tx pgx.Tx, r Refusal, hook RefusalHook) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%w: %v", errRefusalHookPanicked, p)
		}
	}()
	var hooked error
	err = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
		hooked = hook(ctx, savepoint, r)
		return hooked
	})
	if err != nil && hooked != nil && errors.Is(err, hooked) {
		// The hook counted and logged its own error.
		return nil
	}
	return err
}
