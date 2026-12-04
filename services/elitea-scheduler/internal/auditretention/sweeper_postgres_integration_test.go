package auditretention

// The sweep against a real PostgreSQL.
//
// `timestamp < $1` is the DATABASE's comparison, not this package's, and a fake
// store repeating it would only prove that the unit test agrees with itself.
// The boundary case in particular — a row stamped exactly at the cutoff — is
// decided by the `<`, and it is the row an operator is most likely to be
// looking for on the day the sweep first runs.
//
// Runs when ELITEA_TEST_DATABASE_URL is set; skips otherwise. Each test builds
// its own throwaway database, so a failing assertion never leaves rows behind
// and two tests cannot see each other's.

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/testpg"
	"os"
	"path/filepath"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// bootstrapDDLPath points across module boundaries on purpose. centry.audit_events
// is created by elitea-main's bootstrap migration and swept by this service, so
// pointing at the real file means a column rename there fails this test instead
// of silently diverging. Retyping the DDL here is how a test comes to pass
// against a shape no deployment has.
const bootstrapDDLPath = "../../../elitea-main/internal/infra/db/migrations/001_initial.sql"

var (
	auditTableDDLRe       = regexp.MustCompile(`(?is)CREATE TABLE IF NOT EXISTS centry\.audit_events \(.*?\n\);`)
	auditIndexDDLRe       = regexp.MustCompile(`(?im)^CREATE INDEX IF NOT EXISTS ix_audit_events_timestamp .*;$`)
	auditDatabaseSequence atomic.Uint64
)

func auditEventsDDL(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(bootstrapDDLPath))
	if err != nil {
		t.Fatalf("read %s: %v", bootstrapDDLPath, err)
	}
	table := auditTableDDLRe.FindString(string(raw))
	// "not found" must FAIL, never quietly skip the table: a bootstrap file
	// that stopped creating centry.audit_events is the thing worth screaming
	// about, and a test that shrugged at it would go green on an empty schema.
	if table == "" {
		t.Fatalf("no CREATE TABLE ... centry.audit_events statement found in %s", bootstrapDDLPath)
	}
	index := auditIndexDDLRe.FindString(string(raw))
	if index == "" {
		t.Fatalf("no ix_audit_events_timestamp index found in %s; the sweep's batch statement "+
			"orders and filters on that column and would fall back to a sequential scan", bootstrapDDLPath)
	}
	return []string{table, index}
}

// newAuditPool builds a throwaway database holding the REAL centry.audit_events
// definition. Only those statements are applied; the rest of 001_initial.sql is
// elitea-main's concern and pulls in a schema graph this module has no business
// creating.
func newAuditPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the audit retention integration tests")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open admin pool: %v", err)
	}
	defer adminPool.Close()

	// Parallel tests can read the same clock tick. The sequence keeps their databases separate.
	databaseName := fmt.Sprintf("elitea_audit_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), auditDatabaseSequence.Add(1))
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{databaseName}.Sanitize()); err != nil {
		t.Fatalf("create isolated database: %v", err)
	}

	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse ELITEA_TEST_DATABASE_URL: %v", err)
	}
	cfg.ConnConfig.Database = databaseName
	cfg.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("open isolated pool: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dropCancel()
		dropPool, dropErr := pgxpool.New(dropCtx, databaseURL)
		if dropErr != nil {
			return
		}
		defer dropPool.Close()
		_, _ = dropPool.Exec(dropCtx,
			"DROP DATABASE IF EXISTS "+pgx.Identifier{databaseName}.Sanitize()+" WITH (FORCE)")
	})

	if _, err := pool.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS centry"); err != nil {
		t.Fatalf("create centry schema: %v", err)
	}
	for _, stmt := range auditEventsDDL(t) {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("apply centry.audit_events DDL: %v\n%s", err, stmt)
		}
	}
	return pool
}

