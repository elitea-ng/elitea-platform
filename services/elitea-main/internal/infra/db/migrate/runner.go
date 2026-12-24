// Package migrate applies checksum-pinned shared, tenant and agent-state
// migration histories. It is intended for the dedicated migration command,
// never hidden in ordinary service startup.
package migrate

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// Runner applies the embedded histories to one database.
type Runner struct {
	pool  *pgxpool.Pool
	files fs.FS
}

func New(pool *pgxpool.Pool, files fs.FS) *Runner {
	return &Runner{pool: pool, files: files}
}

func (r *Runner) ApplyShared(ctx context.Context) error {
	return r.apply(ctx, ScopeShared, "platform", "")
}

// ApplyAgentState applies the native agent state history to the separately
// configured agentstate database. It never targets Main's business database.
func (r *Runner) ApplyAgentState(ctx context.Context) error {
	return r.apply(ctx, ScopeAgentState, "agentstate", "")
}

// ApplyTenant verifies an existing project and applies the tenant history to
// its p_<32 hexadecimal digits of the GUID> schema with a transaction-local search_path.
func (r *Runner) ApplyTenant(ctx context.Context, projectID objectids.ProjectID) error {
	if !projectID.Valid() {
		return fmt.Errorf("migrate: project ID must not be the nil GUID")
	}
	return r.ApplyTenantProject(ctx, projectID.String())
}

// ApplyTenantProject is ApplyTenant for a project named by its key as text: its
// GUID, or its number on a database that the switch command has not converted
// yet (see TenantProjects). The schema name comes from tenantschema.
func (r *Runner) ApplyTenantProject(ctx context.Context, projectKey string) error {
	schema, err := tenantschema.NameOfKey(projectKey)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	var projectExists, schemaExists bool
	if err := r.pool.QueryRow(ctx, `
SELECT
    EXISTS (SELECT 1 FROM centry.project WHERE id::text = $1),
    EXISTS (SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname = $2)`,
		projectKey,
		schema,
	).Scan(&projectExists, &schemaExists); err != nil {
		return fmt.Errorf("migrate: resolve project %s: %w", projectKey, err)
	}
	if !projectExists {
		return fmt.Errorf("migrate: project %s does not exist", projectKey)
	}
	if !schemaExists {
		return fmt.Errorf("migrate: tenant schema %s does not exist", schema)
	}
	return r.apply(ctx, ScopeTenant, projectKey, schema)
}

// Deadlock retry. A history is applied in ONE transaction, so by the time the
// last pending migration's DDL asks for its ACCESS EXCLUSIVE lock the
// transaction already holds the exclusive locks of every earlier migration's
// DDL. A running stack (a rolling upgrade's old pods, or the E2E stack's
// background loops) takes row/table locks in the application's order, and the
// two orders can cross: PostgreSQL then aborts one side with SQLSTATE 40P01.
// The migrator is the cheap victim, because nothing of it has committed: the
// whole transaction rolls back and is re-run from the ledger read, which is
// safe and idempotent. The advisory lock cannot prevent this, as it only
// serialises migrators against each other.
//
// A lock_timeout a migration sets (55P03) is the same case and is retried the
// same way: another session held the table longer than the migration may queue
// for it, because every statement that arrives after a waiting ACCESS EXCLUSIVE
// request waits behind it. The rollback lets those statements through, and the
// next attempt asks again.
const (
	sqlStateDeadlockDetected = "40P01"
	sqlStateLockNotAvailable = "55P03"
	maxDeadlockAttempts      = 6
)

var deadlockBackoff = func(attempt int) time.Duration {
	return time.Duration(attempt) * 500 * time.Millisecond
}

func isDeadlock(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == sqlStateDeadlockDetected
}

func isLockTimeout(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == sqlStateLockNotAvailable
}

func (r *Runner) apply(ctx context.Context, scope Scope, targetID, schema string) error {
	var err error
	for attempt := 1; attempt <= maxDeadlockAttempts; attempt++ {
		err = r.applyOnce(ctx, scope, targetID, schema)
		if err == nil || (!isDeadlock(err) && !isLockTimeout(err)) {
			return err
		}
		if attempt == maxDeadlockAttempts {
			return fmt.Errorf("migrate: gave up after %d attempts that met a deadlock or a lock timeout: %w", attempt, err)
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(deadlockBackoff(attempt)):
		}
	}
	return err
}

func (r *Runner) applyOnce(ctx context.Context, scope Scope, targetID, schema string) error {
	manifest, err := LoadManifest(r.files, scope)
	if err != nil {
		return err
	}
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("migrate: acquire connection: %w", err)
	}
	defer conn.Release()

	tx, err := conn.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("migrate: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := acquireLock(ctx, tx, advisoryLockKey(scope, targetID)); err != nil {
		return err
	}

	if err := ensureLedger(ctx, tx); err != nil {
		return err
	}
	applied, err := readValidatedLedger(ctx, tx, scope, targetID, manifest, false)
	if err != nil {
		return err
	}
	if schema != "" {
		// Do not add a fallback creation schema. PostgreSQL searches pg_catalog
		// implicitly for built-ins; if the tenant schema disappears, DDL must fail
		// instead of escaping into a shared catalog.
		searchPath := pgx.Identifier{schema}.Sanitize()
		if _, err := tx.Exec(ctx, "SELECT set_config('search_path', $1, true)", searchPath); err != nil {
			return fmt.Errorf("migrate: set tenant search path: %w", err)
		}
		var effectiveSchema *string
		if err := tx.QueryRow(ctx, "SELECT current_schema()").Scan(&effectiveSchema); err != nil {
			return fmt.Errorf("migrate: verify tenant search path: %w", err)
		}
		if effectiveSchema == nil || *effectiveSchema != schema {
			return fmt.Errorf("migrate: tenant schema %s is not the effective schema", schema)
		}
	}

	for _, migration := range manifest {
		if _, exists := applied[migration.Version]; exists {
			continue
		}
		if _, err := tx.Exec(ctx, string(migration.SQL)); err != nil {
			return fmt.Errorf("migrate: apply %s: %w", migration.Path, err)
		}
		if err := recordMigration(ctx, tx, targetID, migration); err != nil {
			return err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("migrate: commit: %w", err)
	}
	return nil
}

// CheckHead verifies that every expected migration is recorded with the exact
// checksum. It does not mutate the database.
func (r *Runner) CheckHead(ctx context.Context, scope Scope, targetID string) error {
	manifest, err := LoadManifest(r.files, scope)
	if err != nil {
		return err
	}
	_, err = readValidatedLedger(ctx, r.pool, scope, targetID, manifest, true)
	return err
}
