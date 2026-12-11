package auditretention

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/routines"
)

// TestADatabaseWithTheRetentionFunctionSweepsThroughIt: from shared 0381 the
// app role has no DELETE on the audit tables (issue 3486), so a pass sends
// no statement of its own. Each batch is one call of the owner's function,
// with the cutoff, the batch size and the export hold the old statements
// bound.
func TestADatabaseWithTheRetentionFunctionSweepsThroughIt(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	hold := &ExportHold{TxID: 70, ID: 9, UpdatedAt: now}
	store := &recordingStore{owned: true, ownedRows: []int64{2, 1}, export: hold, losses: true, chained: true}
	sweeper := newTestSweeper(t, store, openGate, Config{RetentionDays: 30, BatchSize: 2, MaxBatchesPerPass: 10}, now)

	stats, err := sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if len(store.calls) != 0 {
		t.Fatalf("the pass sent %d statements of its own; want none", len(store.calls))
	}
	if stats.Deleted != 3 || stats.Batches != 2 || !stats.Drained {
		t.Fatalf("stats = %+v; want 3 deleted in 2 batches, drained", stats)
	}
	cutoff := now.Add(-30 * 24 * time.Hour)
	graceEnd := cutoff.Add(-DefaultExportGrace)
	args := store.ownedCalls[0]
	if got := args[0].(time.Time); !got.Equal(cutoff) {
		t.Errorf("cutoff = %s; want %s", got, cutoff)
	}
	if got := args[1].(int); got != 2 {
		t.Errorf("batch size = %d; want 2", got)
	}
	if txid, id := args[2].(*int64), args[3].(*int64); txid == nil || id == nil || *txid != 70 || *id != 9 {
		t.Errorf("export hold = %v, %v; want 70, 9", txid, id)
	}
	if got := args[4].(*time.Time); got == nil || !got.Equal(graceEnd) {
		t.Errorf("grace end = %v; want %s", got, graceEnd)
	}
}

// TestNoExportHoldPassesNulls: with the export off the function gets no
// hold and no grace end, so it deletes by the cutoff alone.
func TestNoExportHoldPassesNulls(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	store := &recordingStore{owned: true, ownedRows: []int64{0}}
	sweeper := newTestSweeper(t, store, openGate, Config{RetentionDays: 30, BatchSize: 5, MaxBatchesPerPass: 10}, now)
	if _, err := sweeper.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	args := store.ownedCalls[0]
	if args[2].(*int64) != nil || args[3].(*int64) != nil || args[4].(*time.Time) != nil {
		t.Errorf("hold and grace = %v %v %v; want all nil", args[2], args[3], args[4])
	}
}

// TestARefusedPrivilegeIsAWarningNotAnError: a two-role install whose schema
// and scheduler disagree during an upgrade refuses the pass with 42501. That
// is logged once as a warning, with the routine outcome still error, and is
// not retried within the pass.
func TestARefusedPrivilegeIsAWarningNotAnError(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	store := &recordingStore{err: &pgconn.PgError{Code: "42501", Message: "permission denied for table audit_events"}}
	sweeper, err := New(store, openGate, Config{RetentionDays: 30, BatchSize: 5, MaxBatchesPerPass: 10},
		slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	outcome, passErr := sweeper.Pass(context.Background())
	if passErr == nil || outcome != routines.OutcomeError {
		t.Fatalf("outcome %q, err %v; want error with the cause", outcome, passErr)
	}
	if len(store.calls) != 1 {
		t.Fatalf("the pass sent %d statements; want 1, no retry", len(store.calls))
	}
	text := logs.String()
	if !strings.Contains(text, "level=WARN") || strings.Contains(text, "level=ERROR") ||
		!strings.Contains(text, "audit_events_retention_batch") {
		t.Fatalf("log = %q; want one WARN with the upgrade hint, no ERROR", text)
	}
}
