package repos

// The approval ledger's retention and erasure against a real migrated
// database (ADR-0058 decision 7, issue 2484; shared 0315): the append-only
// trigger refuses every UPDATE and DELETE except the three named paths, the
// step_record retention takes a run's rows with the run and leaves a held
// run's rows, a deleted project's rows that a hold kept go once the hold is
// released, and an erased person reads as actor_kind erased while the
// readers keep counting the row. Requires ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
)

// seedLedgerRow writes one ledger row the way the writer shapes it: a
// decision by a person when an actor is given, else a system pause.
func seedLedgerRow(t *testing.T, pool *pgxpool.Pool, projectID objectids.ProjectID, executionID, interruptID, outcome string, actor objectids.UserID) {
	t.Helper()
	phase, kind, actorArg := "pause", "system", any(nil)
	if outcome != "paused" {
		phase = "decision"
	}
	if actor.Valid() {
		kind, actorArg = "user", actor
	}
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.approval_ledger
    (project_id, execution_id, interrupt_id, path, phase, outcome, actor_kind, actor_user_id, audit_event_id)
VALUES ($1, $2, $3, 'root', $4, $5, $6, $7, gen_random_uuid())`,
		projectID, executionID, interruptID, phase, outcome, kind, actorArg); err != nil {
		t.Fatalf("seed ledger row %s/%s: %v", executionID, interruptID, err)
	}
}

func ledgerCount(t *testing.T, pool *pgxpool.Pool, where string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.approval_ledger WHERE `+where, args...).Scan(&n); err != nil {
		t.Fatalf("count ledger rows where %s: %v", where, err)
	}
	return n
}

