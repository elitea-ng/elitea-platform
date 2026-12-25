package db_test

// The audit tables are append-only for the app role (issue 3486, shared
// 0381), against a real PostgreSQL with two roles. The app role inserts and
// reads audit rows, and the chain trigger still links them; it cannot
// update, delete or truncate them, or write the chain tables; the erasure
// and the retention sweep still work through the owner's functions; and a
// later grant_app_role run does not grant the rights again.
//
// Runs when ELITEA_TEST_DATABASE_URL names a role that can CREATE ROLE and
// CREATE DATABASE; skips otherwise (newTwoRoleDatabase).

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
)

func insertAuditAsApp(t *testing.T, ctx context.Context, d twoRoleDatabase, at time.Time, action string, userID *objectids.UserID, email *string) int64 {
	t.Helper()
	var id int64
	if err := d.app.QueryRow(ctx, `
INSERT INTO centry.audit_events (timestamp, event_type, action, user_guid, user_email)
VALUES ($1, 'admin_task', $2, $3, $4) RETURNING id`, at, action, userID, email).Scan(&id); err != nil {
		t.Fatalf("insert audit row %q as the app role: %v", action, err)
	}
	return id
}

func requireAppendOnly(t *testing.T, ctx context.Context, d twoRoleDatabase) {
	t.Helper()
	for _, statement := range []string{
		"UPDATE centry.audit_events SET action = action",
		"DELETE FROM centry.audit_events",
		"TRUNCATE centry.audit_events",
		"DELETE FROM elitea_runtime.audit_events_chain",
		"UPDATE elitea_runtime.audit_events_chain_heads SET pruned_seq = pruned_seq",
		"INSERT INTO elitea_runtime.audit_events_chain_heads (partition_key) VALUES ('7')",
		"DELETE FROM elitea_runtime.audit_events_chain_forms",
		"DELETE FROM elitea_runtime.audit_events_chain_erasures",
		"DELETE FROM elitea_runtime.audit_events_erasure_pending",
		"INSERT INTO elitea_runtime.audit_events_erasure_pending (user_id) VALUES (42)",
		"INSERT INTO elitea_runtime.audit_events_erasure_pending_guid (user_guid) VALUES ('00000000-0000-0000-0000-000000000042')",
	} {
		requireRefused(t, ctx, d.app, statement)
	}
}

