package db_test

// The scheduler role of issue 3579 (shared 0389), against a real PostgreSQL
// with all three roles: the owner, the app role and elitea-scheduler's role.
//
// The acceptance of the issue: the app role can neither shorten the effective
// audit retention nor run the sweep. It cannot call the retention batch; it
// cannot save, change or remove the platform admin_audit retention row (the
// row the batch and the scheduler read); it cannot erase a living person's
// email. The scheduler role runs the sweep, inside the saved window. A later
// grant_app_role run does not hand the sweep back; forget_scheduler_role does.
//
// Runs when ELITEA_TEST_DATABASE_URL names a role that can CREATE ROLE and
// CREATE DATABASE; skips otherwise (newTwoRoleDatabase).

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/retention"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

const retentionBatchStatement = `SELECT deleted, lost FROM elitea_runtime.audit_events_retention_batch($1, 100, NULL, NULL, NULL)`

func requireSQLState(t *testing.T, who string, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Errorf("%s: err = %v; want SQLSTATE %s", who, err, code)
	}
}

func canRunSweep(t *testing.T, ctx context.Context, pool *pgxpool.Pool, role string) bool {
	t.Helper()
	var allowed bool
	if err := pool.QueryRow(ctx, `
SELECT has_function_privilege($1,
         'elitea_runtime.audit_events_retention_batch(timestamptz,integer,bigint,bigint,timestamptz)', 'EXECUTE')`,
		role).Scan(&allowed); err != nil {
		t.Fatal(err)
	}
	return allowed
}

// newSchedulerRole creates a scheduler login role on d's database and grants
// it as elitea-migrate does. It returns the role and a pool connected as it.
func newSchedulerRole(t *testing.T, ctx context.Context, d twoRoleDatabase) (string, *pgxpool.Pool) {
	t.Helper()
	database := currentDatabase(t, ctx, d.owner)
	role := "elitea_sched_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	// Opened before the role, so it is still open when the role's cleanup runs.
	platformAdmin := adminOn(t, ctx, database)
	createLoginRole(t, ctx, d.admin, role, platformAdmin)
	if _, err := migrate.GrantSchedulerRole(ctx, d.owner, role, d.appRole, ""); err != nil {
		t.Fatalf("grant the scheduler role: %v", err)
	}
	pool, err := openAs(t, ctx, database, role)
	if err != nil {
		t.Fatalf("connect as the scheduler role: %v", err)
	}
	return role, pool
}