// inTx runs statements in one transaction and returns the first error.
func inTx(ctx context.Context, pool *pgxpool.Pool, statements ...string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func TestApprovalLedgerGuardAdmitsOnlyTheNamedPaths(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	seedLedgerRow(t, pool, objectids.ProjectIDFromTestNumber(61), "exec-guard-a", "i-1", "approved", objectids.UserIDFromTestNumber(7))
	seedLedgerRow(t, pool, objectids.ProjectIDFromTestNumber(61), "exec-guard-b", "i-1", "rejected", objectids.UserIDFromTestNumber(8))
	seedLedgerRow(t, pool, objectids.ProjectIDFromTestNumber(62), "exec-guard-c", "i-1", "approved", objectids.UserIDFromTestNumber(7))

	refused := map[string][]string{
		"a plain delete":              {`DELETE FROM elitea_runtime.approval_ledger`},
		"a delete of another run":     {`SELECT set_config('elitea.approval_ledger_delete', 'run:exec-guard-a', true)`, `DELETE FROM elitea_runtime.approval_ledger WHERE execution_id = 'exec-guard-b'`},
		"a delete of another project": {`SELECT set_config('elitea.approval_ledger_delete', 'project:00000000-0000-0000-0000-000000000061', true)`, `DELETE FROM elitea_runtime.approval_ledger WHERE project_id = '00000000-0000-0000-0000-000000000062'`},
		"a plain update":              {`UPDATE elitea_runtime.approval_ledger SET outcome = 'rejected' WHERE execution_id = 'exec-guard-a'`},
		"an update of another column under the erasure setting": {`SELECT set_config('elitea.approval_ledger_erasure', 'user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007', true)`, `UPDATE elitea_runtime.approval_ledger SET outcome = 'rejected' WHERE actor_user_id = '00000000-0000-0000-0000-000000000007'`},
		"an erasure that also changes another column":           {`SELECT set_config('elitea.approval_ledger_erasure', 'user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007', true)`, `UPDATE elitea_runtime.approval_ledger SET actor_kind = 'erased', actor_user_id = NULL, tool_name = 'x' WHERE actor_user_id = '00000000-0000-0000-0000-000000000007'`},
		"an erasure of another person":                          {`SELECT set_config('elitea.approval_ledger_erasure', 'user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007', true)`, `UPDATE elitea_runtime.approval_ledger SET actor_kind = 'erased', actor_user_id = NULL WHERE actor_user_id = '00000000-0000-0000-0000-000000000008'`},
		"an erasure without the setting":                        {`UPDATE elitea_runtime.approval_ledger SET actor_kind = 'erased', actor_user_id = NULL WHERE actor_user_id = '00000000-0000-0000-0000-000000000007'`},
		"a re-attribution under the erasure setting":            {`SELECT set_config('elitea.approval_ledger_erasure', 'user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007', true)`, `UPDATE elitea_runtime.approval_ledger SET actor_user_id = '00000000-0000-0000-0000-000000000009' WHERE actor_user_id = '00000000-0000-0000-0000-000000000007'`},
	}
	for name, statements := range refused {
		err := inTx(ctx, pool, statements...)
		if err == nil || !strings.Contains(err.Error(), "approval_ledger") {
			t.Errorf("%s: err = %v, want the ledger guard to refuse it", name, err)
		}
	}
	if got := ledgerCount(t, pool, `actor_kind = 'user'`); got != 3 {
		t.Fatalf("a refused write changed rows: %d user rows, want 3", got)
	}

	// The three admitted paths.
	if err := inTx(ctx, pool,
		`SELECT set_config('elitea.approval_ledger_erasure', 'user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007', true)`,
		`UPDATE elitea_runtime.approval_ledger SET actor_kind = 'erased', actor_user_id = NULL WHERE actor_user_id = '00000000-0000-0000-0000-000000000007'`); err != nil {
		t.Fatalf("the erasure of the named person: %v", err)
	}
	if got := ledgerCount(t, pool, `actor_kind = 'erased' AND actor_user_id IS NULL`); got != 2 {
		t.Fatalf("erased rows = %d, want 2", got)
	}
	if err := inTx(ctx, pool,
		`SELECT set_config('elitea.approval_ledger_delete', 'run:exec-guard-b', true)`,
		`DELETE FROM elitea_runtime.approval_ledger WHERE execution_id = 'exec-guard-b'`); err != nil {
		t.Fatalf("the delete of the named run: %v", err)
	}
	if err := inTx(ctx, pool,
		`SELECT set_config('elitea.approval_ledger_delete', 'project:00000000-0000-0000-0000-000000000062', true)`,
		`DELETE FROM elitea_runtime.approval_ledger WHERE project_id = '00000000-0000-0000-0000-000000000062'`); err != nil {
		t.Fatalf("the delete of the named project: %v", err)
	}
	if got := ledgerCount(t, pool, `true`); got != 1 {
		t.Fatalf("rows left = %d, want 1 (exec-guard-a)", got)
	}
	// The settings are transaction-local: a later plain delete is refused.
	if err := inTx(ctx, pool, `DELETE FROM elitea_runtime.approval_ledger`); err == nil {
		t.Fatal("a plain delete after the admitted ones was accepted")
	}
}

// The step_record retention (DeleteRun) takes an expired run's ledger rows
// in its transaction, after its own hold check; a held run keeps them.
func TestApprovalLedgerFollowsTheRunRetention(t *testing.T) {
	pool, store, service, content := setUpRunSteps(t)
	ctx := context.Background()
	seedEgressExecution(t, pool, "exec-al-old", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31))
	seedEgressExecution(t, pool, "exec-al-held", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(32))
	for _, run := range []string{"exec-al-old", "exec-al-held"} {
		if _, err := service.Report(ctx, run, 1, twoToolsAndARetrieval()); err != nil {
			t.Fatal(err)
		}
		seedLedgerRow(t, pool, objectids.ProjectIDFromTestNumber(3), run, "i-1", "paused", objectids.UserID{})
		seedLedgerRow(t, pool, objectids.ProjectIDFromTestNumber(3), run, "i-2", "approved", objectids.UserIDFromTestNumber(7))
	}
	// A run whose steps were never recorded keeps its rows: no run delete
	// names it.
	seedLedgerRow(t, pool, objectids.ProjectIDFromTestNumber(3), "exec-al-unrecorded", "i-1", "approved", objectids.UserIDFromTestNumber(7))
	old := time.Now().Add(-10 * 24 * time.Hour)
	asReplica(t, pool, `UPDATE elitea_runtime.run_steps SET recorded_at = $1`, old)
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.run_step_heads SET updated_at = $1`, old); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.legal_holds (scope, project_guid, agent_guid, reason, created_by) VALUES ('agent', '00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000032', 'litigation', '00000000-0000-0000-0000-000000000001')`); err != nil {
		t.Fatal(err)
	}
	for class, days := range map[string]int{"step_content": 1, "step_record": 7} {
		if _, err := pool.Exec(ctx, `
UPDATE elitea_runtime.retention_policy SET max_age_days = $2 WHERE scope = 'platform' AND data_class = $1`, class, days); err != nil {
			t.Fatal(err)
		}
	}
	gate := func(context.Context) (bool, error) { return false, nil }
	sweeper, err := runevidence.NewSweeper(NewRetentionPolicyRepo(pool), store, content, gate, runevidence.RetentionConfig{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sweeper.SweepContent(ctx); err != nil {
		t.Fatal(err)
	}
	records, err := sweeper.SweepRecords(ctx)
	if err != nil || records.DeletedRuns != 1 || records.Errors != 0 {
		t.Fatalf("record sweep: %+v %v", records, err)
	}
	if got := ledgerCount(t, pool, `execution_id = 'exec-al-old'`); got != 0 {
		t.Fatalf("the expired run kept %d ledger rows", got)
	}
	if got := ledgerCount(t, pool, `execution_id = 'exec-al-held'`); got != 2 {
		t.Fatalf("the held run has %d ledger rows, want 2", got)
	}
	if got := ledgerCount(t, pool, `execution_id = 'exec-al-unrecorded'`); got != 1 {
		t.Fatalf("a run with no step records lost its ledger row: %d", got)
	}
}

// Rows of a deleted project that a legal hold kept at the deletion go once
// the hold is released (owner decision 2026-12-06); the test of "deleted"
// is the journal row with no project row, so a project created again with
// the id keeps its rows, and a live project is never touched.
func TestApprovalLedgerPurgesReleasedRowsOfDeletedProjects(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	store, err := ComposeRunSteps(pool)
	if err != nil {
		t.Fatal(err)
	}
	deleted, live := objectids.ProjectIDFromTestNumber(7701), objectids.ProjectIDFromTestNumber(7702)
	seedBareProject(t, pool, live)
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.project_deletions (project_id, cleanup) VALUES ($1, '{}'::jsonb), ($2, '{}'::jsonb)`, deleted, live); err != nil {
		t.Fatal(err)
	}
	// Two rows the user hold on person 9001 keeps, one nothing keeps (it
	// stands for a row the deletion missed), and a live project's row.
	seedLedgerRow(t, pool, deleted, "exec-dp-1", "i-1", "approved", objectids.UserIDFromTestNumber(9001))
	seedLedgerRow(t, pool, deleted, "exec-dp-2", "i-1", "rejected", objectids.UserIDFromTestNumber(9001))
	seedLedgerRow(t, pool, deleted, "exec-dp-3", "i-1", "approved", objectids.UserIDFromTestNumber(9002))
	seedLedgerRow(t, pool, live, "exec-live", "i-1", "approved", objectids.UserIDFromTestNumber(9002))
	var hold int64
	if err := pool.QueryRow(ctx, `
INSERT INTO elitea_runtime.legal_holds (scope, user_id, reason, created_by) VALUES ('user', '00000000-0000-0000-0000-000000009001', 'case 9', '00000000-0000-0000-0000-000000000001') RETURNING id`).Scan(&hold); err != nil {
		t.Fatal(err)
	}

	purged, err := store.PurgeDeletedProjectApprovals(ctx, 100)
	if err != nil || purged != 1 {
		t.Fatalf("purge under the hold = %d, %v; want 1 (the unheld row)", purged, err)
	}
	if got := ledgerCount(t, pool, `project_id = $1`, deleted); got != 2 {
		t.Fatalf("held rows of the deleted project = %d, want 2", got)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.legal_holds SET released_at = now(), released_by = '00000000-0000-0000-0000-000000000001' WHERE id = $1`, hold); err != nil {
		t.Fatal(err)
	}
	if purged, err := store.PurgeDeletedProjectApprovals(ctx, 100); err != nil || purged != 2 {
		t.Fatalf("purge after the release = %d, %v; want 2", purged, err)
	}
	if got := ledgerCount(t, pool, `project_id = $1`, deleted); got != 0 {
		t.Fatalf("the deleted project kept %d ledger rows after the release", got)
	}
	if got := ledgerCount(t, pool, `project_id = $1`, live); got != 1 {
		t.Fatalf("a live project lost its ledger row (journal row but a project row): %d", got)
	}
}

