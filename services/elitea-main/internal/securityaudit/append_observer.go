package securityaudit

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

// An append observer derives further records from an event in the
// transaction that appended it: the security signals of ADR-0058 that
// ADR-0059 R1.6 derives from admin.access.changed are the first
// (securitysignal.InstallAdminAccessSignals). It runs inside
// PostgresAppender.AppendRecord, after the event is chained, so every writer
// of an event type is covered with no change of its own, including a writer
// added later.
//
// The observer is best-effort by contract. It runs under a savepoint of the
// caller's transaction; an error or a panic rolls back to that savepoint and
// is dropped, so the append, and the change the event records, never fail
// because of it. The observer counts and logs its own failures.
//
// There is one observer per process, installed once at start-up through
// InstallAppendObserver (the server and every operator command of
// cmd/elitea-main). With none installed an append behaves as it always did.

// AppendObserver sees one chained event, in a savepoint of the append's
// transaction. Its error is dropped (after the savepoint is rolled back).
type AppendObserver func(ctx context.Context, tx pgx.Tx, e SecurityEvent) error

var appendObserver atomic.Pointer[AppendObserver]

// InstallAppendObserver makes observer the process's append observer and
// returns the function that puts the previous one back. A nil observer
// removes it. Tests install one with t.Cleanup(uninstall) and do not run in
// parallel with another test that installs one.
func InstallAppendObserver(observer AppendObserver) (uninstall func()) {
	var next *AppendObserver
	if observer != nil {
		next = &observer
	}
	previous := appendObserver.Swap(next)
	return func() { appendObserver.Store(previous) }
}

// observeAppend runs the installed observer on e under a savepoint of tx.
// It never fails: the observer's error, a panic, or a failure of the
// savepoint itself leaves tx as it was before the call.
func observeAppend(ctx context.Context, tx pgx.Tx, e SecurityEvent) {
	observer := appendObserver.Load()
	if observer == nil || *observer == nil {
		return
	}
	_ = runObserver(ctx, tx, e, *observer)
}

func runObserver(ctx context.Context, tx pgx.Tx, e SecurityEvent, observer AppendObserver) (err error) {
	defer func() {
		if r := recover(); r != nil {
			// pgx.BeginFunc rolled the savepoint back before the panic
			// reached here.
			err = fmt.Errorf("security audit append observer panicked: %v", r)
		}
	}()
	return pgx.BeginFunc(ctx, tx, func(savepoint pgx.Tx) error {
		return observer(ctx, savepoint, e)
	})
}
