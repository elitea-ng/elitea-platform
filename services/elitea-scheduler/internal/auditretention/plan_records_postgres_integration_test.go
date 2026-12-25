package auditretention

// The sweep of plan records against a real PostgreSQL (ADR-0064 section 5,
// "Plan retention"; issue 3820, V9). The plan tables are elitea-main's shared
// migration 0406 and the legal hold table is shared 0195, both read from their
// files, so a change of either that breaks the sweep fails here.

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/retentionpolicy"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/testpg"
)

const (
	planMigrationPath = "../../../elitea-main/migrations/shared/0406_admin_plans.sql"
	holdMigrationPath = "../../../elitea-main/migrations/shared/0195_retention_policy.sql"
)

var holdTableRe = regexp.MustCompile(`(?is)CREATE TABLE IF NOT EXISTS elitea_runtime\.legal_holds \(.*?\n\);`)

func newPlanPool(t *testing.T, withHolds bool) *pgxpool.Pool {
	t.Helper()
	pool := newAuditPool(t)
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	// 0399 adds the plan id column; the bootstrap table of the audit tests has
	// the shape before it.
	exec(`ALTER TABLE centry.audit_events ADD COLUMN IF NOT EXISTS plan_id varchar(64)`)
	migration, err := os.ReadFile(filepath.Clean(planMigrationPath))
	if err != nil {
		t.Fatal(err)
	}
	exec(string(migration))
	if withHolds {
		raw, err := os.ReadFile(filepath.Clean(holdMigrationPath))
		if err != nil {
			t.Fatal(err)
		}
		table := holdTableRe.FindString(string(raw))
		if table == "" {
			t.Fatalf("no legal_holds table in %s", holdMigrationPath)
		}
		exec(`CREATE SCHEMA IF NOT EXISTS elitea_runtime`)
		exec(table)
		// The person of a hold is named by GUID (shared 0436).
		exec(`ALTER TABLE elitea_runtime.legal_holds ADD COLUMN user_guid uuid`)
		exec(`ALTER TABLE elitea_runtime.legal_holds DROP CONSTRAINT IF EXISTS legal_holds_scope_key`)
	}
	if err := testpg.RetypeIDColumns(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func insertPlan(t *testing.T, pool *pgxpool.Pool, id string, person uint64, state string, closedAgo time.Duration) {
	t.Helper()
	closed := "NULL"
	outcome := "NULL"
	if state != "ready" && state != "applying" {
		closed = "now() - make_interval(secs => " + secondsOf(closedAgo) + ")"
		outcome = "'" + state + "'"
	}
	_, err := pool.Exec(context.Background(), `
		INSERT INTO elitea_auth.admin_plans (id, person_id, client_id, token_id, scopes, credential_kind, tool, fingerprint, state, level,
		                                     summary, steps, standing_hash, grant_hash, created_at, expires_at, closed_at, outcome)
		VALUES ($1, $2, 'c', '1', '{}', 'mcp', 't', repeat('a', 64), $3, 'none', '', '[{"index":0}]'::jsonb,
		        repeat('b', 64), repeat('c', 64), now() - interval '10 days', now() - interval '9 days', `+closed+`, `+outcome+`)`, id, objectids.UserIDFromTestNumber(person), state)
	if err != nil {
		t.Fatalf("insert plan %s: %v", id, err)
	}
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO elitea_auth.admin_plan_payloads (plan_id, steps, diff) VALUES ($1, '[]'::jsonb, '[]'::jsonb)`, id); err != nil {
		t.Fatalf("insert payload %s: %v", id, err)
	}
}

func secondsOf(d time.Duration) string { return strconv.FormatInt(int64(d.Seconds()), 10) }

func planRows(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT id, state FROM elitea_auth.admin_plans`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			t.Fatal(err)
		}
		out[id] = state
	}
	return out
}

func planID(n int) string {
	const hex = "0123456789abcdef"
	id := "pl_"
	for i := 0; i < 32; i++ {
		id += string(hex[(n+i)%16])
	}
	return id
}

func payloadCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_auth.admin_plan_payloads`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// V9: a redacted record survives expiry, and is removed only with its audit
// rows: while an audit row names it, it stays; when the audit sweep removes the
// last, the same pass removes the record.
func TestAPlanRecordIsRemovedOnlyTogetherWithItsAuditRows(t *testing.T) {
	t.Parallel()
	pool := newPlanPool(t, true)
	now := time.Now().UTC()
	old := now.Add(-100 * 24 * time.Hour)
	kept, orphan, fresh := planID(1), planID(2), planID(3)
	insertPlan(t, pool, kept, 7, "expired", 100*24*time.Hour)
	insertPlan(t, pool, orphan, 7, "applied", 100*24*time.Hour)
	insertPlan(t, pool, fresh, 7, "applied", time.Hour)
	// The record `kept` is named by an audit row that is inside the window (a
	// show of the closed plan, last week); `fresh` by one past it.
	id := insertAuditRow(t, pool, now.Add(-7*24*time.Hour), "show of the old plan", "t1")
	if _, err := pool.Exec(context.Background(), `UPDATE centry.audit_events SET plan_id = $2 WHERE id = $1`, id, kept); err != nil {
		t.Fatal(err)
	}
	past := insertAuditRow(t, pool, old, "step of the fresh plan", "t2")
	if _, err := pool.Exec(context.Background(), `UPDATE centry.audit_events SET plan_id = $2 WHERE id = $1`, past, fresh); err != nil {
		t.Fatal(err)
	}

	sweeper := newTestSweeper(t, pool, openGate, Config{RetentionDays: 90, BatchSize: 100, MaxBatchesPerPass: 10}, now)
	if outcome, err := sweeper.Pass(context.Background()); err != nil || outcome == "" {
		t.Fatalf("pass: %q %v", outcome, err)
	}
	rows := planRows(t, pool)
	if _, ok := rows[kept]; !ok {
		t.Error("a record was removed while an audit row names it")
	}
	if _, ok := rows[orphan]; ok {
		t.Error("a record that no audit row names stays past the window")
	}
	if _, ok := rows[fresh]; !ok {
		t.Error("a record inside the window was removed")
	}
	if surviving := survivingActions(t, pool); surviving["step of the fresh plan"] {
		t.Error("the audit row past the window stays")
	}

	// The audit row of `kept` leaves the window; the next pass removes both.
	later := now.Add(100 * 24 * time.Hour)
	sweeper = newTestSweeper(t, pool, openGate, Config{RetentionDays: 90, BatchSize: 100, MaxBatchesPerPass: 10}, later)
	if _, err := sweeper.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rows := planRows(t, pool); len(rows) != 0 {
		t.Errorf("records left after their audit rows went: %v", rows)
	}
}

// A person under a legal hold keeps the records of their plans, and a released
// hold does not.
func TestPlanRecordsOfAPersonUnderLegalHoldAreKept(t *testing.T) {
	t.Parallel()
	pool := newPlanPool(t, true)
	now := time.Now().UTC()
	held, free, released := planID(4), planID(5), planID(6)
	insertPlan(t, pool, held, 11, "applied", 200*24*time.Hour)
	insertPlan(t, pool, free, 12, "applied", 200*24*time.Hour)
	insertPlan(t, pool, released, 13, "applied", 200*24*time.Hour)
	for _, sql := range []string{
		`INSERT INTO elitea_runtime.legal_holds (scope, user_guid, reason, created_by) VALUES ('user', '00000000-0000-0000-0000-000000000011', 'litigation', '00000000-0000-0000-0000-000000000001')`,
		`INSERT INTO elitea_runtime.legal_holds (scope, user_guid, reason, created_by, released_by, released_at) VALUES ('user', '00000000-0000-0000-0000-000000000013', 'old', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', now())`,
	} {
		if _, err := pool.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	sweeper := newTestSweeper(t, pool, openGate, Config{RetentionDays: 90, BatchSize: 100, MaxBatchesPerPass: 10}, now)
	if _, err := sweeper.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows := planRows(t, pool)
	if _, ok := rows[held]; !ok || len(rows) != 1 {
		t.Errorf("rows %v, want only the held record", rows)
	}
}

