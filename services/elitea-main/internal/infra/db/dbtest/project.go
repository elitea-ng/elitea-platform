package dbtest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
)

// CreateProject adds a project with the GUID id and its tenant schema to the
// database, and returns the id. The rows are the ones the provisioner of
// projects writes (internal/application/projectprovisioning, steps.go): the
// project, its quota and its statistic, with create_success set last, then the
// tenant schema and the tenant migration ledger.
//
// The tenant schema is made by the function that provisioning calls,
// create_tenant_schema, which the conversion has replaced (guidswitch,
// tenant_baseline.go): it clones the converted baseline and writes the tenant
// migration ledger. No copy of that logic is kept here.
//
// A project that exists already (DefaultProject, for one) is returned as it is.
func (d *Database) CreateProject(t testing.TB, id objectids.ProjectID, name string) objectids.ProjectID {
	t.Helper()
	if !id.Valid() {
		t.Fatalf("dbtest: CreateProject needs a real project GUID, not %s", id)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var exists bool
	if err := d.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM centry.project WHERE id = $1)`, id).Scan(&exists); err != nil {
		t.Fatalf("dbtest: look up project %s: %v", id, err)
	}
	if exists {
		return id
	}
	if name == "" {
		name = "project " + id.String()
	}
	target, err := tenantschema.Name(id.String())
	if err != nil {
		t.Fatalf("dbtest: %v", err)
	}
	err = pgx.BeginFunc(ctx, d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
INSERT INTO centry.project (id, name, owner_id, plugins, create_success, keycloak_groups)
VALUES ($1, $2, $3, '{}', false, '{}')`, id, name, DefaultUserID); err != nil {
			return fmt.Errorf("insert project: %w", err)
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO centry.project_quota (
    project_id, data_retention_limit, test_duration_limit, cpu_limit,
    memory_limit, vcu_hard_limit, vcu_soft_limit, vcu_limit_total_block,
    storage_hard_limit, storage_soft_limit, storage_limit_total_block
) VALUES ($1, 1000000000, -1, -1, -1, 5000, 4700, false, 10, 9, false)`, id); err != nil {
			return fmt.Errorf("insert project quota: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO centry.statistic (project_id, start_time) VALUES ($1, (now() AT TIME ZONE 'utc'))`, id); err != nil {
			return fmt.Errorf("insert project statistic: %w", err)
		}
		// The function that provisioning calls. After the conversion it is the one that
		// guidswitch installs (tenant_baseline.go): it clones the converted baseline
		// and records the tenant migrations that the baseline holds.
		if _, err := tx.Exec(ctx, `SELECT public.create_tenant_schema($1)`, target); err != nil {
			return fmt.Errorf("create tenant schema %s: %w", target, err)
		}
		if _, err := tx.Exec(ctx, `UPDATE centry.project SET create_success = true WHERE id = $1`, id); err != nil {
			return fmt.Errorf("finish the project: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("dbtest: create project %s: %v", id, err)
	}
	return id
}
