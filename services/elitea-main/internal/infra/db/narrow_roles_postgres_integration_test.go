package db_test

// The narrow roles of issue 2966, against a real PostgreSQL: the LLM
// gateway's role on the platform database (shared 0377) and the worker's
// role on the agent-state database (agentstate 0018).
//
// The platform database is built as a two-role install does
// (newTwoRoleDatabase, roles_postgres_integration_test.go). A gateway role and
// a worker role are created beside the app role, and the platform database
// gets what dbInit does for it: REVOKE CONNECT FROM PUBLIC. Every assertion is
// made on the narrow role's own connection.
//
// Runs when ELITEA_TEST_DATABASE_URL names a role that can CREATE ROLE and
// CREATE DATABASE (CI's postgres superuser); skips otherwise.

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/projectprovisioning"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const narrowRolePassword = "role-test-only"

// createLoginRole creates a LOGIN role with the test password. When the test
// ends it drops the role. Its grants live in the test databases, which the
// earlier cleanups drop only AFTER this one runs (cleanups run last in, first
// out), so the grants are removed first with DROP OWNED BY, which runs in the
// database of the connection: once through each pool in grantsIn.
func createLoginRole(t *testing.T, ctx context.Context, admin *pgxpool.Pool, role string, grantsIn ...*pgxpool.Pool) {
	t.Helper()
	if _, err := admin.Exec(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+
		" LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT PASSWORD '"+narrowRolePassword+"'"); err != nil {
		t.Fatalf("create role %s: %v", role, err)
	}
	t.Cleanup(func() {
		dropCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		for _, pool := range grantsIn {
			_, _ = pool.Exec(dropCtx, "DROP OWNED BY "+pgx.Identifier{role}.Sanitize())
		}
		_, _ = admin.Exec(dropCtx, "DROP ROLE IF EXISTS "+pgx.Identifier{role}.Sanitize())
	})
}

// openAs opens a small pool on database as role.
func openAs(t *testing.T, ctx context.Context, database, role string) (*pgxpool.Pool, error) {
	t.Helper()
	config, err := pgxpool.ParseConfig(testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL")))
	if err != nil {
		t.Fatalf("parse ELITEA_TEST_DATABASE_URL: %v", err)
	}
	config.ConnConfig.Database = database
	config.ConnConfig.User = role
	config.ConnConfig.Password = narrowRolePassword
	config.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	t.Cleanup(pool.Close)
	return pool, nil
}

// adminOn opens a pool on database as the ELITEA_TEST_DATABASE_URL user.
func adminOn(t *testing.T, ctx context.Context, database string) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL")))
	if err != nil {
		t.Fatalf("parse ELITEA_TEST_DATABASE_URL: %v", err)
	}
	config.ConnConfig.Database = database
	config.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open an admin pool on %s: %v", database, err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// warningLog is a log sink that pgx's notice callback may write from its
// own goroutine.
type warningLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *warningLog) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *warningLog) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (w *warningLog) Reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Reset()
}

func currentDatabase(t *testing.T, ctx context.Context, pool *pgxpool.Pool) string {
	t.Helper()
	var name string
	if err := pool.QueryRow(ctx, `SELECT current_database()`).Scan(&name); err != nil {
		t.Fatalf("current_database: %v", err)
	}
	return name
}

func requireStatementRefused(t *testing.T, ctx context.Context, pool *pgxpool.Pool, who, statement string) {
	t.Helper()
	_, err := pool.Exec(ctx, statement)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != insufficientPrivilege {
		t.Errorf("as the %s role, %q: err = %v; want SQLSTATE %s", who, statement, err, insufficientPrivilege)
	}
}

func requireStatementAllowed(t *testing.T, ctx context.Context, pool *pgxpool.Pool, who, statement string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, statement, args...); err != nil {
		t.Errorf("as the %s role, %q: %v", who, statement, err)
	}
}