// The person goes, the row stays: a deleted person's decisions read as
// erased, and the scorecard still counts a rejection by an erased person.
func TestEraseApprovalActorsKeepsTheRowsCounted(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	project, application := objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(4401)
	seedEgressExecution(t, pool, "exec-er-1", project, application)
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_lifecycle.agent_registry (tenant_project_id, application_id, risk_tier) VALUES ($1, $2, 'low')`, project, application); err != nil {
		t.Fatal(err)
	}
	seedLedgerRow(t, pool, project, "exec-er-1", "i-1", "rejected", objectids.UserIDFromTestNumber(7))
	seedLedgerRow(t, pool, project, "exec-er-1", "i-2", "approved", objectids.UserIDFromTestNumber(8))

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	erased, err := EraseApprovalActors(ctx, tx, []objectids.UserID{objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(12345)})
	if err != nil || erased != 1 {
		_ = tx.Rollback(ctx)
		t.Fatalf("erase = %d, %v; want 1", erased, err)
	}
	// The setting is cleared afterwards: another person's rows stay guarded
	// in the same transaction.
	if _, err := tx.Exec(ctx, `UPDATE elitea_runtime.approval_ledger SET actor_kind = 'erased', actor_user_id = NULL WHERE actor_user_id = '00000000-0000-0000-0000-000000000008'`); err == nil {
		_ = tx.Rollback(ctx)
		t.Fatal("the erasure setting outlived EraseApprovalActors")
	}
	_ = tx.Rollback(ctx)

	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EraseApprovalActors(ctx, tx, []objectids.UserID{objectids.UserIDFromTestNumber(7)}); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := ledgerCount(t, pool, `actor_user_id = 7`); got != 0 {
		t.Fatalf("%d ledger rows still hold the erased person", got)
	}
	if got := ledgerCount(t, pool, `actor_kind = 'erased' AND outcome = 'rejected'`); got != 1 {
		t.Fatalf("erased rejection rows = %d, want 1", got)
	}
	if got := ledgerCount(t, pool, `actor_user_id = '00000000-0000-0000-0000-000000000008' AND actor_kind = 'user'`); got != 1 {
		t.Fatalf("another person's row changed")
	}

	rows, err := pool.Query(ctx, scorecardPlatformSQL, time.Now().UTC(), guardrailoutcome.HitOutcomes())
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var p objectids.ProjectID
		var a objectids.ApplicationID
		var state string
		var runs, failed, capped, trips, rejections, hits int
		var spend float64
		var last *time.Time
		if err := rows.Scan(&p, &a, &state, &runs, &failed, &capped, &trips, &rejections, &hits, &spend, &last); err != nil {
			t.Fatal(err)
		}
		if p == project && a == application {
			found = true
			if rejections != 1 {
				t.Fatalf("scorecard rejections = %d, want 1 (an erased person's rejection still counts)", rejections)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("no scorecard row for agent %s", application)
	}
}

// A deleted project whose every row is still held never takes the place of
// one whose hold was released: with a bound of one project a pass, the
// released project is still purged (review of #3288).
func TestApprovalLedgerPurgeIsNotStarvedByFullyHeldProjects(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	store, err := ComposeRunSteps(pool)
	if err != nil {
		t.Fatal(err)
	}
	heldProject, releasedProject := objectids.ProjectIDFromTestNumber(7801), objectids.ProjectIDFromTestNumber(7802)
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.project_deletions (project_id, cleanup) VALUES ($1, '{}'::jsonb), ($2, '{}'::jsonb)`, heldProject, releasedProject); err != nil {
		t.Fatal(err)
	}
	seedLedgerRow(t, pool, heldProject, "exec-st-1", "i-1", "approved", objectids.UserIDFromTestNumber(9101))
	seedLedgerRow(t, pool, releasedProject, "exec-st-2", "i-1", "approved", objectids.UserIDFromTestNumber(9102))
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.legal_holds (scope, project_guid, reason, created_by) VALUES ('project', $1, 'case', '00000000-0000-0000-0000-000000000001')`, heldProject); err != nil {
		t.Fatal(err)
	}
	if purged, err := store.PurgeDeletedProjectApprovals(ctx, 1); err != nil || purged != 1 {
		t.Fatalf("purge with a bound of 1 = %d, %v; want the released project's row", purged, err)
	}
	if got := ledgerCount(t, pool, `project_id = $1`, releasedProject); got != 0 {
		t.Fatalf("the released project kept %d rows behind a fully held one", got)
	}
	if got := ledgerCount(t, pool, `project_id = $1`, heldProject); got != 1 {
		t.Fatalf("the held project lost its row")
	}
}

// A user hold on a deleted person defers their erasure (review of #3288):
// the account delete skips them, the trigger refuses it even under the
// setting, and the step_record pass erases them once the hold is released.
// One call erases several people.
func TestEraseApprovalActorsWaitsForAUserHold(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	store, err := ComposeRunSteps(pool)
	if err != nil {
		t.Fatal(err)
	}
	heldPerson, freeA, freeB := objectids.UserIDFromTestNumber(9201), objectids.UserIDFromTestNumber(9202), objectids.UserIDFromTestNumber(9203)
	for i, actor := range []objectids.UserID{heldPerson, freeA, freeB} {
		seedLedgerRow(t, pool, objectids.ProjectIDFromTestNumber(5), "exec-uh", "i-"+string(rune('a'+i)), "approved", actor)
	}
	var hold int64
	if err := pool.QueryRow(ctx, `
