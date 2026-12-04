package securityaudit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

// An append observer derives further records from an event in the
// transaction that appended it: the security signals of ADR-0058 that
// ADR-0059 R1.6 derives from admin.access.changed are the first
// (securitysignal.InstallAuditSignals). It runs inside
// PostgresAppender.AppendRecord, after the event is chained, so every writer
// of an event type is covered with no change of its own, including a writer
// added later.
//
// An observer names the event types it wants; an append of any other type
// pays nothing (no savepoint, no call).
//
// The observer is best-effort by contract. It runs under a savepoint of the
// caller's transaction; an error or a panic rolls back to that savepoint and
// is dropped, so the append, and the change the event records, never fail
// because of it. The observer counts and logs its own errors; a panic or a
// failure of the savepoint itself, which it cannot see, is logged here.
//
// There is one observer per process, installed once at start-up through
// InstallAppendObserver (the server and every operator command of
// cmd/elitea-main). With none installed an append behaves as it always did.

// AppendObserver sees one chained event, in a savepoint of the append's
// transaction. Its error is dropped (after the savepoint is rolled back).
type AppendObserver func(ctx context.Context, tx pgx.Tx, e SecurityEvent) error

type installedObserver struct {
	observe AppendObserver
	types   []EventType
	// wants, when set, narrows the types to the events it accepts, before
	// any savepoint is opened (a decision event of another action pays
	// nothing).
	wants func(SecurityEvent) bool
}

var appendObserver atomic.Pointer[installedObserver]

// InstallAppendObserver makes observer the process's append observer for
// the event types named, and returns the function that puts the previous
// one back. A nil observer, or no type, removes it. Tests install one with
// t.Cleanup(uninstall) and do not run in parallel with another test that
// installs one.
func InstallAppendObserver(observer AppendObserver, types ...EventType) (uninstall func()) {
	return InstallFilteredAppendObserver(observer, nil, types...)
}

// InstallFilteredAppendObserver is InstallAppendObserver with a predicate:
// an event of one of the types is observed only when wants accepts it (nil
// accepts every one). wants runs outside the savepoint and must not touch
// the database.
func InstallFilteredAppendObserver(observer AppendObserver, wants func(SecurityEvent) bool, types ...EventType) (uninstall func()) {
	var next *installedObserver
	if observer != nil && len(types) > 0 {
		next = &installedObserver{observe: observer, types: slices.Clone(types), wants: wants}
	}
	previous := appendObserver.Swap(next)
	return func() { appendObserver.Store(previous) }
}

// observeAppend runs the installed observer on e under a savepoint of tx,
// when e is of a type it wants. It never fails: the observer's error, a
// panic, or a failure of the savepoint itself leaves tx as it was before the
// call.
func observeAppend(ctx context.Context, tx pgx.Tx, e SecurityEvent) {
	installed := appendObserver.Load()
	if installed == nil || !slices.Contains(installed.types, e.Type) {
		return
	}
	if installed.wants != nil && !installed.wants(e) {
		return
	}
	if err := runObserver(ctx, tx, e, installed.observe); err != nil {
		slog.ErrorContext(ctx, "security audit append observer failed; the append is unaffected",
			"event_type", string(e.Type), "event_id", e.ID, "error", err)
	}
}

// errObserverPanicked marks a panic of the observer.
var errObserverPanicked = errors.New("security audit append observer panicked")

// runObserver answers a failure the observer could not report itself: a
// panic, or a failure to open or close the savepoint. The observer's own
// error is dropped here (it has counted and logged it).
func runObserver(ctx context.Context, tx pgx.Tx, e SecurityEvent, observer AppendObserver) (err error) {
	defer func() {
		if r := recover(); r != nil {
			// pgx.BeginFunc rolled the savepoint back before the panic
			// reached here.
			err = fmt.Errorf("%w: %v", errObserverPanicked, r)
		}
	}()
	var observed error
	err = pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
		observed = observer(ctx, savepoint, e)
		return observed
	})
	if err != nil && observed != nil && errors.Is(err, observed) {
		return nil
	}
	return err
}