// insertAuditRow writes one row and returns its id, so an assertion can name the
// exact row that survived or went.
func insertAuditRow(t *testing.T, pool *pgxpool.Pool, at time.Time, action, traceID string) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(context.Background(),
		`INSERT INTO centry.audit_events (timestamp, event_type, action, trace_id, is_error)
		 VALUES ($1, 'api', $2, $3, false) RETURNING id`, at, action, traceID).Scan(&id)
	if err != nil {
		t.Fatalf("insert audit row %q: %v", action, err)
	}
	return id
}

// survivingActions reads the table back the way an assertion should: by row, not
// by count.
func survivingActions(t *testing.T, pool *pgxpool.Pool) map[string]bool {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT action FROM centry.audit_events`)
	if err != nil {
		t.Fatalf("read audit rows back: %v", err)
	}
	defer rows.Close()
	surviving := map[string]bool{}
	for rows.Next() {
		var action string
		if err := rows.Scan(&action); err != nil {
			t.Fatalf("scan action: %v", err)
		}
		surviving[action] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate audit rows: %v", err)
	}
	return surviving
}

// TestRowsOlderThanTheWindowGoAndNewerRowsStay — the whole point of the package,
// with the boundary stated exactly.
//
// Three rows around the edge: one a second older than the cutoff, one AT the
// cutoff, one a second newer. `timestamp < cutoff` keeps the row that sits on
// the boundary, so an operator asking for "the last 90 days" gets the row
// stamped exactly 90 days ago.
func TestRowsOlderThanTheWindowGoAndNewerRowsStay(t *testing.T) {
	t.Parallel()

	pool := newAuditPool(t)
	now := time.Now().UTC()
	window := 90 * 24 * time.Hour
	cutoff := now.Add(-window)

	insertAuditRow(t, pool, cutoff.Add(-time.Second), "one second past the window", "boundary")
	insertAuditRow(t, pool, cutoff, "exactly on the boundary", "boundary")
	insertAuditRow(t, pool, cutoff.Add(time.Second), "one second inside the window", "boundary")
	insertAuditRow(t, pool, now.Add(-time.Hour), "an hour old", "recent")
	insertAuditRow(t, pool, now.Add(-365*24*time.Hour), "a year old", "ancient")

	sweeper := newTestSweeper(t, pool, openGate, Config{
		RetentionDays: 90, BatchSize: 100, MaxBatchesPerPass: 10,
	}, now)

	stats, err := sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if stats.Deleted != 2 {
		t.Errorf("deleted = %d, want 2 (the year-old row and the one a second past the window)", stats.Deleted)
	}
	if !stats.Drained {
		t.Error("the pass did not report that it drained the eligible rows")
	}

	surviving := survivingActions(t, pool)
	for _, action := range []string{"exactly on the boundary", "one second inside the window", "an hour old"} {
		if !surviving[action] {
			t.Errorf("the sweep removed %q, which is inside the window", action)
		}
	}
	for _, action := range []string{"one second past the window", "a year old"} {
		if surviving[action] {
			t.Errorf("the sweep left %q, which is outside the window", action)
		}
	}
	if len(surviving) != 3 {
		t.Errorf("%d rows survived, want 3: %v", len(surviving), surviving)
	}
}

// TestTheE2ESeedersFixtureRowsSurvive.
//
// Journey 29 reads four rows the E2E seeder writes into this table
// (apps/elitea-web/scripts/e2e-stack.sh, "audit trail fixture"). They are
// stamped inside the current day so the browser's default "Today" window
// contains them, so any sane retention window contains them too — but "so it
// should" is the reasoning that ships defects, and a sweeper that removed them
// would break journey 29 in a way that reads as a flake.
//
// The window here is the FLOOR, the shortest one this package will ever act on.
// If the fixture rows survive that, they survive every configuration an
// operator can set.
func TestTheE2ESeedersFixtureRowsSurvive(t *testing.T) {
	t.Parallel()

	pool := newAuditPool(t)
	now := time.Now().UTC()

	// The seeder's own shape: a base no earlier than the start of the current
	// day, and four rows running forward from it.
	base := now.Add(-20 * time.Minute)
	if startOfDay := now.Truncate(24 * time.Hour); base.Before(startOfDay) {
		base = startOfDay
	}
	fixtures := map[string]time.Duration{
		"POST /chat/e2e":  0,
		"completion/e2e":  time.Minute,
		"search/e2e":      2 * time.Minute,
		"GET /agents/e2e": 10 * time.Minute,
	}
	for action, offset := range fixtures {
		traceID := "e2e-trace-alpha"
		if action == "GET /agents/e2e" {
			traceID = "e2e-trace-beta"
		}
		insertAuditRow(t, pool, base.Add(offset), action, traceID)
	}
	insertAuditRow(t, pool, now.Add(-8*24*time.Hour), "eight days old", "old")

	sweeper := newTestSweeper(t, pool, openGate, Config{
		RetentionDays: MinimumRetentionDays, BatchSize: 100, MaxBatchesPerPass: 10,
	}, now)

	stats, err := sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if stats.Deleted != 1 {
		t.Errorf("deleted = %d, want 1 (the eight-day-old row only)", stats.Deleted)
	}

	surviving := survivingActions(t, pool)
	for action := range fixtures {
		if !surviving[action] {
			t.Errorf("the sweep removed journey 29's fixture row %q at the shortest window this package allows", action)
		}
	}
	if surviving["eight days old"] {
		t.Error("the sweep left a row eight days past a seven-day window")
	}
}

// TestAPassBatchesRatherThanDeletingInOneStatement.
//
// The batch ceiling has to be visible in what the DATABASE did, not only in the
// returned counts: a batch size that reached the LIMIT clause as a no-op would
// leave every assertion in the unit test green while one statement took a lock
// on the whole table.
func TestAPassBatchesRatherThanDeletingInOneStatement(t *testing.T) {
	t.Parallel()

	pool := newAuditPool(t)
	now := time.Now().UTC()
	for i := range 10 {
		insertAuditRow(t, pool, now.Add(-time.Duration(400+i)*24*time.Hour),
			fmt.Sprintf("expired row %d", i), "bulk")
	}
	insertAuditRow(t, pool, now.Add(-time.Hour), "kept", "recent")

	sweeper := newTestSweeper(t, pool, openGate, Config{
		RetentionDays: 90, BatchSize: 3, MaxBatchesPerPass: 2,
	}, now)

	// First pass: bounded at 2 × 3 = 6 rows, and it must NOT claim to have
	// drained the table.
	first, err := sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("first Sweep: %v", err)
	}
	if first.Deleted != 6 || first.Batches != 2 || first.Drained {
		t.Errorf("first pass = %+v, want 6 rows in 2 batches, not drained", first)
	}

	// Second pass: the remaining four, then a short batch ends it.
	second, err := sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("second Sweep: %v", err)
	}
	if second.Deleted != 4 || !second.Drained {
		t.Errorf("second pass = %+v, want the remaining 4 rows and a drained pass", second)
	}

	surviving := survivingActions(t, pool)
	if len(surviving) != 1 || !surviving["kept"] {
		t.Errorf("after two passes the table holds %v, want only the recent row", surviving)
	}
}

// TestAMaintenanceWindowLeavesTheTableAlone, against the real table.
//
// The unit test proves no statement is issued. This proves the rows are still
// there afterwards, and that the pass after the window removes exactly what the
// suppressed pass would have — the recoverable half of the gate.
func TestAMaintenanceWindowLeavesTheTableAlone(t *testing.T) {
	t.Parallel()

	pool := newAuditPool(t)
	now := time.Now().UTC()
	insertAuditRow(t, pool, now.Add(-400*24*time.Hour), "expired", "old")
	insertAuditRow(t, pool, now.Add(-time.Hour), "kept", "recent")

	var closed bool
	sweeper := newTestSweeper(t, pool, func(context.Context) bool { return closed }, Config{
		RetentionDays: 90, BatchSize: 100, MaxBatchesPerPass: 10,
	}, now)

	closed = true
	suppressed, err := sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("suppressed Sweep: %v", err)
	}
	if !suppressed.Suppressed || suppressed.Deleted != 0 {
		t.Errorf("suppressed pass = %+v, want a suppressed pass that deleted nothing", suppressed)
	}
	if surviving := survivingActions(t, pool); !surviving["expired"] {
		t.Error("a pass inside a maintenance window removed an expired row")
	}

	closed = false
	after, err := sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("Sweep after the window: %v", err)
	}
	if after.Deleted != 1 {
		t.Errorf("the pass after the window deleted %d row(s), want the 1 the suppressed pass left", after.Deleted)
	}
	surviving := survivingActions(t, pool)
	if len(surviving) != 1 || !surviving["kept"] {
		t.Errorf("after the window the table holds %v, want only the recent row", surviving)
	}
}

// auditExportMigrationPath is elitea-main's migration that adds the export
// order column and the export positions, applied for real for the same reason
// as bootstrapDDLPath.
const auditExportMigrationPath = "../../../elitea-main/migrations/shared/0196_audit_export.sql"

// TestRetentionNeverDeletesRowsTheSIEMExportHasNotDelivered: with audit export
// on, an expired row after the slowest sink's position survives until the
// export has passed it, and goes on the next pass after that.
func TestRetentionNeverDeletesRowsTheSIEMExportHasNotDelivered(t *testing.T) {
	t.Parallel()

	pool := newAuditPool(t)
	sweeper := newTestSweeper(t, pool, openGate, Config{RetentionDays: 30, BatchSize: 100, MaxBatchesPerPass: 10}, time.Now().UTC())
	expired := time.Now().UTC().Add(-60 * 24 * time.Hour)
	insertAuditRow(t, pool, expired, "expired before 0196", "export")

	migration, err := os.ReadFile(filepath.Clean(auditExportMigrationPath))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), string(migration)); err != nil {
		t.Fatalf("apply 0196: %v", err)
	}
	delivered := insertAuditRow(t, pool, expired, "expired, exported", "export")
	pending := insertAuditRow(t, pool, expired, "expired, not yet exported", "export")

	// Two sinks; the slower one has delivered up to `delivered`.
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.audit_export_cursors (stream, sink, last_txid, last_id)
SELECT 'admin_audit', 'webhook', export_txid, id FROM centry.audit_events WHERE id = $1
UNION ALL
SELECT 'admin_audit', 'otlp', export_txid, id FROM centry.audit_events WHERE id = $2`, delivered, pending); err != nil {
		t.Fatal(err)
	}
	stats, err := sweeper.Sweep(context.Background())
	if err != nil || stats.HeldForExport == nil || stats.Deleted != 2 {
		t.Fatalf("export on: stats=%+v err=%v; want the pre-0196 and the delivered rows deleted", stats, err)
	}
	surviving := survivingActions(t, pool)
	if !surviving["expired, not yet exported"] || surviving["expired, exported"] || surviving["expired before 0196"] {
		t.Fatalf("surviving = %v", surviving)
	}

	// The export catches up; the next pass removes the row.
	if _, err := pool.Exec(context.Background(), `
UPDATE elitea_runtime.audit_export_cursors c SET last_txid = e.export_txid, last_id = e.id
  FROM centry.audit_events e WHERE e.id = $1`, pending); err != nil {
		t.Fatal(err)
	}
	if stats, err := sweeper.Sweep(context.Background()); err != nil || stats.Deleted != 1 {
		t.Fatalf("after catch-up: stats=%+v err=%v", stats, err)
	}
}

