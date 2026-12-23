package migrations_test

// Shared 0406 (issue 3820, ADR-0064 section 5): the plan store. The tables are
// there after the corpus, a second apply changes nothing, and the database
// itself refuses what the plan store's rules forbid: a plan in two states at
// once, a lease on a plan that is not applying, two open plans for one
// fingerprint, a receipt that says finished while it is not.

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

const adminPlansMigration = "shared/0406_admin_plans.sql"

func planRow(id, fingerprint, state, extra string) string {
	columns, values := "", ""
	switch state {
	case "ready", "pending_slots":
	case "applying":
		columns, values = ", lease_id, lease_until", ", gen_random_uuid(), now() + interval '1 minute'"
	default:
		columns, values = ", closed_at, outcome", ", now(), '"+state+"'"
	}
	return `INSERT INTO elitea_auth.admin_plans (id, person_id, client_id, token_id, credential_kind, tool, fingerprint, state, level,
	            steps, standing_hash, grant_hash, expires_at` + columns + `)
	        VALUES ('` + id + `', 1, 'c', '1', 'mcp', 't', '` + fingerprint + `', '` + state + `', 'none', '[{"index":0}]'::jsonb,
	            repeat('a', 64), repeat('b', 64), now() + interval '30 minutes'` + values + `)` + extra
}

func mustExec(t *testing.T, pool *pgxpool.Pool, sql string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func mustRefuse(t *testing.T, pool *pgxpool.Pool, why, sql, constraint string) {
	t.Helper()
	_, err := pool.Exec(context.Background(), sql)
	if err == nil || !strings.Contains(err.Error(), constraint) {
		t.Fatalf("%s: err = %v, want a refusal by %s", why, err, constraint)
	}
}

func TestAdminPlansMigration(t *testing.T) {
	pool := newMigratedPool(t)
	const id1, id2 = "pl_00000000000000000000000000000001", "pl_00000000000000000000000000000002"
	fp := strings.Repeat("a", 64)

	var tables int
	queryRow(t, pool, `SELECT count(*) FROM pg_tables WHERE schemaname = 'elitea_auth'
	                    AND tablename IN ('admin_plans', 'admin_plan_payloads', 'admin_plan_receipts')`, &tables)
	if tables != 3 {
		t.Fatalf("%d plan tables", tables)
	}

	mustExec(t, pool, planRow(id1, fp, "ready", ""))
	// One open plan for one fingerprint of one person and client.
	mustRefuse(t, pool, "a second open plan for the fingerprint", planRow(id2, fp, "ready", ""), "admin_plans_open_fingerprint_uq")
	// A closed plan does not hold the fingerprint.
	mustExec(t, pool, planRow(id2, fp, "applied", ""))
	// The id has the shape of one.
	mustRefuse(t, pool, "a bad id", strings.Replace(planRow(id1, strings.Repeat("c", 64), "ready", ""), id1, "pl_x", 1), "admin_plans_id_check")
	// A closed plan has the outcome of its state, and an open one has none.
	mustRefuse(t, pool, "a closed plan with no closing time",
		strings.Replace(planRow("pl_00000000000000000000000000000003", strings.Repeat("d", 64), "applied", ""), "now(), 'applied'", "NULL, 'applied'", 1),
		"admin_plans_closed_consistent")
	mustRefuse(t, pool, "an open plan that is closed",
		`UPDATE elitea_auth.admin_plans SET closed_at = now() WHERE id = '`+id1+`'`, "admin_plans_closed_consistent")
	// A lease belongs to an applying plan only, and is a pair.
	mustRefuse(t, pool, "a lease on a ready plan",
		`UPDATE elitea_auth.admin_plans SET lease_id = gen_random_uuid(), lease_until = now() WHERE id = '`+id1+`'`, "admin_plans_lease_only_while_applying")
	mustRefuse(t, pool, "half a lease",
		`UPDATE elitea_auth.admin_plans SET state = 'applying', lease_id = gen_random_uuid() WHERE id = '`+id1+`'`, "admin_plans_lease_pair")
	// A plan expires after it was made.
	mustRefuse(t, pool, "an expiry in the past of the creation",
		`UPDATE elitea_auth.admin_plans SET expires_at = created_at WHERE id = '`+id1+`'`, "admin_plans_expiry_after_creation")

	// A payload and its receipts go with the plan.
	mustExec(t, pool, `INSERT INTO elitea_auth.admin_plan_payloads (plan_id, steps, diff) VALUES ('`+id1+`', '[]'::jsonb, '[]'::jsonb)`)
	mustExec(t, pool, `INSERT INTO elitea_auth.admin_plan_receipts (plan_id, step_index, status, lease_id) VALUES ('`+id1+`', 0, 'started', gen_random_uuid())`)
	// One receipt for a step.
	mustRefuse(t, pool, "a second receipt for a step",
		`INSERT INTO elitea_auth.admin_plan_receipts (plan_id, step_index, status, lease_id) VALUES ('`+id1+`', 0, 'started', gen_random_uuid())`,
		"admin_plan_receipts_pkey")
	// A receipt is finished exactly when it is not `started`.
	mustRefuse(t, pool, "a started receipt that is finished",
		`UPDATE elitea_auth.admin_plan_receipts SET finished_at = now() WHERE plan_id = '`+id1+`'`, "admin_plan_receipts")
	mustRefuse(t, pool, "a committed receipt that is not finished",
		`UPDATE elitea_auth.admin_plan_receipts SET status = 'committed' WHERE plan_id = '`+id1+`'`, "admin_plan_receipts")
	mustExec(t, pool, `DELETE FROM elitea_auth.admin_plans WHERE id = '`+id1+`'`)
	var left int
	queryRow(t, pool, `SELECT (SELECT count(*) FROM elitea_auth.admin_plan_payloads) + (SELECT count(*) FROM elitea_auth.admin_plan_receipts)`, &left)
	if left != 0 {
		t.Fatalf("%d payload or receipt rows outlived their plan", left)
	}

	// The audit rows that name a plan are found by an index.
	var indexed bool
	queryRow(t, pool, `SELECT EXISTS (SELECT 1 FROM pg_indexes WHERE schemaname = 'centry' AND indexname = 'audit_events_plan_id_idx')`, &indexed)
	if !indexed {
		t.Fatal("no index on audit_events.plan_id")
	}

	// A second apply changes nothing.
	execMigrationFile(t, pool, adminPlansMigration)
	var count int
	queryRow(t, pool, `SELECT count(*) FROM elitea_auth.admin_plans`, &count)
	if count != 1 {
		t.Fatalf("the second apply changed the rows: %d", count)
	}
}
