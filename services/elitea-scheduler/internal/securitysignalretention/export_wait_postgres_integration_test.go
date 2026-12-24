package securitysignalretention

// Expiry before export (ADR-0058 E4.9, issue 2396) against a real
// PostgreSQL: the export positions (0196, 0305) and the loss table (0312)
// of elitea-main are applied. An enabled sink behind an expired epoch holds
// it for the export grace only; then the epoch goes and the batch records
// the exact loss per sink. A disabled sink never holds. The same rule holds
// a deleted project's partition from the deletion on. The legal hold and
// keep-forever rules are unchanged (hold_postgres_integration_test.go,
// TestSavedKeepForeverDeletesNothing).

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/retentionpolicy"
)

var expiryLossesDDLRe = regexp.MustCompile(`(?s)CREATE TABLE IF NOT EXISTS elitea_runtime\.audit_export_expiry_losses \(.*?\n\);|CREATE INDEX IF NOT EXISTS audit_export_expiry_losses_unsignalled.*?;`)

// withExportTables applies the export positions and sink records, and the
// loss table of 0312 (only its table and index: the rest of the file names
// tables this database does not have).
func withExportTables(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	applyFile(t, pool, "0196_audit_export.sql")
	applyFile(t, pool, "0305_audit_export_sink_records.sql")
	raw, err := os.ReadFile(filepath.Join(migrationsDir, "0312_signal_export_and_expiry_losses.sql"))
	if err != nil {
		t.Fatal(err)
	}
	stmts := expiryLossesDDLRe.FindAllString(string(raw), -1)
	if len(stmts) != 2 {
		t.Fatalf("found %d loss table statements, want the table and its index", len(stmts))
	}
	for _, stmt := range stmts {
		exec(t, pool, stmt)
	}
}

// signalSink makes an operator sink record with a security_signal position
// (epoch, seq) in partition.
func signalSink(t *testing.T, pool *pgxpool.Pool, name string, enabled bool, partition string, epoch, seq int64) {
	t.Helper()
	exec(t, pool, `
WITH k AS (
    INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, enabled) VALUES ($1, 'webhook', 'operator', $2)
    ON CONFLICT (name) DO UPDATE SET enabled = EXCLUDED.enabled
    RETURNING id
)
INSERT INTO elitea_runtime.audit_export_cursors (stream, sink_id, partition_key, last_txid, last_id)
SELECT 'security_signal', k.id, $3, $4, $5 FROM k`, name, enabled, partition, epoch, seq)
}

type signalLoss struct {
	sink string
	rows int64
}

