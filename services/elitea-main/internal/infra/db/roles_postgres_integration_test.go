package db_test

// The owner and app roles of issue 2965, against a real PostgreSQL.
//
// The test builds a database the way a two-role install does. A fresh owner
// role and app role are created, the owner owns the database, elitea-migrate's
// steps run as the owner with elitea.app_role set, and a project is then
// provisioned through the owner seam. Every assertion is made as the app role,
// on its own connection: what it can read and write, and the DDL it is
// refused.
//
// Runs when ELITEA_TEST_DATABASE_URL names a role that can CREATE ROLE and
// CREATE DATABASE (CI's postgres superuser); skips otherwise.

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/projectprovisioning"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The SQLSTATE of a refused privilege.
const insufficientPrivilege = "42501"

type twoRoleDatabase struct {
	admin              *pgxpool.Pool
	owner, app         *pgxpool.Pool
	ownerRole, appRole string
}

func newTwoRoleDatabase(t *testing.T) twoRoleDatabase {
	t.Helper()
	const environment = "ELITEA_TEST_DATABASE_URL"
	databaseURL := testpg.DSN(os.Getenv(environment))
	if databaseURL == "" {
		t.Skipf("set %s to run the database role integration test", environment)
	}
	// One limit for the whole set-up, long enough to build the template database:
	// the first test of a run does that, and a shorter limit would be used up by it.
	ctx, cancel := dbtest.BuildContext(context.Background())
	defer cancel()

	admin, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open admin pool: %v", err)
	}
	t.Cleanup(admin.Close)

	suffix := fmt.Sprintf("%d_%d", os.Getpid(), time.Now().UnixNano())
	name := "elitea_roles_" + suffix
	ownerRole, appRole := "elitea_owner_"+suffix, "elitea_app_"+suffix
	const password = "role-test-only"
	for _, statement := range []string{
		"CREATE ROLE " + pgx.Identifier{ownerRole}.Sanitize() + " LOGIN PASSWORD '" + password + "'",
		"CREATE ROLE " + pgx.Identifier{appRole}.Sanitize() + " LOGIN PASSWORD '" + password + "'",
	} {
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		_, _ = admin.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
		_, _ = admin.Exec(dropCtx, "DROP ROLE IF EXISTS "+pgx.Identifier{appRole}.Sanitize())
		_, _ = admin.Exec(dropCtx, "DROP ROLE IF EXISTS "+pgx.Identifier{ownerRole}.Sanitize())
	})
	// The converted catalogue, owned by the owner role: what elitea-migrate
	// leaves when it runs as that role.
	if err := dbtest.CreateOwnedBy(ctx, admin, name, ownerRole); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		// What dbInit does for a database it manages: the app role may
		// connect, and PUBLIC may not create in the database.
		"REVOKE ALL ON DATABASE " + pgx.Identifier{name}.Sanitize() + " FROM PUBLIC",
	} {
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	open := func(role string, appSetting string) *pgxpool.Pool {
		config, err := pgxpool.ParseConfig(databaseURL)
		if err != nil {
			t.Fatalf("parse %s: %v", environment, err)
		}
		config.ConnConfig.Database = name
		config.ConnConfig.User = role
		config.ConnConfig.Password = password
		config.MaxConns = 4
		migrate.WithAppRoleSetting(config, appSetting)
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			t.Fatalf("open %s pool: %v", role, err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	return twoRoleDatabase{
		admin:     admin,
		owner:     open(ownerRole, appRole),
		app:       open(appRole, ""),
		ownerRole: ownerRole,
		appRole:   appRole,
	}
}

// retireTheSwitchPartition ages the two rows that the conversion wrote to close the
// old audit chain and open the new one, and prunes the old chain to its end. The
// retention function prunes the old partition first and the new one only after
// that, so in a database that was converted a moment ago no row of the new chain
// can expire; a deployment gets there when the closing rows are older than its
// retention window. The tests of the retention sweep start from that state.
func retireTheSwitchPartition(t *testing.T, ctx context.Context, d twoRoleDatabase) {
	t.Helper()
	for _, statement := range []string{
		`ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only`,
		`UPDATE centry.audit_events SET timestamp = now() - interval '2000 days' WHERE action IN ('audit.chain.closed', 'audit.chain.opened')`,
		`ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`,
	} {
		if _, err := d.owner.Exec(ctx, statement); err != nil {
			t.Fatalf("age the closing rows of the audit chain: %s: %v", statement, err)
		}
	}
	for range 5 {
		var done bool
		if err := d.owner.QueryRow(ctx, `SELECT coalesce(bool_or(closed_to IS NOT NULL AND pruned_seq >= last_seq), false)
  FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = '0'`).Scan(&done); err != nil {
			t.Fatalf("read the old chain head: %v", err)
		}
		if done {
			return
		}
		if _, err := d.owner.Exec(ctx, `SELECT * FROM elitea_runtime.audit_events_retention_batch(now() - interval '1500 days', 100, NULL, NULL, NULL)`); err != nil {
			t.Fatalf("prune the old audit chain: %v", err)
		}
	}
	t.Fatal("the old audit chain was not pruned to its end in five batches")
}

// migrateAsOwner is the app grant of elitea-migrate on the converted catalogue:
// the legacy-era schema, the shared and the tenant histories are in the copy
// the database was made from, owned by the owner role.
func migrateAsOwner(t *testing.T, ctx context.Context, d twoRoleDatabase) {
	t.Helper()
	if _, err := migrate.GrantAppRole(ctx, d.owner, d.appRole); err != nil {
		t.Fatalf("grant app role: %v", err)
	}
}

func requireRefused(t *testing.T, ctx context.Context, pool *pgxpool.Pool, statement string) {
	t.Helper()
	_, err := pool.Exec(ctx, statement)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != insufficientPrivilege {
		t.Errorf("as the app role, %q: err = %v; want SQLSTATE %s (insufficient privilege)", statement, err, insufficientPrivilege)
	}
}

func requireAllowed(t *testing.T, ctx context.Context, pool *pgxpool.Pool, statement string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, statement, args...); err != nil {
		t.Errorf("as the app role, %q: %v", statement, err)
	}
}

func TestTheAppRoleHasDMLAndNoDDL(t *testing.T) {
	d := newTwoRoleDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	migrateAsOwner(t, ctx, d)

	t.Run("reads and writes a shared table", func(t *testing.T) {
		requireAllowed(t, ctx, d.app, `INSERT INTO centry.platform_config (section, key, value, updated_at) VALUES ('roles_test', 'k', '1'::jsonb, now() AT TIME ZONE 'UTC')`)
		requireAllowed(t, ctx, d.app, `UPDATE centry.platform_config SET value = '2'::jsonb WHERE section = 'roles_test'`)
		requireAllowed(t, ctx, d.app, `DELETE FROM centry.platform_config WHERE section = 'roles_test'`)
		// A serial column: the sequence grant is part of an INSERT.
		requireAllowed(t, ctx, d.app, `INSERT INTO centry.audit_events (event_type, action) VALUES ('admin_task', 'roles test')`)
		var count int
		if err := d.app.QueryRow(ctx, `SELECT count(*) FROM centry.audit_events WHERE action = 'roles test'`).Scan(&count); err != nil || count != 1 {
			t.Errorf("read back the audit row: count %d, err %v", count, err)
		}
	})

	t.Run("reads and writes a tenant table", func(t *testing.T) {
		requireAllowed(t, ctx, d.app, `INSERT INTO p_00000000000000000000000000000001.tags (name) VALUES ('roles-test')`)
		requireAllowed(t, ctx, d.app, `UPDATE p_00000000000000000000000000000001.tags SET data = '{}'::jsonb WHERE name = 'roles-test'`)
		requireAllowed(t, ctx, d.app, `DELETE FROM p_00000000000000000000000000000001.tags WHERE name = 'roles-test'`)
	})

	t.Run("cannot create a table", func(t *testing.T) {
		for _, schema := range []string{"public", "centry", "elitea_runtime", "p_00000000000000000000000000000001"} {
			requireRefused(t, ctx, d.app, "CREATE TABLE "+schema+".roles_test_table (id int)")
		}
		requireRefused(t, ctx, d.app, "CREATE SCHEMA roles_test_schema")
	})

	t.Run("cannot alter or drop an object", func(t *testing.T) {
		for _, statement := range []string{
			"ALTER TABLE centry.audit_events ADD COLUMN roles_test int",
			"ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only",
			"ALTER TABLE p_00000000000000000000000000000001.tags ADD COLUMN roles_test int",
			"DROP TABLE p_00000000000000000000000000000001.tags",
			"DROP TABLE centry.platform_config",
			"DROP SCHEMA p_00000000000000000000000000000001 CASCADE",
			"DROP FUNCTION create_tenant_schema(text)",
			"TRUNCATE centry.audit_events",
			"CREATE INDEX roles_test_index ON centry.platform_config (key)",
		} {
			requireRefused(t, ctx, d.app, statement)
		}
	})

	t.Run("cannot grant itself the owner rights", func(t *testing.T) {
		_, err := d.app.Exec(ctx, `SELECT elitea_runtime.grant_app_role($1)`, d.appRole)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != insufficientPrivilege {
			t.Errorf("the app role called grant_app_role: err = %v; want SQLSTATE %s", err, insufficientPrivilege)
		}
	})

	t.Run("reads the migration ledger and cannot write it", func(t *testing.T) {
		var head int64
		if err := d.app.QueryRow(ctx, `SELECT max(version) FROM elitea_runtime.schema_migrations WHERE target_kind = 'shared'`).Scan(&head); err != nil || head < 374 {
			t.Errorf("read the ledger head: %d, err %v", head, err)
		}
		for _, statement := range []string{
			"DELETE FROM elitea_runtime.schema_migrations WHERE target_kind = 'tenant'",
			"UPDATE elitea_runtime.schema_migrations SET name = name",
			"INSERT INTO elitea_runtime.schema_migrations (target_kind, target_id, version, name, checksum) " +
				"VALUES ('shared', 'shared', 999999, 'x', decode(repeat('00', 32), 'hex'))",
		} {
			requireRefused(t, ctx, d.app, statement)
		}
	})

	t.Run("owns nothing", func(t *testing.T) {
		var owned int
		if err := d.app.QueryRow(ctx, `
SELECT (SELECT count(*) FROM pg_class WHERE relowner = (SELECT oid FROM pg_roles WHERE rolname = $1))
     + (SELECT count(*) FROM pg_namespace WHERE nspowner = (SELECT oid FROM pg_roles WHERE rolname = $1))
     + (SELECT count(*) FROM pg_proc WHERE proowner = (SELECT oid FROM pg_roles WHERE rolname = $1))`,
			d.appRole).Scan(&owned); err != nil || owned != 0 {
			t.Errorf("the app role owns %d objects (err %v); want none", owned, err)
		}
	})
}

// TestATenantProvisionedAfterTheMigrationGrantsTheAppRole provisions a project
// with the app role as the main pool and the owner pool as the seam: the new
// p_<id> schema and its tables are created by the owner and reach the app
// role through the default privileges alone.
func TestATenantProvisionedAfterTheMigrationGrantsTheAppRole(t *testing.T) {
	d := newTwoRoleDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	migrateAsOwner(t, ctx, d)

	// The steps of the pipeline that run as the app role are not under test
	// here; the schema step is. It needs a committed project row.
	var projectID objectids.ProjectID
	if err := d.app.QueryRow(ctx, `
INSERT INTO centry.project (name, owner_id, create_success) VALUES ('roles test', '00000000-0000-0000-0000-000000000001', false) RETURNING id`).Scan(&projectID); err != nil {
		t.Fatalf("insert the project row as the app role: %v", err)
	}
	recorder := audit.NewPostgresRecorder(d.app, nil)
	t.Cleanup(func() { _ = recorder.Close(context.Background()) })
	provisioner := projectprovisioning.New(d.app, migrate.New(d.app, platformmigrations.Files), nil,
		projectprovisioning.WithTenantOwner(d.owner, migrate.New(d.owner, platformmigrations.Files), recorder))
	if !provisioner.HasTenantOwner() {
		t.Fatal("the provisioner has no owner seam")
	}
	if err := provisioner.ProvisionTenantSchema(ctx, projectID); err != nil {
		t.Fatalf("create the tenant schema through the owner seam: %v", err)
	}

	schema, err := tenantschema.Name(projectID.String())
	if err != nil {
		t.Fatalf("schema name: %v", err)
	}
	var owner string
	if err := d.app.QueryRow(ctx, `SELECT pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname = $1`, schema).Scan(&owner); err != nil || owner != d.ownerRole {
		t.Fatalf("schema %s is owned by %q (err %v); want the owner role %q", schema, owner, err, d.ownerRole)
	}
	requireAllowed(t, ctx, d.app, "INSERT INTO "+schema+".tags (name) VALUES ('fresh')")
	requireAllowed(t, ctx, d.app, "UPDATE "+schema+".tags SET data = '{}'::jsonb")
	requireAllowed(t, ctx, d.app, "INSERT INTO "+schema+".applications (name, owner_id, created_at, updated_at) VALUES ('agent', '"+projectID.String()+"', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')")
	requireAllowed(t, ctx, d.app, "DELETE FROM "+schema+".tags")
	requireRefused(t, ctx, d.app, "CREATE TABLE "+schema+".roles_test_table (id int)")
	requireRefused(t, ctx, d.app, "DROP TABLE "+schema+".tags")

	// The operations are audited, with the project and never the DSN.
	if err := recorder.Flush(ctx); err != nil {
		t.Fatalf("flush the audit recorder: %v", err)
	}
	var audited int
	if err := d.app.QueryRow(ctx, `
SELECT count(*) FROM centry.audit_events
 WHERE event_type = 'admin_task' AND entity_type = 'project' AND project_guid = $1
   AND action IN ('tenant_schema.create', 'tenant_schema.migrate') AND NOT is_error`, projectID).Scan(&audited); err != nil || audited != 2 {
		t.Errorf("owner operations audited: %d (err %v); want create and migrate", audited, err)
	}
	ownerURL := url.UserPassword(d.ownerRole, "role-test-only").String()
	var leaked int
	if err := d.app.QueryRow(ctx, `
SELECT count(*) FROM centry.audit_events WHERE strpos(coalesce(entity_name, '') || action, $1) > 0`, ownerURL).Scan(&leaked); err != nil || leaked != 0 {
		t.Errorf("an audit row holds the owner credentials: %d (err %v)", leaked, err)
	}

	// Without the seam the app role cannot provision: the DDL is refused.
	plain := projectprovisioning.New(d.app, migrate.New(d.app, platformmigrations.Files), nil)
	var second objectids.ProjectID
	if err := d.app.QueryRow(ctx, `
INSERT INTO centry.project (name, owner_id, create_success) VALUES ('roles test 2', '00000000-0000-0000-0000-000000000001', false) RETURNING id`).Scan(&second); err != nil {
		t.Fatalf("insert the second project row: %v", err)
	}
	if err := plain.ProvisionTenantSchema(ctx, second); err == nil {
		t.Error("the app role created a tenant schema without the owner seam")
	}

	// The drop goes through the seam too.
	if err := provisioner.DropTenantSchema(ctx, projectID); err != nil {
		t.Fatalf("drop the tenant schema through the owner seam: %v", err)
	}
	var exists bool
	if err := d.app.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)`, schema).Scan(&exists); err != nil || exists {
		t.Errorf("schema %s still exists after the drop (err %v)", schema, err)
	}
	var ledgerRows int
	if err := d.app.QueryRow(ctx, `
SELECT count(*) FROM elitea_runtime.schema_migrations WHERE target_kind = 'tenant' AND target_id = $1`,
		projectID.String()).Scan(&ledgerRows); err != nil || ledgerRows != 0 {
		t.Errorf("the tenant ledger of the dropped schema: %d rows (err %v); want none", ledgerRows, err)
	}
}

// TestGrantAppRoleRefusesAnUnsafeRole: the app role may not be a member of
// the owner, or it inherits every DDL right.
func TestGrantAppRoleRefusesAnUnsafeRole(t *testing.T) {
	d := newTwoRoleDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	migrateAsOwner(t, ctx, d)

	if _, err := migrate.GrantAppRole(ctx, d.owner, "elitea_role_that_does_not_exist"); err == nil {
		t.Error("granted a role that does not exist")
	}
	// A configured app role that is the migrating role is a misconfiguration:
	// the services would run with owner rights while the install says DML.
	if _, err := migrate.GrantAppRole(ctx, d.owner, d.ownerRole); !errors.Is(err, migrate.ErrAppRoleIsOwner) {
		t.Errorf("the owner as its own app role: err %v; want ErrAppRoleIsOwner", err)
	}
	if _, err := d.admin.Exec(ctx, "GRANT "+pgx.Identifier{d.ownerRole}.Sanitize()+" TO "+pgx.Identifier{d.appRole}.Sanitize()); err != nil {
		t.Fatalf("make the app role a member of the owner: %v", err)
	}
	if _, err := migrate.GrantAppRole(ctx, d.owner, d.appRole); err == nil {
		t.Error("granted an app role that is a member of the owner role")
	}
}