// Plans that ran out of time and were never looked at are closed by the sweep,
// and their payloads (the inputs of their steps) are deleted: an input does not
// wait for someone to touch an expired plan. A plan left applying by a server
// that died is closed as it stands.
func TestThePlanSweepClosesPlansNobodyTouchedAndDeletesTheirPayloads(t *testing.T) {
	t.Parallel()
	pool := newPlanPool(t, false)
	now := time.Now().UTC()
	untouched, live, stuck := planID(7), planID(8), planID(9)
	insertPlan(t, pool, untouched, 21, "ready", 0)
	insertPlan(t, pool, live, 22, "ready", 0)
	insertPlan(t, pool, stuck, 23, "applying", 0)
	for _, sql := range []string{
		`UPDATE elitea_auth.admin_plans SET expires_at = now() + interval '10 minutes' WHERE id = '` + live + `'`,
		`UPDATE elitea_auth.admin_plans SET lease_id = gen_random_uuid(), lease_until = now() - interval '2 hours' WHERE id = '` + stuck + `'`,
		`INSERT INTO elitea_auth.admin_plan_receipts (plan_id, step_index, status, lease_id) SELECT id, 0, 'started', lease_id FROM elitea_auth.admin_plans WHERE id = '` + stuck + `'`,
	} {
		if _, err := pool.Exec(context.Background(), sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	sweeper := newTestSweeper(t, pool, openGate, Config{RetentionDays: 90, BatchSize: 100, MaxBatchesPerPass: 10}, now)
	stats, err := sweeper.SweepPlanRecords(context.Background(), now.Add(-90*24*time.Hour))
	if err != nil || stats.Closed != 2 || stats.Deleted != 0 {
		t.Fatalf("stats %+v err %v", stats, err)
	}
	rows := planRows(t, pool)
	if rows[untouched] != "expired" || rows[live] != "ready" || rows[stuck] != "partially_applied" {
		t.Fatalf("states %v", rows)
	}
	if payloadCount(t, pool) != 1 {
		t.Fatalf("payloads left: %d, want only the live plan's", payloadCount(t, pool))
	}
	var code string
	if err := pool.QueryRow(context.Background(), `SELECT outcome_code FROM elitea_auth.admin_plans WHERE id = $1`, stuck).Scan(&code); err != nil || code != planUnknownCode {
		t.Fatalf("code %q %v", code, err)
	}
}

// A database that has no plan tables, no plan column or no hold table (an
// older schema) is swept without error.
func TestThePlanSweepToleratesAnOlderSchema(t *testing.T) {
	t.Parallel()
	pool := newAuditPool(t)
	sweeper := newTestSweeper(t, pool, openGate, Config{RetentionDays: 90, BatchSize: 100, MaxBatchesPerPass: 10}, time.Now().UTC())
	if stats, err := sweeper.SweepPlanRecords(context.Background(), time.Now()); err != nil || stats != (PlanStats{}) {
		t.Fatalf("%+v %v", stats, err)
	}
	// Plan tables but no hold table and no audit column.
	pool = newPlanPool(t, false)
	if _, err := pool.Exec(context.Background(), `ALTER TABLE centry.audit_events DROP COLUMN plan_id`); err != nil {
		t.Fatal(err)
	}
	insertPlan(t, pool, planID(10), 31, "applied", 200*24*time.Hour)
	sweeper = newTestSweeper(t, pool, openGate, Config{RetentionDays: 90, BatchSize: 100, MaxBatchesPerPass: 10}, time.Now().UTC())
	if stats, err := sweeper.SweepPlanRecords(context.Background(), time.Now().Add(-90*24*time.Hour)); err != nil || stats.Deleted != 1 {
		t.Fatalf("%+v %v", stats, err)
	}
}

// A policy that keeps audit rows forever still closes the plans that ran out of
// time and deletes their inputs, and keeps every record.
func TestAKeepForeverPolicyStillDeletesTheInputsOfExpiredPlans(t *testing.T) {
	t.Parallel()
	pool := newPlanPool(t, true)
	insertPlan(t, pool, planID(11), 41, "ready", 0)
	insertPlan(t, pool, planID(12), 42, "applied", 400*24*time.Hour)
	sweeper := newPolicySweeper(t, pool, 0, policyReader(retentionpolicy.Decision{Set: true}, nil), time.Now().UTC())
	if _, err := sweeper.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows := planRows(t, pool)
	if len(rows) != 2 || rows[planID(11)] != "expired" || payloadCount(t, pool) != 1 {
		t.Fatalf("rows %v payloads %d", rows, payloadCount(t, pool))
	}
}

// On a large audit table the migration does not build the plan_id index (a
// plain build would block the audit writers). Without it the sweep must not
// delete a record: it could not tell, without a scan per record, whether an
// audit row still names it. The records stay until the index exists.
func TestPlanRecordsAreKeptWhileTheAuditPlanIndexIsMissing(t *testing.T) {
	t.Parallel()
	pool := newPlanPool(t, true)
	now := time.Now().UTC()
	orphan := planID(8)
	insertPlan(t, pool, orphan, 7, "applied", 200*24*time.Hour)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DROP INDEX centry.audit_events_plan_id_idx`); err != nil {
		t.Fatal(err)
	}
	sweeper := newTestSweeper(t, pool, openGate, Config{RetentionDays: 90, BatchSize: 100, MaxBatchesPerPass: 10}, now)
	if _, err := sweeper.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := planRows(t, pool)[orphan]; !ok {
		t.Fatal("a record was deleted while its audit rows could not be looked up")
	}
	if _, err := pool.Exec(ctx, `CREATE INDEX audit_events_plan_id_idx ON centry.audit_events (plan_id) WHERE plan_id IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := sweeper.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := planRows(t, pool)[orphan]; ok {
		t.Fatal("the record stays after the index was built")
	}
}