// sinkRecordsMigrationPath is elitea-main's migration that makes export sinks
// records and keys the cursor by (stream, sink_id, partition_key) (#2482).
const sinkRecordsMigrationPath = "../../../elitea-main/migrations/shared/0305_audit_export_sink_records.sql"

// TestRetentionStopsWaitingForADeletedSinkRecord: after 0305 an old-format
// position still holds expired rows back (it was carried over), and deleting
// the sink's record removes its positions, so the next pass no longer waits
// for that sink.
func TestRetentionStopsWaitingForADeletedSinkRecord(t *testing.T) {
	t.Parallel()

	pool := newAuditPool(t)
	sweeper := newTestSweeper(t, pool, openGate, Config{RetentionDays: 30, BatchSize: 100, MaxBatchesPerPass: 10}, time.Now().UTC())
	expired := time.Now().UTC().Add(-60 * 24 * time.Hour)
	applyMainMigration(t, pool, auditExportMigrationPath)
	delivered := insertAuditRow(t, pool, expired, "expired, exported", "export")
	pending := insertAuditRow(t, pool, expired, "expired, not yet exported", "export")
	// Old-format positions: webhook is behind, otlp has passed both rows.
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.audit_export_cursors (stream, sink, last_txid, last_id)
SELECT 'admin_audit', 'webhook', export_txid, id FROM centry.audit_events WHERE id = $1
UNION ALL
SELECT 'admin_audit', 'otlp', export_txid, id FROM centry.audit_events WHERE id = $2`, delivered, pending); err != nil {
		t.Fatal(err)
	}
	applyMainMigration(t, pool, sinkRecordsMigrationPath)

	stats, err := sweeper.Sweep(context.Background())
	if err != nil || stats.HeldForExport == nil || stats.Deleted != 1 {
		t.Fatalf("after 0305: stats=%+v err=%v; want the delivered row deleted and the carried-over position holding", stats, err)
	}
	if !survivingActions(t, pool)["expired, not yet exported"] {
		t.Fatal("a row the slower sink has not delivered was deleted")
	}

	if _, err := pool.Exec(context.Background(), `DELETE FROM elitea_runtime.audit_export_sinks WHERE name = 'webhook'`); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM elitea_runtime.audit_export_cursors c
  LEFT JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
 WHERE k.id IS NULL`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("cursors without a sink record = %d, %v; the delete must cascade", left, err)
	}
	if stats, err := sweeper.Sweep(context.Background()); err != nil || stats.Deleted != 1 {
		t.Fatalf("after deleting the sink record: stats=%+v err=%v; want the row the deleted sink held deleted", stats, err)
	}
}

