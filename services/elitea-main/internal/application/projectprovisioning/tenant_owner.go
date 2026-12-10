package projectprovisioning

import (
	"context"
	"log/slog"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"
)

// THE OWNER SEAM (issue 2965). elitea-main serves traffic as the database APP
// role, which has DML rights only: it cannot CREATE, ALTER or DROP. Project
// provisioning is the one runtime path that needs DDL. A new project gets its
// p_<id> schema, the baseline tables and the whole tenant corpus while the
// platform serves traffic, and a delete drops that schema later.
//
// A SECURITY DEFINER function cannot carry this. The tenant corpus is a
// growing list of arbitrary DDL files that migrate.Runner applies, and a
// definer function that runs them would be an owner-rights interpreter that
// the app role can call. So the DDL runs on a separate, small pool that
// connects as the OWNER role (DATABASE_OWNER_URL), and only three operations
// reach it:
//
//	tenant_schema.create   SELECT create_tenant_schema('p_<id>')
//	tenant_schema.migrate  the tenant corpus (migrate.Runner.ApplyTenant)
//	tenant_schema.drop     DROP SCHEMA p_<id> CASCADE
//
// Each one writes one centry.audit_events row (event type admin_task, entity
// type project, the project id and the operation, never the DSN), on the app
// pool. Every other statement of the pipeline stays on the app pool. Because
// the owner creates the schema and its tables, the default privileges of
// shared 0370 give the app role DML on them at once.
//
// TestOnlyTheProvisionerReachesTheOwnerPool (internal/api) keeps the seam
// narrow: only this package and the composition root may name the pool.
//
// Without an owner pool (DATABASE_OWNER_URL unset) the DDL runs on the app
// pool, as before. That is right for a single-role install. An install whose
// app role has DML only and that pre-provisions its projects can also leave
// it unset: then only project creation and the schema drop of a delete fail.

// The owner operations, as their audit action names.
const (
	OperationTenantSchemaCreate  = "tenant_schema.create"
	OperationTenantSchemaMigrate = "tenant_schema.migrate"
	OperationTenantSchemaDrop    = "tenant_schema.drop"
)

// tenantOwner is the owner pool and the tenant migrator built on it.
type tenantOwner struct {
	pool     *pgxpool.Pool
	migrator TenantMigrator
}

// WithTenantOwner routes the tenant DDL to the owner pool. migrator must be
// built on the same pool (migrate.New(pool, ...)). A nil pool or migrator is
// ignored, which keeps the single-role behaviour.
func WithTenantOwner(pool *pgxpool.Pool, migrator TenantMigrator) Option {
	return func(p *Provisioner) {
		if pool == nil || migrator == nil {
			return
		}
		p.tenantOwner = &tenantOwner{pool: pool, migrator: migrator}
	}
}

// HasTenantOwner reports whether the tenant DDL runs on an owner pool.
func (p *Provisioner) HasTenantOwner() bool { return p.tenantOwner != nil }

// tenantMigrator is the migrator for the tenant corpus: the owner's when one
// is configured.
func (p *Provisioner) tenantMigrator() TenantMigrator {
	if p.tenantOwner != nil {
		return p.tenantOwner.migrator
	}
	return p.migrator
}

// ownerDDL runs one owner operation. With an owner pool it runs there and
// writes the operation's audit event; without one it runs on the app pool and
// writes none (there is no separate privilege to account for).
func (p *Provisioner) ownerDDL(ctx context.Context, projectID int64, operation string, run func(*pgxpool.Pool) error) error {
	if p.tenantOwner == nil {
		return run(p.pool)
	}
	err := run(p.tenantOwner.pool)
	p.recordOwnerOperation(ctx, projectID, operation, err)
	return err
}

// recordOwnerOperation writes the audit event of one owner operation. A
// failed write is logged and does not undo the DDL, which has already
// committed or failed on its own connection; the log line carries the same
// facts.
func (p *Provisioner) recordOwnerOperation(ctx context.Context, projectID int64, operation string, opErr error) {
	status, isError := 200, false
	if opErr != nil {
		status, isError = 500, true
	}
	schema := "p_" + strconv.FormatInt(projectID, 10)
	// WithoutCancel: a compensation or a client that hung up must still leave
	// the record of DDL that ran.
	_, err := p.pool.Exec(context.WithoutCancel(ctx), `
INSERT INTO centry.audit_events (timestamp, event_type, action, status_code, is_error, project_id, entity_type, entity_id, entity_name)
VALUES (clock_timestamp(), 'admin_task', $1::varchar, $2::smallint, $3::boolean, $4::integer, 'project', $4::integer, $5::varchar)`,
		operation, status, isError, projectID, schema)
	level := slog.LevelInfo
	if isError {
		level = slog.LevelWarn
	}
	p.logger.Log(ctx, level, "tenant owner operation", "operation", operation, "project_id", projectID, "ok", !isError)
	if err != nil {
		p.logger.ErrorContext(ctx, "tenant owner operation not audited", "operation", operation, "project_id", projectID, "err", err)
	}
}

// ProvisionTenantSchema runs only the project_schema step for a project row
// that is already committed: the schema, its baseline tables and the tenant
// corpus, through the owner seam. The roles integration test
// (internal/infra/db) proves the seam with it; the pipeline itself calls the
// step through Provision.
func (p *Provisioner) ProvisionTenantSchema(ctx context.Context, projectID int64) error {
	return createProjectSchema(ctx, p, &provisionState{projectID: projectID})
}

// DropTenantSchema drops a project's tenant schema through the owner seam, as
// the delete journal does.
func (p *Provisioner) DropTenantSchema(ctx context.Context, projectID int64) error {
	return p.dropTenantSchema(ctx, projectID)
}