func signalLosses(t *testing.T, pool *pgxpool.Pool) []signalLoss {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT sink_name, rows FROM elitea_runtime.audit_export_expiry_losses
 WHERE stream = 'security_signal' AND signalled_at IS NULL ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (signalLoss, error) {
		var l signalLoss
		return l, r.Scan(&l.sink, &l.rows)
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sweeperAt(t *testing.T, pool *pgxpool.Pool, at time.Time) *Sweeper {
	t.Helper()
	s := newSweeper(t, pool, nil, Config{BatchSize: 3, ExportGrace: 72 * time.Hour})
	s.now = func() time.Time { return at }
	return s
}

func TestAnEnabledSinkHoldsAnExpiredEpochForTheGraceThenTheLossIsRecorded(t *testing.T) {
	_, pool := newLedgerDB(t)
	withExportTables(t, pool)
	ctx := context.Background()
	now := time.Now().UTC()
	// Epoch 1 of partition 7 expired one day ago (the maximum is 400 days);
	// its first row is an epoch link (never exported, never counted).
	insertEpochKeyed(t, pool, "7", 1, 5, now.Add(-401*24*time.Hour), []holdKey{{seq: 1, column: "signal_type", value: "chain.epoch_link"}})
	setHead(t, pool, "7", 2, 0, nil)
	// A stale enabled sink has received up to seq 2; a healthy one all; a
	// disabled one nothing.
	signalSink(t, pool, "stale", true, "7", 1, 2)
	signalSink(t, pool, "healthy", true, "7", 1, 5)
	signalSink(t, pool, "disabled", false, "7", 0, 0)

	stats, err := sweeperAt(t, pool, now).Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Deleted != 0 || stats.ExportHeld != 1 || stats.Held != 1 || stats.Drained {
		t.Fatalf("inside the grace: %+v", stats)
	}
	if len(signalLosses(t, pool)) != 0 {
		t.Fatal("a held epoch recorded a loss")
	}

	// The clock moves across the grace (expired 1 day ago, grace 3 days).
	stats, err = sweeperAt(t, pool, now.Add(2*24*time.Hour+time.Minute)).Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Deleted != 5 || stats.Epochs != 1 || stats.Lost != 3 || stats.ExportHeld != 0 {
		t.Fatalf("after the grace: %+v", stats)
	}
	if got := signalLosses(t, pool); len(got) != 1 || got[0] != (signalLoss{"stale", 3}) {
		t.Fatalf("losses %+v, want the stale sink's 3 signals (batches of 3 add up per sink)", got)
	}
}

// With only a disabled sink, or with every enabled sink past the epoch,
// nothing holds and nothing is lost.
func TestADisabledOrCaughtUpSinkNeverHolds(t *testing.T) {
	_, pool := newLedgerDB(t)
	withExportTables(t, pool)
	now := time.Now().UTC()
	insertEpoch(t, pool, "7", 1, 4, now.Add(-401*24*time.Hour))
	setHead(t, pool, "7", 2, 0, nil)
	signalSink(t, pool, "paused", false, "7", 0, 0)
	signalSink(t, pool, "healthy", true, "7", 1, 4)
	stats, err := sweeperAt(t, pool, now).Sweep(context.Background())
	if err != nil || stats.Deleted != 4 || stats.Held != 0 || stats.Lost != 0 {
		t.Fatalf("stats %+v err %v", stats, err)
	}
	if len(signalLosses(t, pool)) != 0 {
		t.Fatal("a loss was recorded with no enabled sink behind")
	}
}

// A deleted project's partition: an enabled sink behind it holds it for the
// grace after the deletion, then it goes with its loss recorded.
func TestADeletedProjectsPartitionWaitsForTheGraceAfterTheDeletion(t *testing.T) {
	pool := newProjectDB(t)
	withExportTables(t, pool)
	ctx := context.Background()
	createProject(t, pool, gp(9))
	insertEpoch(t, pool, gp(9), 1, 4, time.Now().Add(-time.Hour))
	setHead(t, pool, gp(9), 1, 4, nil)
	signalSink(t, pool, "stale", true, gp(9), 1, 1)
	recordDeletion(t, pool, gp(9))
	var deletedAt time.Time
	if err := pool.QueryRow(ctx, `SELECT created_at FROM centry.project_deletions WHERE project_id = $1`, gp(9)).Scan(&deletedAt); err != nil {
		t.Fatal(err)
	}

	stats, err := sweeperAt(t, pool, deletedAt.Add(time.Hour)).SweepProjects(ctx)
	if err != nil || stats.Rows != 0 || stats.ExportHeld != 1 || stats.Partitions != 0 {
		t.Fatalf("inside the grace: %+v %v", stats, err)
	}
	stats, err = sweeperAt(t, pool, deletedAt.Add(73*time.Hour)).SweepProjects(ctx)
	if err != nil || stats.Rows != 4 || stats.Lost != 3 || stats.Partitions != 1 {
		t.Fatalf("after the grace: %+v %v", stats, err)
	}
	if got := signalLosses(t, pool); len(got) != 1 || got[0] != (signalLoss{"stale", 3}) {
		t.Fatalf("losses %+v", got)
	}
}

// A grace outside the bounds is refused.
func TestExportGraceBounds(t *testing.T) {
	for _, g := range []time.Duration{time.Minute, 91 * 24 * time.Hour} {
		if _, err := New(&recordingStore{}, openGate, fixedPolicy(retentionpolicy.Decision{Set: true, MaxAgeDays: days(400)}), Config{ExportGrace: g}, nil); err == nil {
			t.Errorf("grace %s accepted", g)
		}
	}
}