// auditChainMigrationPath is elitea-main's migration that chains the table
// (ADR-0042, issue #1499), applied for real for the same reason as
// bootstrapDDLPath.
const auditChainMigrationPath = "../../../elitea-main/migrations/shared/0206_audit_events_chain.sql"

func applyMainMigration(t *testing.T, pool *pgxpool.Pool, path string) {
	t.Helper()
	migration, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), string(migration)); err != nil {
		t.Fatalf("apply %s: %v", filepath.Base(path), err)
	}
}

// assertChainVerifies re-walks the chain from the head's prune anchor:
// consecutive positions, each prev_hash the previous row's hash (the anchor's
// for the first), each hash sha256(prev_hash || canonical), and the last row
// at the head. elitea-main's audit.VerifyChain is the product verifier; it is
// internal to that module, so this is the same rule in SQL.
func assertChainVerifies(t *testing.T, pool *pgxpool.Pool) (pruned, last int64) {
	t.Helper()
	var broken, highest int64
	err := pool.QueryRow(context.Background(), `
WITH head AS (
    SELECT last_seq, pruned_seq, pruned_hash
      FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = '0'
), walked AS (
    SELECT l.partition_seq, l.prev_hash, l.hash,
           CASE WHEN e.id IS NOT NULL THEN
               sha256(l.prev_hash || convert_to(centry.audit_event_canonical(e, l.partition_key, l.partition_seq), 'UTF8'))
           END AS recomputed,
           lag(l.hash) OVER w AS prior_hash, lag(l.partition_seq) OVER w AS prior_seq
      FROM elitea_runtime.audit_events_chain AS l
      LEFT JOIN centry.audit_events AS e ON e.id = l.audit_id
    WINDOW w AS (ORDER BY l.partition_seq)
)
SELECT (SELECT count(*) FROM walked, head
         WHERE walked.recomputed IS NULL
            OR walked.hash <> walked.recomputed
            OR walked.prev_hash <> COALESCE(walked.prior_hash, head.pruned_hash)
            OR walked.partition_seq <> COALESCE(walked.prior_seq + 1, head.pruned_seq + 1)),
       COALESCE((SELECT max(partition_seq) FROM walked), (SELECT pruned_seq FROM head)),
       (SELECT pruned_seq FROM head), (SELECT last_seq FROM head)`).Scan(&broken, &highest, &pruned, &last)
	if err != nil {
		t.Fatalf("walk the chain: %v", err)
	}
	if broken != 0 {
		t.Fatalf("%d chained row(s) do not verify from the prune anchor (pruned_seq %d)", broken, pruned)
	}
	if highest != last {
		t.Fatalf("the chain ends at partition_seq %d, the head is at %d", highest, last)
	}
	return pruned, last
}

