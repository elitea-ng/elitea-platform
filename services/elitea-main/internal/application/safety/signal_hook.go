package safety

// The safety-control signal hook (ADR-0058 section 3, stories E3.7a #2377
// and E3.7c #2379). A run stopped at a cap and a suspension that starts or
// ends are facts Main decides itself; each also becomes a security signal
// (resource.cap_reached, resource.suspended) in the transaction that records
// the fact. The code that records them (internal/infra/db/repos) is reachable
// from the internal listeners and must not import the signal package, so the
// composition root installs the signal producer here and the repositories
// run it.
//
// The hook is best-effort by contract: it runs under a savepoint of the
// fact's transaction, and an error or a panic rolls back to that savepoint
// and is dropped (the producer counts its own failures), so the cap stop or
// the suspension commits whatever the hook does. With no hook installed
// nothing runs.
//
// A CapStop and a SuspensionChange hold identifiers and enumerations only:
// never the suspension's free-text reason or detail, never run content.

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

// CapStopSource is where a run was stopped at a cap.
type CapStopSource string

const (
	// CapStopWorker: the worker ended the run at a cap and Main settled it.
	CapStopWorker CapStopSource = "worker"
	// CapStopWallCap: Main cancelled the run at the whole-run wall cap.
	CapStopWallCap CapStopSource = "wall_cap"
	// CapStopSpendCap: Main cancelled the run at its spend cap.
	CapStopSpendCap CapStopSource = "spend_cap"
)

// CapStop is one run stopped at a cap, as the transaction that records the
// stop knows it.
type CapStop struct {
	Source      CapStopSource
	ProjectID   objectids.ProjectID
	ExecutionID string
	Generation  uint64
	// Cap is one of runcaps.All.
	Cap string
	// At is when Main recorded the stop.
	At time.Time
}

// SuspensionPhase is a suspension's start or end.
type SuspensionPhase string

const (
	SuspensionStart SuspensionPhase = "start"
	SuspensionEnd   SuspensionPhase = "end"
)

// SuspensionChange is one suspension that started or ended, as the row
// holds it after the write.
type SuspensionChange struct {
	Phase      SuspensionPhase
	Suspension Suspension
	// ActorID is the person who started (start) or resumed (end) it; 0 for
	// the system (the breaker, the recertification pass, the self-test).
	ActorID objectids.UserID
	At      time.Time
}

// SignalHook sees one fact in a savepoint of the fact's transaction. Its
// error is dropped (after the savepoint is rolled back).
type SignalHook interface {
	CapStopped(ctx context.Context, tx pgx.Tx, stop CapStop) error
	SuspensionChanged(ctx context.Context, tx pgx.Tx, change SuspensionChange) error
}

type installedSignalHook struct{ hook SignalHook }

var signalHook atomic.Pointer[installedSignalHook]

// InstallSignalHook makes hook the process's safety-control signal hook and
// returns the function that puts the previous one back. nil removes it.
// cmd/elitea-main installs it once at start-up; tests use t.Cleanup and do
// not run in parallel with another test that installs one.
func InstallSignalHook(hook SignalHook) (uninstall func()) {
	var next *installedSignalHook
	if hook != nil {
		next = &installedSignalHook{hook: hook}
	}
	previous := signalHook.Swap(next)
	return func() { signalHook.Store(previous) }
}

// SignalHookInstalled reports whether a hook is installed, so a writer can
// skip a read it makes only for the hook.
func SignalHookInstalled() bool { return signalHook.Load() != nil }

// errSignalHookPanicked marks a panic of the hook.
var errSignalHookPanicked = errors.New("safety signal hook panicked")

// RunCapStopHook runs the installed hook on stop under a savepoint of tx.
// It never fails: an error, a panic or a failure of the savepoint leaves tx
// as it was before the call.
func RunCapStopHook(ctx context.Context, tx pgx.Tx, stop CapStop) {
	installed := signalHook.Load()
	if installed == nil || tx == nil {
		return
	}
	if stop.At.IsZero() {
		stop.At = time.Now()
	}
	if err := runSignalHook(ctx, tx, func(savepoint pgx.Tx) error {
		return installed.hook.CapStopped(ctx, savepoint, stop)
	}); err != nil {
		slog.ErrorContext(ctx, "safety signal hook failed; the cap stop is unaffected",
			"execution_id", stop.ExecutionID, "cap", stop.Cap, "error", err)
	}
}

// RunSuspensionHook runs the installed hook on change under a savepoint of
// tx. It never fails, as RunCapStopHook.
func RunSuspensionHook(ctx context.Context, tx pgx.Tx, change SuspensionChange) {
	installed := signalHook.Load()
	if installed == nil || tx == nil {
		return
	}
	if change.At.IsZero() {
		change.At = time.Now()
	}
	if err := runSignalHook(ctx, tx, func(savepoint pgx.Tx) error {
		return installed.hook.SuspensionChanged(ctx, savepoint, change)
	}); err != nil {
		slog.ErrorContext(ctx, "safety signal hook failed; the suspension is unaffected",
			"suspension_id", change.Suspension.ID, "phase", string(change.Phase), "error", err)
	}
}

func runSignalHook(ctx context.Context, tx pgx.Tx, hook func(pgx.Tx) error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			// pgx.BeginFunc rolled the savepoint back before the panic
			// reached here.
			err = fmt.Errorf("%w: %v", errSignalHookPanicked, p)
		}
	}()
	var hooked error
	err = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
		hooked = hook(savepoint)
		return hooked
	})
	if err != nil && hooked != nil && errors.Is(err, hooked) {
		// The hook counted and logged its own error.
		return nil
	}
	return err
}