func TestTheAuditTablesAreAppendOnlyForTheAppRole(t *testing.T) {
	d := newTwoRoleDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	migrateAsOwner(t, ctx, d)
	retireTheSwitchPartition(t, ctx, d)

	now := time.Now().UTC()
	old := now.Add(-400 * 24 * time.Hour)
	userID := objectids.UserIDFromTestNumber(777001)
	email := "erased-person@example.test"

	// Inserted and read as the app role; the chain trigger, which now runs
	// as the owner, still links every row.
	expired := []int64{
		insertAuditAsApp(t, ctx, d, old, "expired one", nil, nil),
		insertAuditAsApp(t, ctx, d, old.Add(time.Minute), "expired two", &userID, &email),
	}
	kept := insertAuditAsApp(t, ctx, d, now.Add(-time.Hour), "recent", &userID, &email)
	var linked int
	if err := d.app.QueryRow(ctx, `
SELECT count(*) FROM elitea_runtime.audit_events_chain WHERE audit_id = ANY ($1)`,
		append(expired, kept)).Scan(&linked); err != nil || linked != 3 {
		t.Fatalf("chain links of the app role's rows: %d (err %v); want 3", linked, err)
	}

	t.Run("cannot change or remove an audit row directly", func(t *testing.T) {
		requireAppendOnly(t, ctx, d)
	})

	t.Run("cannot call the owner functions it was not granted", func(t *testing.T) {
		for _, statement := range []string{
			"SELECT elitea_runtime.audit_events_erase_rows(ARRAY['00000000-0000-0000-0000-000000000001'::uuid], ARRAY['x@example.test'])",
			"SELECT elitea_runtime.audit_tables_append_only('" + d.appRole + "')",
			"SELECT elitea_runtime.grant_app_role_dml('" + d.appRole + "')",
		} {
			requireRefused(t, ctx, d.app, statement)
		}
	})

	t.Run("the erasure works through the function", func(t *testing.T) {
		tx, err := d.app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		erased, err := audit.ErasePerson(ctx, tx, userID, email)
		if err != nil {
			t.Fatalf("erase the person as the app role: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if erased.Rows != 2 || erased.Deferred {
			t.Fatalf("erasure = %+v; want 2 rows, not deferred", erased)
		}
		var left int
		if err := d.app.QueryRow(ctx, `SELECT count(*) FROM centry.audit_events WHERE user_email = $1`, email).Scan(&left); err != nil || left != 0 {
			t.Fatalf("rows that still hold the email: %d (err %v)", left, err)
		}
	})

	t.Run("the retention sweep works through the function", func(t *testing.T) {
		var deleted, lost int64
		if err := d.app.QueryRow(ctx, `
SELECT deleted, lost FROM elitea_runtime.audit_events_retention_batch($1, 100, NULL, NULL, NULL)`,
			now.Add(-30*24*time.Hour)).Scan(&deleted, &lost); err != nil {
			t.Fatalf("retention batch as the app role: %v", err)
		}
		if deleted < 2 || lost != 0 {
			t.Fatalf("retention batch: deleted %d, lost %d; want the expired rows, no loss", deleted, lost)
		}
		var remaining int
		if err := d.app.QueryRow(ctx, `SELECT count(*) FROM centry.audit_events WHERE id = ANY ($1)`, expired).Scan(&remaining); err != nil || remaining != 0 {
			t.Fatalf("expired rows left: %d (err %v)", remaining, err)
		}
		if err := d.app.QueryRow(ctx, `SELECT count(*) FROM centry.audit_events WHERE id = $1`, kept).Scan(&remaining); err != nil || remaining != 1 {
			t.Fatalf("the recent row: %d (err %v); want kept", remaining, err)
		}
		tx, err := d.app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		report, err := audit.VerifyChain(ctx, tx, 0, 0)
		if err != nil || report.Break != nil || report.PrunedThrough == 0 {
			t.Fatalf("the chain after the sweep: %+v (err %v); want it to verify from a moved anchor", report, err)
		}
	})

	t.Run("a later grant_app_role run does not grant the rights again", func(t *testing.T) {
		if _, err := migrate.GrantAppRole(ctx, d.owner, d.appRole); err != nil {
			t.Fatalf("grant the app role again: %v", err)
		}
		requireAppendOnly(t, ctx, d)
		var update, del, insert bool
		if err := d.app.QueryRow(ctx, `
SELECT has_table_privilege($1, 'centry.audit_events', 'UPDATE'),
       has_table_privilege($1, 'centry.audit_events', 'DELETE'),
       has_table_privilege($1, 'centry.audit_events', 'INSERT')`, d.appRole).Scan(&update, &del, &insert); err != nil {
			t.Fatal(err)
		}
		if update || del || !insert {
			t.Fatalf("after a second grant: UPDATE %v DELETE %v INSERT %v; want false, false, true", update, del, insert)
		}
	})
}

// TestTheRetentionFunctionRefusesACutoffInsideTheFloor: a caller with
// EXECUTE cannot delete the last week of the trail.
func TestTheRetentionFunctionRefusesACutoffInsideTheFloor(t *testing.T) {
	d := newTwoRoleDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	migrateAsOwner(t, ctx, d)

	recent := insertAuditAsApp(t, ctx, d, time.Now().UTC().Add(-2*24*time.Hour), "two days old", nil, nil)
	for name, args := range map[string][]any{
		"a cutoff inside the floor":     {time.Now().UTC().Add(-24 * time.Hour), 100, nil, nil, nil},
		"a grace end inside the cutoff": {time.Now().UTC().Add(-30 * 24 * time.Hour), 100, int64(1), int64(1), time.Now().UTC().Add(-30 * 24 * time.Hour)},
		"a half export hold":            {time.Now().UTC().Add(-30 * 24 * time.Hour), 100, int64(1), nil, nil},
		"a batch size of zero":          {time.Now().UTC().Add(-30 * 24 * time.Hour), 0, nil, nil, nil},
	} {
		_, err := d.app.Exec(ctx, `SELECT elitea_runtime.audit_events_retention_batch($1, $2, $3, $4, $5)`, args...)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "22023" {
			t.Errorf("%s: err = %v; want SQLSTATE 22023", name, err)
		}
	}
	var remaining int
	if err := d.app.QueryRow(ctx, `SELECT count(*) FROM centry.audit_events WHERE id = $1`, recent).Scan(&remaining); err != nil || remaining != 1 {
		t.Fatalf("the two-day-old row: %d (err %v); want kept", remaining, err)
	}
}

// TestTheRetentionFunctionKeepsRowsNoSinkReceived: the function reads the
// export hold itself. A caller that passes no hold still cannot delete an
// expired row the slowest enabled sink has not received.
func TestTheRetentionFunctionKeepsRowsNoSinkReceived(t *testing.T) {
	d := newTwoRoleDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	migrateAsOwner(t, ctx, d)
	retireTheSwitchPartition(t, ctx, d)

	old := time.Now().UTC().Add(-400 * 24 * time.Hour)
	delivered := insertAuditAsApp(t, ctx, d, old, "expired, delivered", nil, nil)
	pending := insertAuditAsApp(t, ctx, d, old.Add(time.Minute), "expired, not delivered", nil, nil)
	if _, err := d.owner.Exec(ctx, `
WITH k AS (
    INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin) VALUES ('roles_hold', 'webhook', 'operator')
    RETURNING id
)
INSERT INTO elitea_runtime.audit_export_cursors (stream, sink_id, last_txid, last_id)
SELECT 'admin_audit', k.id, e.export_txid, e.id FROM k, centry.audit_events AS e WHERE e.id = $1`, delivered); err != nil {
		t.Fatalf("record the sink's position: %v", err)
	}

	var deleted, lost int64
	if err := d.app.QueryRow(ctx, `
SELECT deleted, lost FROM elitea_runtime.audit_events_retention_batch($1, 100, NULL, NULL, NULL)`,
		time.Now().UTC().Add(-30*24*time.Hour)).Scan(&deleted, &lost); err != nil {
		t.Fatalf("retention batch with no hold: %v", err)
	}
	var left []int64
	rows, err := d.app.Query(ctx, `SELECT id FROM centry.audit_events WHERE id = ANY ($1) ORDER BY id`, []int64{delivered, pending})
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		left = append(left, id)
	}
	rows.Close()
	if len(left) != 1 || left[0] != pending {
		t.Fatalf("surviving rows %v (deleted %d); want only the undelivered row %d", left, deleted, pending)
	}
}