// TestRetentionPrunesTheChainAsAPrefixAndItStillVerifies: once 0206 chains
// the table, a pass deletes the expired rows from before the chain by time
// and the chained rows only as a prefix, stopping at the first row still
// inside the window even with expired rows behind it, and moves the prune
// anchor so the surviving chain verifies.
func TestRetentionPrunesTheChainAsAPrefixAndItStillVerifies(t *testing.T) {
	t.Parallel()

	pool := newAuditPool(t)
	now := time.Now().UTC()
	day := 24 * time.Hour
	insertAuditRow(t, pool, now.Add(-90*day), "before the chain", "chain")
	applyMainMigration(t, pool, auditExportMigrationPath)
	applyMainMigration(t, pool, auditChainMigrationPath)

	for _, row := range []struct {
		action string
		age    time.Duration
	}{
		{"seq 1, expired", 60 * day},
		{"seq 2, expired", 50 * day},
		{"seq 3, inside the window", 10 * day},
		{"seq 4, expired behind seq 3", 40 * day},
		{"seq 5, recent", time.Hour},
	} {
		insertAuditRow(t, pool, now.Add(-row.age), row.action, "chain")
	}
	if pruned, last := assertChainVerifies(t, pool); pruned != 0 || last != 5 {
		t.Fatalf("before the sweep: pruned %d, head %d; want 0 and 5", pruned, last)
	}

	// Batch 2: the first batch takes the unchained row and seq 1; the second
	// stops at seq 3.
	sweeper := newTestSweeper(t, pool, openGate, Config{RetentionDays: 30, BatchSize: 2, MaxBatchesPerPass: 10}, now)
	stats, err := sweeper.Sweep(context.Background())
	if err != nil || stats.Deleted != 3 || !stats.Drained {
		t.Fatalf("first pass: stats=%+v err=%v; want 3 deleted and drained", stats, err)
	}
	surviving := survivingActions(t, pool)
	if len(surviving) != 3 || !surviving["seq 3, inside the window"] || !surviving["seq 4, expired behind seq 3"] {
		t.Fatalf("after the first pass: surviving = %v", surviving)
	}
	if pruned, _ := assertChainVerifies(t, pool); pruned != 2 {
		t.Fatalf("after the first pass the prune anchor is at %d, want 2", pruned)
	}

	// 25 days on, seq 3 has expired too; seq 5 has not.
	later := newTestSweeper(t, pool, openGate, Config{RetentionDays: 30, BatchSize: 100, MaxBatchesPerPass: 10}, now.Add(25*day))
	if stats, err := later.Sweep(context.Background()); err != nil || stats.Deleted != 2 {
		t.Fatalf("second pass: stats=%+v err=%v; want seq 3 and 4 deleted", stats, err)
	}
	if pruned, last := assertChainVerifies(t, pool); pruned != 4 || last != 5 {
		t.Fatalf("after the second pass: pruned %d, head %d; want 4 and 5", pruned, last)
	}
}