INSERT INTO elitea_runtime.legal_holds (scope, user_id, reason, created_by) VALUES ('user', $1, 'case', '00000000-0000-0000-0000-000000000001') RETURNING id`, heldPerson).Scan(&hold); err != nil {
		t.Fatal(err)
	}
	if err := inTx(ctx, pool,
		`SELECT set_config('elitea.approval_ledger_erasure', 'user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000009201', true)`,
		`UPDATE elitea_runtime.approval_ledger SET actor_kind = 'erased', actor_user_id = NULL WHERE actor_user_id = '00000000-0000-0000-0000-000000009201'`); err == nil {
		t.Fatal("the trigger erased a person a user hold names")
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	erased, err := EraseApprovalActors(ctx, tx, []objectids.UserID{heldPerson, freeA, freeB})
	if err != nil || erased != 2 {
		_ = tx.Rollback(ctx)
		t.Fatalf("erase = %d, %v; want the 2 people no hold names", erased, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := ledgerCount(t, pool, `actor_user_id = $1`, heldPerson); got != 1 {
		t.Fatalf("the held person's row was erased")
	}
	// The account is gone, the hold still names them: the pass waits. (This
	// fixture may not carry the accounts table; an empty one stands in.)
	if _, err := pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS public.auth_core__user (id integer PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if n, err := store.EraseReleasedApprovalActors(ctx, 100); err != nil || n != 0 {
		t.Fatalf("erase under the hold = %d, %v; want 0", n, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.legal_holds SET released_at = now(), released_by = '00000000-0000-0000-0000-000000000001' WHERE id = $1`, hold); err != nil {
		t.Fatal(err)
	}
	if n, err := store.EraseReleasedApprovalActors(ctx, 100); err != nil || n != 1 {
		t.Fatalf("erase after the release = %d, %v; want 1", n, err)
	}
	if got := ledgerCount(t, pool, `actor_user_id IS NOT NULL`); got != 0 {
		t.Fatalf("%d rows still hold a deleted person's id", got)
	}
}