func TestTheAppRoleCannotShortenAuditRetentionOrRunTheSweep(t *testing.T) {
	d := newTwoRoleDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	migrateAsOwner(t, ctx, d)
	retireTheSwitchPartition(t, ctx, d)

	if !canRunSweep(t, ctx, d.owner, d.appRole) {
		t.Fatal("before a scheduler role is granted the app role should run the sweep (0381)")
	}
	schedulerRole, scheduler := newSchedulerRole(t, ctx, d)

	now := time.Now().UTC()
	old := insertAuditAsApp(t, ctx, d, now.Add(-400*24*time.Hour), "four hundred days old", nil, nil)
	mid := insertAuditAsApp(t, ctx, d, now.Add(-100*24*time.Hour), "a hundred days old", nil, nil)

	// The administrator's saved window: a year.
	if _, err := d.owner.Exec(ctx, `
INSERT INTO elitea_runtime.retention_policy (data_class, scope, max_age_days, updated_by)
VALUES ('admin_audit', 'platform', 365, '00000000-0000-0000-0000-000000000001')
ON CONFLICT (data_class) WHERE scope = 'platform' DO UPDATE SET max_age_days = 365, updated_by = '00000000-0000-0000-0000-000000000001'`); err != nil {
		t.Fatalf("save the policy as the owner: %v", err)
	}

	t.Run("the app role cannot run the sweep", func(t *testing.T) {
		_, err := d.app.Exec(ctx, retentionBatchStatement, now.Add(-30*24*time.Hour))
		requireSQLState(t, "the retention batch as the app role", err, insufficientPrivilege)
		if canRunSweep(t, ctx, d.owner, d.appRole) {
			t.Error("the app role still has EXECUTE on the retention batch")
		}
	})

	t.Run("the app role cannot change the saved admin_audit window", func(t *testing.T) {
		for name, statement := range map[string]string{
			"shorten": `UPDATE elitea_runtime.retention_policy SET max_age_days = 7
			             WHERE scope = 'platform' AND data_class = 'admin_audit'`,
			"unsave": `UPDATE elitea_runtime.retention_policy SET updated_by = NULL
			            WHERE scope = 'platform' AND data_class = 'admin_audit'`,
			"remove": `DELETE FROM elitea_runtime.retention_policy
			            WHERE scope = 'platform' AND data_class = 'admin_audit'`,
			"upsert": `INSERT INTO elitea_runtime.retention_policy (data_class, scope, max_age_days, updated_by)
			            VALUES ('admin_audit', 'platform', 7, '00000000-0000-0000-0000-000000000001')
			            ON CONFLICT (data_class) WHERE scope = 'platform' DO UPDATE SET max_age_days = 7`,
		} {
			_, err := d.app.Exec(ctx, statement)
			requireSQLState(t, "app role, "+name, err, insufficientPrivilege)
			_, err = scheduler.Exec(ctx, statement)
			requireSQLState(t, "scheduler role, "+name, err, insufficientPrivilege)
		}
		var maxDays int
		if err := d.owner.QueryRow(ctx, `SELECT max_age_days FROM elitea_runtime.retention_policy
			WHERE scope = 'platform' AND data_class = 'admin_audit'`).Scan(&maxDays); err != nil || maxDays != 365 {
			t.Fatalf("the saved window: %d (err %v); want 365", maxDays, err)
		}
		// Every other row stays the app role's to write.
		requireAllowed(t, ctx, d.app, `
INSERT INTO elitea_runtime.retention_policy (data_class, scope, max_age_days, updated_by)
VALUES ('conversation', 'platform', 90, '00000000-0000-0000-0000-000000000001')
ON CONFLICT (data_class) WHERE scope = 'platform' DO UPDATE SET max_age_days = 90`)
	})

	t.Run("the scheduler role sweeps inside the saved window only", func(t *testing.T) {
		_, err := scheduler.Exec(ctx, retentionBatchStatement, now.Add(-30*24*time.Hour))
		requireSQLState(t, "a 30-day cutoff under the saved 365-day window", err, "22023")
		var deleted, lost int64
		if err := scheduler.QueryRow(ctx, retentionBatchStatement, now.Add(-365*24*time.Hour)).Scan(&deleted, &lost); err != nil {
			t.Fatalf("the retention batch as the scheduler role: %v", err)
		}
		var left []int64
		rows, err := d.app.Query(ctx, `SELECT id FROM centry.audit_events WHERE id = ANY ($1) ORDER BY id`, []int64{old, mid})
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
		if len(left) != 1 || left[0] != mid {
			t.Fatalf("rows left %v (deleted %d); want only the hundred-day-old row %d", left, deleted, mid)
		}
		// The scheduler role is append-only like the app role.
		requireRefused(t, ctx, scheduler, "DELETE FROM centry.audit_events")
	})

	t.Run("elitea-main saves the admin_audit row on the owner pool", func(t *testing.T) {
		maxDays := 400
		policy := retention.Policy{Class: retention.ClassAdminAudit, MaxAgeDays: &maxDays}
		_, err := repos.NewRetentionPolicyRepo(d.app).SetPlatformPolicy(ctx, policy, objectids.UserIDFromTestNumber(1), nil)
		var apiErr *apierr.APIError
		if !errors.As(err, &apiErr) || apiErr.Code != "conflict" {
			t.Errorf("save on the app pool alone: err = %v; want the owner-only conflict", err)
		}
		saved, err := repos.NewRetentionPolicyRepo(d.app).WithAuditPolicyOwner(d.owner).SetPlatformPolicy(ctx, policy, objectids.UserIDFromTestNumber(1), nil)
		if err != nil || saved.MaxAgeDays == nil || *saved.MaxAgeDays != 400 {
			t.Fatalf("save on the owner pool: %+v, %v; want 400 days", saved, err)
		}
	})

	t.Run("a later grant_app_role run does not hand the sweep back", func(t *testing.T) {
		if _, err := migrate.GrantAppRole(ctx, d.owner, d.appRole); err != nil {
			t.Fatal(err)
		}
		if _, err := migrate.GrantSchedulerRole(ctx, d.owner, schedulerRole, d.appRole, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := migrate.GrantAppRole(ctx, d.owner, d.appRole); err != nil {
			t.Fatal(err)
		}
		if canRunSweep(t, ctx, d.owner, d.appRole) || !canRunSweep(t, ctx, d.owner, schedulerRole) {
			t.Fatal("after repeated grants the sweep is not the scheduler role's alone")
		}
		if recorded, err := migrate.RecordedSchedulerRole(ctx, d.owner); err != nil || recorded != schedulerRole {
			t.Fatalf("recorded scheduler role %q, %v; want %q", recorded, err, schedulerRole)
		}
		// The app role cannot replace the record or call the grant.
		requireRefused(t, ctx, d.app, "SELECT elitea_runtime.grant_scheduler_role('"+d.appRole+"', NULL)")
		requireRefused(t, ctx, d.app, "SELECT elitea_runtime.forget_scheduler_role()")
		requireRefused(t, ctx, d.app, `CREATE OR REPLACE FUNCTION elitea_runtime.scheduler_role() RETURNS name
			LANGUAGE sql AS $$ SELECT NULL::name $$`)
	})

	t.Run("forget_scheduler_role hands the sweep back on the next grant", func(t *testing.T) {
		if _, err := d.owner.Exec(ctx, `SELECT elitea_runtime.forget_scheduler_role()`); err != nil {
			t.Fatal(err)
		}
		if _, err := migrate.GrantAppRole(ctx, d.owner, d.appRole); err != nil {
			t.Fatal(err)
		}
		if !canRunSweep(t, ctx, d.owner, d.appRole) {
			t.Fatal("after forget_scheduler_role and a grant the app role cannot run the sweep")
		}
		// Granted again for the cleanup's sake: the next test starts fresh.
		if _, err := migrate.GrantSchedulerRole(ctx, d.owner, schedulerRole, d.appRole, ""); err != nil {
			t.Fatal(err)
		}
	})
}

func TestGrantSchedulerRoleRefusesTheAppRoleInTheDatabase(t *testing.T) {
	d := newTwoRoleDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	migrateAsOwner(t, ctx, d)
	_, err := d.owner.Exec(ctx, `SELECT elitea_runtime.grant_scheduler_role($1, $1)`, d.appRole)
	requireSQLState(t, "the app role as the scheduler role", err, "22023")
	_, err = d.owner.Exec(ctx, `SELECT elitea_runtime.grant_scheduler_role($1, $2)`, d.ownerRole, d.appRole)
	requireSQLState(t, "the owner as the scheduler role", err, "22023")
	if _, err := migrate.GrantSchedulerRole(ctx, d.owner, d.ownerRole, d.appRole, ""); !errors.Is(err, migrate.ErrSchedulerRoleIsOwner) {
		t.Errorf("GrantSchedulerRole(owner): %v; want ErrSchedulerRoleIsOwner", err)
	}
}

// TestTheErasureRunsOnlyForADeletedAccount: the app role cannot null a living
// person's email through the erasure functions; after the account delete, in
// the same transaction, it can.
func TestTheErasureRunsOnlyForADeletedAccount(t *testing.T) {
	d := newTwoRoleDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	migrateAsOwner(t, ctx, d)

	email := "living-person@example.test"
	var userID objectids.UserID
	if err := d.app.QueryRow(ctx, `INSERT INTO public.auth_core__user (email, name) VALUES ($1, $1) RETURNING id`,
		email).Scan(&userID); err != nil {
		t.Fatalf("create the account: %v", err)
	}
	row := insertAuditAsApp(t, ctx, d, time.Now().UTC().Add(-time.Hour), "the person's action", &userID, &email)

	erase := func(deleteFirst bool, call func(tx audit.ErasureDB) error) error {
		tx, err := d.app.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if deleteFirst {
			if _, err := tx.Exec(ctx, `DELETE FROM public.auth_core__user WHERE id = $1`, userID); err != nil {
				t.Fatal(err)
			}
		}
		if err := call(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}

	err := erase(false, func(tx audit.ErasureDB) error {
		_, err := audit.ErasePerson(ctx, tx, userID, email)
		return err
	})
	requireSQLState(t, "erase_person of a living account", err, "55006")
	err = erase(false, func(tx audit.ErasureDB) error {
		_, err := audit.ErasePeople(ctx, tx, []audit.Person{{UserID: userID, Email: email}})
		return err
	})
	requireSQLState(t, "erase_people with a living account", err, "55006")
	// A made-up deleted id with the living person's address: the address is
	// a living account's, so it is not matched (0345), and nothing changes.
	if err := erase(false, func(tx audit.ErasureDB) error {
		_, err := audit.ErasePerson(ctx, tx, objectids.UserIDFromTestNumber(987651), email)
		return err
	}); err != nil {
		t.Fatalf("erase another id with the living address: %v", err)
	}
	var stored *string
	if err := d.app.QueryRow(ctx, `SELECT user_email FROM centry.audit_events WHERE id = $1`, row).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == nil || *stored != email {
		t.Fatalf("the living person's email on their row: %v; want it kept", stored)
	}

	// Delete, erase and put the account back in one transaction: the insert
	// of a deleted id is refused, so the whole transaction rolls back and
	// the living person keeps their email.
	err = erase(true, func(tx audit.ErasureDB) error {
		if _, err := audit.ErasePerson(ctx, tx, userID, email); err != nil {
			return err
		}
		var back objectids.UserID
		return tx.QueryRow(ctx, `INSERT INTO public.auth_core__user (id, email, name) VALUES ($1, $2, $2) RETURNING id`,
			userID, email).Scan(&back)
	})
	requireSQLState(t, "the account inserted again with its id", err, insufficientPrivilege)
	if err := d.app.QueryRow(ctx, `SELECT user_email FROM centry.audit_events WHERE id = $1`, row).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == nil || *stored != email {
		t.Fatalf("after the refused delete-erase-insert the email is %v; want it kept", stored)
	}
	requireRefused(t, ctx, d.app, "DELETE FROM elitea_runtime.audit_deleted_account_guids")
	requireRefused(t, ctx, d.app, "INSERT INTO elitea_runtime.audit_deleted_account_guids (user_guid) VALUES ('00000000-0000-0000-0000-000000424242')")

	if err := erase(true, func(tx audit.ErasureDB) error {
		_, err := audit.ErasePerson(ctx, tx, userID, email)
		return err
	}); err != nil {
		t.Fatalf("erase after the account delete: %v", err)
	}
	if err := d.app.QueryRow(ctx, `SELECT user_email FROM centry.audit_events WHERE id = $1`, row).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != nil {
		t.Fatalf("after the delete the email is still %q; want NULL", *stored)
	}
	// The deleted id does not come back, by insert or by renumbering another
	// account.
	_, err = d.app.Exec(ctx, `INSERT INTO public.auth_core__user (id, email, name) VALUES ($1, 'x@example.test', 'x')`, userID)
	requireSQLState(t, "an insert with the deleted id", err, insufficientPrivilege)
	var other objectids.UserID
	if err := d.app.QueryRow(ctx, `INSERT INTO public.auth_core__user (email, name) VALUES ('other@example.test', 'other') RETURNING id`).Scan(&other); err != nil {
		t.Fatalf("create another account: %v", err)
	}
	_, err = d.app.Exec(ctx, `UPDATE public.auth_core__user SET id = $1 WHERE id = $2`, userID, other)
	requireSQLState(t, "a renumbering to the deleted id", err, insufficientPrivilege)
}