// TestTheRetentionFunctionFollowsTheSavedPolicy: with an administrator's saved
// policy for admin_audit, a cutoff newer than its maximum age is refused, and
// keep forever deletes nothing, whatever the caller passes.
func TestTheRetentionFunctionFollowsTheSavedPolicy(t *testing.T) {
	d := newTwoRoleDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	migrateAsOwner(t, ctx, d)
	retireTheSwitchPartition(t, ctx, d)

	row := insertAuditAsApp(t, ctx, d, time.Now().UTC().Add(-100*24*time.Hour), "a hundred days old", nil, nil)
	save := func(maxDays any) {
		t.Helper()
		if _, err := d.owner.Exec(ctx, `
INSERT INTO elitea_runtime.retention_policy (data_class, scope, max_age_days, updated_by)
VALUES ('admin_audit', 'platform', $1, '00000000-0000-0000-0000-000000000001')
ON CONFLICT (data_class) WHERE scope = 'platform' DO UPDATE SET max_age_days = EXCLUDED.max_age_days, updated_by = '00000000-0000-0000-0000-000000000001'`, maxDays); err != nil {
			t.Fatalf("save the policy: %v", err)
		}
	}
	batch := func(cutoffDays int) (int64, error) {
		var deleted, lost int64
		err := d.app.QueryRow(ctx, `SELECT deleted, lost FROM elitea_runtime.audit_events_retention_batch($1, 100, NULL, NULL, NULL)`,
			time.Now().UTC().Add(-time.Duration(cutoffDays)*24*time.Hour)).Scan(&deleted, &lost)
		return deleted, err
	}

	save(365)
	if _, err := batch(30); err == nil {
		t.Error("a 30-day cutoff under a saved 365-day window was accepted")
	} else if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != "22023" {
		t.Errorf("a 30-day cutoff: err = %v; want SQLSTATE 22023", err)
	}

	save(nil)
	if deleted, err := batch(30); err != nil || deleted != 0 {
		t.Errorf("keep forever: deleted %d, err %v; want nothing deleted", deleted, err)
	}

	save(90)
	// The row, and the opening event of the new chain, which the switch wrote and
	// retireTheSwitchPartition aged.
	if deleted, err := batch(90); err != nil || deleted != 2 {
		t.Errorf("a 90-day cutoff under a 90-day window: deleted %d, err %v; want the row %d and the opening event", deleted, err, row)
	}
}
