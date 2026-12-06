package auditretention

// Expiry before export (ADR-0058 E4.9, issue 2396) against a real
// PostgreSQL: an enabled sink behind an expired row holds it for the export
// grace only; then the row is deleted and the same statement records the
// loss per sink. A disabled sink record never holds.

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// expiryLossesMigrationPath is elitea-main's migration that adds the loss
// table. Only its table and index are applied here: the rest of the file
// names tables this throwaway database does not have.
const expiryLossesMigrationPath = "../../../elitea-main/migrations/shared/0312_signal_export_and_expiry_losses.sql"

var expiryLossesDDLRe = regexp.MustCompile(`(?s)CREATE TABLE IF NOT EXISTS elitea_runtime\.audit_export_expiry_losses \(.*?\n\);|CREATE INDEX IF NOT EXISTS audit_export_expiry_losses_unsignalled.*?;`)

func applyExpiryLosses(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(expiryLossesMigrationPath))
	if err != nil {
		t.Fatal(err)
	}
	stmts := expiryLossesDDLRe.FindAllString(string(raw), -1)
	if len(stmts) != 2 {
		t.Fatalf("found %d loss table statements in %s, want the table and its index", len(stmts), expiryLossesMigrationPath)
	}
	for _, stmt := range stmts {
		if _, err := pool.Exec(context.Background(), stmt); err != nil {
			t.Fatalf("apply %s: %v", stmt, err)
		}
	}
}

// exportSink makes an operator sink record with an admin_audit position just
// after row afterID (0: the stream's start).
func exportSink(t *testing.T, pool *pgxpool.Pool, name string, enabled bool, afterID int64) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
WITH k AS (
    INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, enabled) VALUES ($1, 'webhook', 'operator', $2)
    RETURNING id
)
INSERT INTO elitea_runtime.audit_export_cursors (stream, sink_id, last_txid, last_id)
SELECT 'admin_audit', k.id, COALESCE((SELECT export_txid FROM centry.audit_events WHERE id = $3), 0), $3 FROM k`,
		name, enabled, afterID); err != nil {
		t.Fatal(err)
	}
}

type lossRow struct {
	sink           string
	rows           int64
	oldest, newest time.Time
}

func lossRows(t *testing.T, pool *pgxpool.Pool) []lossRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT sink_name, rows, oldest_at, newest_at FROM elitea_runtime.audit_export_expiry_losses
 WHERE stream = 'admin_audit' AND signalled_at IS NULL ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (lossRow, error) {
		var l lossRow
		return l, r.Scan(&l.sink, &l.rows, &l.oldest, &l.newest)
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAnEnabledSinkHoldsExpiredRowsForTheGraceThenTheLossIsRecorded(t *testing.T) {
	for _, chained := range []bool{false, true} {
		t.Run(map[bool]string{false: "unchained", true: "chained"}[chained], func(t *testing.T) {
			t.Parallel()
			pool := newAuditPool(t)
			applyMainMigration(t, pool, auditExportMigrationPath)
			if chained {
				applyMainMigration(t, pool, auditChainMigrationPath)
			}
			applyMainMigration(t, pool, sinkRecordsMigrationPath)
			applyExpiryLosses(t, pool)

			now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
			day := 24 * time.Hour
			// The window is 30 days and the grace 72 hours: rows older than
			// 33 days are past the grace.
			exported := insertAuditRow(t, pool, now.Add(-50*day), "expired, exported", "grace")
			insertAuditRow(t, pool, now.Add(-40*day), "expired past the grace", "grace")
			insertAuditRow(t, pool, now.Add(-31*day), "expired within the grace", "grace")
			insertAuditRow(t, pool, now.Add(-1*day), "live", "grace")
			// The stale enabled sink (paused or failing) has only the first
			// row; the healthy one has all; the disabled one none.
			exportSink(t, pool, "stale", true, exported)
			var last int64
			if err := pool.QueryRow(context.Background(), `SELECT max(id) FROM centry.audit_events`).Scan(&last); err != nil {
				t.Fatal(err)
			}
			exportSink(t, pool, "healthy", true, last)
			exportSink(t, pool, "disabled", false, 0)

			cfg := Config{RetentionDays: 30, BatchSize: 100, MaxBatchesPerPass: 10, ExportGrace: 72 * time.Hour}
			stats, err := newTestSweeper(t, pool, openGate, cfg, now).Sweep(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			surviving := survivingActions(t, pool)
			if surviving["expired, exported"] || surviving["expired past the grace"] ||
				!surviving["expired within the grace"] || !surviving["live"] {
				t.Fatalf("surviving = %v (stats %+v)", surviving, stats)
			}
			if stats.Deleted != 2 || stats.Lost != 1 || !stats.GraceEnd.Equal(now.Add(-33*day)) {
				t.Fatalf("stats = %+v", stats)
			}
			losses := lossRows(t, pool)
			if len(losses) != 1 || losses[0].sink != "stale" || losses[0].rows != 1 ||
				!losses[0].oldest.Equal(now.Add(-40*day)) || !losses[0].newest.Equal(now.Add(-40*day)) {
				t.Fatalf("losses = %+v, want one row of the stale sink", losses)
			}

			// The clock moves across the grace of the remaining expired row.
			later := now.Add(3 * day)
			stats, err = newTestSweeper(t, pool, openGate, cfg, later).Sweep(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if stats.Deleted != 1 || stats.Lost != 1 || survivingActions(t, pool)["expired within the grace"] {
				t.Fatalf("after the grace: stats %+v surviving %v", stats, survivingActions(t, pool))
			}
			if losses := lossRows(t, pool); len(losses) != 2 || losses[1].sink != "stale" || losses[1].rows != 1 {
				t.Fatalf("losses = %+v", losses)
			}
			if chained {
				assertChainVerifies(t, pool)
			}
		})
	}
}

// A disabled sink record never holds, and a stale enabled one holds inside
// the grace exactly as before the grace existed.
func TestOnlyAnEnabledSinkHoldsInsideTheGrace(t *testing.T) {
	t.Parallel()
	pool := newAuditPool(t)
	applyMainMigration(t, pool, auditExportMigrationPath)
	applyMainMigration(t, pool, sinkRecordsMigrationPath)
	applyExpiryLosses(t, pool)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	insertAuditRow(t, pool, now.Add(-31*24*time.Hour), "expired within the grace", "grace")
	exportSink(t, pool, "paused", false, 0)
	cfg := Config{RetentionDays: 30, BatchSize: 100, MaxBatchesPerPass: 10}
	stats, err := newTestSweeper(t, pool, openGate, cfg, now).Sweep(context.Background())
	if err != nil || stats.HeldForExport != nil || stats.Deleted != 1 || stats.Lost != 0 {
		t.Fatalf("disabled sink: stats %+v err %v; want the row deleted, no hold, no loss", stats, err)
	}
	insertAuditRow(t, pool, now.Add(-31*24*time.Hour), "expired within the grace, enabled sink", "grace")
	if _, err := pool.Exec(context.Background(), `UPDATE elitea_runtime.audit_export_sinks SET enabled = true`); err != nil {
		t.Fatal(err)
	}
	stats, err = newTestSweeper(t, pool, openGate, cfg, now).Sweep(context.Background())
	if err != nil || stats.HeldForExport == nil || stats.Deleted != 0 {
		t.Fatalf("enabled sink inside the grace: stats %+v err %v; want held", stats, err)
	}
	if len(lossRows(t, pool)) != 0 {
		t.Fatal("a held row recorded a loss")
	}
}