func TestTheGatewayRoleReadsOnlyItsTables(t *testing.T) {
	d := newTwoRoleDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	migrateAsOwner(t, ctx, d)
	database := currentDatabase(t, ctx, d.owner)

	gatewayRole := "elitea_gw_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	// Opened before the role, so it is still open when the role's cleanup runs.
	platformAdmin := adminOn(t, ctx, database)
	createLoginRole(t, ctx, d.admin, gatewayRole, platformAdmin)
	// A grant the role must lose: an install that ran the gateway as the app
	// role, or a DBA who granted the vault by hand.
	if _, err := d.owner.Exec(ctx, "GRANT SELECT ON centry.secrets_key, centry.secrets_data TO "+pgx.Identifier{gatewayRole}.Sanitize()); err != nil {
		t.Fatalf("seed a stale vault grant: %v", err)
	}
	// Through elitea-migrate's pool shape, so the server's warnings reach the
	// log: the first grant takes the vault away and says so.
	var warnings warningLog
	ownerConfig, err := pgxpool.ParseConfig(testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL")))
	if err != nil {
		t.Fatal(err)
	}
	ownerConfig.ConnConfig.Database = database
	ownerConfig.ConnConfig.User = d.ownerRole
	ownerConfig.ConnConfig.Password = narrowRolePassword
	ownerConfig.MaxConns = 1
	migrate.WithServerWarnings(ownerConfig, slog.New(slog.NewTextHandler(&warnings, nil)))
	migrating, err := pgxpool.NewWithConfig(ctx, ownerConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(migrating.Close)
	if _, err := migrate.GrantGatewayRole(ctx, migrating, gatewayRole, d.appRole); err != nil {
		t.Fatalf("grant the gateway role: %v", err)
	}
	if got := warnings.String(); !strings.Contains(got, "revoked centry.secrets_key from the gateway role") {
		t.Errorf("the grant that revoked a real vault right logged no warning; log: %q", got)
	}
	warnings.Reset()
	// Idempotent: elitea-migrate runs it after every migration. Nothing to
	// revoke the second time, so nothing to say.
	if _, err := migrate.GrantGatewayRole(ctx, migrating, gatewayRole, d.appRole); err != nil {
		t.Fatalf("grant the gateway role a second time: %v", err)
	}
	if got := warnings.String(); got != "" {
		t.Errorf("the second grant logged %q; want nothing", got)
	}
	gateway, err := openAs(t, ctx, database, gatewayRole)
	if err != nil {
		t.Fatalf("connect as the gateway role: %v", err)
	}

	t.Run("has no privilege on the project vault", func(t *testing.T) {
		var any bool
		if err := d.admin.QueryRow(ctx, `
SELECT EXISTS (
  SELECT 1 FROM information_schema.role_table_grants
   WHERE grantee = $1 AND table_schema = 'centry' AND table_name IN ('secrets_key', 'secrets_data'))`, gatewayRole).Scan(&any); err != nil {
			t.Fatal(err)
		}
		if any {
			t.Error("the gateway role holds a privilege on centry.secrets_key or centry.secrets_data")
		}
		requireStatementRefused(t, ctx, gateway, "gateway", `SELECT 1 FROM centry.secrets_key LIMIT 1`)
		requireStatementRefused(t, ctx, gateway, "gateway", `SELECT 1 FROM centry.secrets_data LIMIT 1`)
	})

	t.Run("cannot read platform tables", func(t *testing.T) {
		for _, statement := range []string{
			`SELECT 1 FROM auth_core__user LIMIT 1`,
			`SELECT 1 FROM centry.project LIMIT 1`,
			`SELECT 1 FROM centry.audit_events LIMIT 1`,
			`SELECT 1 FROM gateway.llm_credentials LIMIT 1`,
			`SELECT 1 FROM elitea_runtime.schema_migrations LIMIT 1`,
		} {
			requireStatementRefused(t, ctx, gateway, "gateway", statement)
		}
	})

	t.Run("cannot write what it only reads, or create anything", func(t *testing.T) {
		for _, statement := range []string{
			`DELETE FROM gateway.project_budget`,
			`UPDATE gateway.governance_config SET updated_at = now()`,
			`DELETE FROM gateway.llm_usage_events`,
			`DELETE FROM gateway.llm_budget_accumulators`,
			`DELETE FROM elitea_runtime.execution_jobs`,
			`UPDATE p_00000000000000000000000000000001.configuration SET status_ok = status_ok`,
			`CREATE TABLE gateway.roles_test (id int)`,
			`TRUNCATE gateway.llm_request_logs`,
		} {
			requireStatementRefused(t, ctx, gateway, "gateway", statement)
		}
	})

	t.Run("reads and writes its own tables", func(t *testing.T) {
		requireStatementAllowed(t, ctx, gateway, "gateway", `SELECT count(*) FROM gateway.project_budget`)
		requireStatementAllowed(t, ctx, gateway, "gateway", `SELECT count(*) FROM gateway.governance_config`)
		requireStatementAllowed(t, ctx, gateway, "gateway", `SELECT count(*) FROM p_00000000000000000000000000000001.configuration WHERE section = 'ai_credentials'`)
		requireStatementAllowed(t, ctx, gateway, "gateway", `SELECT count(*) FROM elitea_runtime.agent_execution_jobs`)
		requireStatementAllowed(t, ctx, gateway, "gateway",
			`INSERT INTO gateway.llm_request_logs (occurred_at, route, method, status, duration_ms) VALUES (now(), '/roles', 'POST', 200, 1)`)
		requireStatementAllowed(t, ctx, gateway, "gateway", `DELETE FROM gateway.llm_request_logs WHERE route = '/roles'`)
	})

	t.Run("a project provisioned later is readable", func(t *testing.T) {
		var projectID objectids.ProjectID
		if err := d.app.QueryRow(ctx, `
INSERT INTO centry.project (name, owner_id, create_success) VALUES ('gateway roles test', '00000000-0000-0000-0000-000000000001', false) RETURNING id`).Scan(&projectID); err != nil {
			t.Fatalf("insert the project row: %v", err)
		}
		recorder := audit.NewPostgresRecorder(d.app, nil)
		t.Cleanup(func() { _ = recorder.Close(context.Background()) })
		provisioner := projectprovisioning.New(d.app, migrate.New(d.app, platformmigrations.Files), nil,
			projectprovisioning.WithTenantOwner(d.owner, migrate.New(d.owner, platformmigrations.Files), recorder))
		if err := provisioner.ProvisionTenantSchema(ctx, projectID); err != nil {
			t.Fatalf("provision: %v", err)
		}
		schemaName, err := tenantschema.Name(projectID.String())
		if err != nil {
			t.Fatalf("schema name: %v", err)
		}
		schema := pgx.Identifier{schemaName}.Sanitize()
		requireStatementAllowed(t, ctx, gateway, "gateway", "SELECT count(*) FROM "+schema+".configuration")
		requireStatementRefused(t, ctx, gateway, "gateway", "SELECT count(*) FROM "+schema+".applications")
	})

	t.Run("the app role can read the recorded role, so provisioning skips the grant without one", func(t *testing.T) {
		// grantGatewayTenant probes elitea_runtime.gateway_role() before it
		// calls the owner-only grant: the probe must work on any pool.
		var recorded *string
		if err := d.app.QueryRow(ctx, `SELECT elitea_runtime.gateway_role()::text`).Scan(&recorded); err != nil {
			t.Fatalf("read gateway_role() as the app role: %v", err)
		}
		if recorded == nil || *recorded != gatewayRole {
			t.Errorf("gateway_role() = %v; want %s", recorded, gatewayRole)
		}
	})

	t.Run("the app role cannot redirect later tenant grants", func(t *testing.T) {
		requireStatementRefused(t, ctx, d.app, "app",
			`CREATE OR REPLACE FUNCTION elitea_runtime.gateway_role() RETURNS name LANGUAGE sql AS $$ SELECT 'x'::name $$`)
		requireStatementRefused(t, ctx, d.app, "app", `SELECT elitea_runtime.grant_gateway_role('x')`)
	})

	t.Run("refuses the app role as the gateway role", func(t *testing.T) {
		if _, err := migrate.GrantGatewayRole(ctx, d.owner, d.appRole, d.appRole); !errors.Is(err, migrate.ErrGatewayRoleIsAppRole) {
			t.Errorf("err = %v; want ErrGatewayRoleIsAppRole", err)
		}
	})
}

func TestTheWorkerRoleReachesOnlyTheAgentStateDatabase(t *testing.T) {
	d := newTwoRoleDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	// The platform side as an install has it: the app role granted, CONNECT
	// included.
	migrateAsOwner(t, ctx, d)
	platform := currentDatabase(t, ctx, d.owner)

	agentState := platform + "_agentstate"
	if _, err := d.admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{agentState}.Sanitize()+" OWNER "+pgx.Identifier{d.ownerRole}.Sanitize()); err != nil {
		t.Fatalf("create the agent-state database: %v", err)
	}
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		_, _ = d.admin.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{agentState}.Sanitize()+" WITH (FORCE)")
	})
	workerRole := "elitea_wk_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	// Opened before the role, so they are still open when its cleanup runs.
	platformAdmin, stateAdmin := adminOn(t, ctx, platform), adminOn(t, ctx, agentState)
	createLoginRole(t, ctx, d.admin, workerRole, platformAdmin, stateAdmin)
	// What dbInit runs on the platform database (newTwoRoleDatabase already
	// revoked ALL from PUBLIC there), so an ordinary LOGIN role cannot open it.
	if _, err := d.admin.Exec(ctx, "REVOKE CONNECT ON DATABASE "+pgx.Identifier{platform}.Sanitize()+" FROM PUBLIC"); err != nil {
		t.Fatal(err)
	}

	ownerState, err := openAs(t, ctx, agentState, d.ownerRole)
	if err != nil {
		t.Fatalf("connect to the agent-state database as the owner: %v", err)
	}
	if err := migrate.New(ownerState, platformmigrations.Files).ApplyAgentState(ctx); err != nil {
		t.Fatalf("apply the agent-state history: %v", err)
	}
	if _, err := migrate.GrantWorkerRole(ctx, ownerState, workerRole); err != nil {
		t.Fatalf("grant the worker role: %v", err)
	}
	if _, err := migrate.GrantWorkerRole(ctx, ownerState, workerRole); err != nil {
		t.Fatalf("grant the worker role a second time: %v", err)
	}

	worker, err := openAs(t, ctx, agentState, workerRole)
	if err != nil {
		t.Fatalf("connect to the agent-state database as the worker role: %v", err)
	}

	t.Run("the agent-state store works", func(t *testing.T) {
		digest := make([]byte, 32)
		insert := `INSERT INTO elitea_runtime.agent_session_app_states
  (tenant_id, resource_project_id, projection_project_id, capability_id, session_family, definition_digest, app_name, state)
VALUES ('roles', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', 'agent.execute.application.v1', 'adk-session.2.0.0.v1', $1, 'roles-test', '{}')`
		requireStatementAllowed(t, ctx, worker, "worker", insert, digest)
		requireStatementAllowed(t, ctx, worker, "worker", `UPDATE elitea_runtime.agent_session_app_states SET state = '{"a":1}' WHERE app_name = 'roles-test'`)
		var state string
		if err := worker.QueryRow(ctx, `SELECT state FROM elitea_runtime.agent_session_app_states WHERE app_name = 'roles-test'`).Scan(&state); err != nil || state != `{"a":1}` {
			t.Errorf("read back the session state: %q, %v", state, err)
		}
		requireStatementAllowed(t, ctx, worker, "worker", `DELETE FROM elitea_runtime.agent_session_app_states WHERE app_name = 'roles-test'`)
		requireStatementAllowed(t, ctx, worker, "worker", `SELECT count(*) FROM elitea_runtime.sandbox_jobs`)
		requireStatementAllowed(t, ctx, worker, "worker", `SELECT count(*) FROM elitea_runtime.agent_graph_checkpoints`)
	})

	t.Run("no DDL and a read-only ledger", func(t *testing.T) {
		for _, statement := range []string{
			`CREATE TABLE elitea_runtime.roles_test (id int)`,
			`ALTER TABLE elitea_runtime.sandbox_jobs ADD COLUMN roles_test int`,
			`DROP TABLE elitea_runtime.agent_sessions`,
			`TRUNCATE elitea_runtime.agent_sessions`,
			`DELETE FROM elitea_runtime.schema_migrations`,
			`SELECT elitea_runtime.grant_worker_role('x')`,
		} {
			requireStatementRefused(t, ctx, worker, "worker", statement)
		}
	})

	t.Run("cannot open the platform database", func(t *testing.T) {
		pool, err := openAs(t, ctx, platform, workerRole)
		if pool != nil {
			pool.Close()
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != insufficientPrivilege {
			t.Fatalf("connect to %s as the worker role: err = %v; want SQLSTATE %s (no CONNECT)", platform, err, insufficientPrivilege)
		}
	})

	t.Run("with no gateway role, tenant provisioning on the app pool needs no grant", func(t *testing.T) {
		// Provisioning without the owner pool (main.tenantOwnerPool off)
		// runs on the app role, which may not execute the owner-only
		// grant_gateway_tenant. With no gateway role recorded the probe says
		// so, and the call is never made (projectprovisioning steps.go).
		var recorded bool
		if err := d.app.QueryRow(ctx, `SELECT elitea_runtime.gateway_role() IS NOT NULL`).Scan(&recorded); err != nil {
			t.Fatalf("probe gateway_role() as the app role: %v", err)
		}
		if recorded {
			t.Fatal("gateway_role() is recorded on a database that never granted one")
		}
		requireStatementRefused(t, ctx, d.app, "app", `SELECT elitea_runtime.grant_gateway_tenant('p_00000000000000000000000000000001')`)
	})

	t.Run("the app role keeps CONNECT on the platform database", func(t *testing.T) {
		if _, err := openAs(t, ctx, platform, d.appRole); err != nil {
			t.Fatalf("connect as the app role: %v", err)
		}
	})

	t.Run("refuses an agent-state table another role owns", func(t *testing.T) {
		// An upgrade whose tables still belong to the role that migrated them
		// before: they would get no grant, and the worker would fail later.
		if _, err := stateAdmin.Exec(ctx, `CREATE TABLE elitea_runtime.roles_foreign (id int)`); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = stateAdmin.Exec(context.Background(), `DROP TABLE IF EXISTS elitea_runtime.roles_foreign`)
		})
		_, err := migrate.GrantWorkerRole(ctx, ownerState, workerRole)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != insufficientPrivilege || !strings.Contains(pgErr.Message, "roles_foreign") {
			t.Fatalf("err = %v; want SQLSTATE %s naming roles_foreign", err, insufficientPrivilege)
		}
	})

	t.Run("refuses the migrating role as the worker role", func(t *testing.T) {
		if _, err := migrate.GrantWorkerRole(ctx, ownerState, d.ownerRole); !errors.Is(err, migrate.ErrNarrowRoleIsOwner) {
			t.Errorf("err = %v; want ErrNarrowRoleIsOwner", err)
		}
	})
}
