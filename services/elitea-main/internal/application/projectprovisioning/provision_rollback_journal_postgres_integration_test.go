package projectprovisioning_test

// A rolled back provisioning never leaves a schema that nothing names: when the
// schema cannot be dropped in the rollback, the cleanup journal row written in
// the transaction that deleted the project row owes it, and the deletion
// reconciler's claim finishes it.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/projectprovisioning"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/assistantproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// projectSchemas counts the schemas that match the tenant pattern.
func projectSchemas(ctx context.Context, t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_namespace WHERE nspname ~ '^p_[0-9a-f]{32}$'`).Scan(&n); err != nil {
		t.Fatalf("count tenant schemas: %v", err)
	}
	return n
}

func TestARollbackThatCannotDropTheSchemaLeavesTheJournalRowThatOwesIt(t *testing.T) {
	pool := newProvisioningPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	before := projectSchemas(ctx, t, pool)

	// Dropping a schema is refused until the trigger is removed.
	for _, statement := range []string{
		`CREATE FUNCTION public.refuse_schema_drop() RETURNS event_trigger LANGUAGE plpgsql AS
$$ BEGIN RAISE EXCEPTION 'schema drops are refused'; END $$`,
		`CREATE EVENT TRIGGER refuse_schema_drop ON ddl_command_start WHEN TAG IN ('DROP SCHEMA')
 EXECUTE FUNCTION public.refuse_schema_drop()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Skipf("the test database does not allow event triggers: %v", err)
		}
	}

	provisioner := newTestProvisioner(t, pool, failingMigrator{err: errors.New("the process ended")})
	result, err := provisioner.Provision(ctx, projectprovisioning.Request{
		Name: "Doomed Hidden", OwnerID: objectids.UserIDFromTestNumber(1), Limits: projectprovisioning.DefaultLimits(), Hidden: true,
	})
	if err == nil {
		t.Fatal("the provisioning succeeded")
	}
	projectID := result.ProjectID

	var rows, markers, journal int
	if err := pool.QueryRow(ctx, `
SELECT (SELECT count(*) FROM centry.project WHERE id = $1),
       (SELECT count(*) FROM elitea_auth.admin_assistant_project WHERE project_guid = $1),
       (SELECT count(*) FROM centry.project_deletions WHERE project_id = $1 AND completed_at IS NULL)`,
		projectID).Scan(&rows, &markers, &journal); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || markers != 0 {
		t.Fatalf("the rollback left the row (%d) or the marker (%d)", rows, markers)
	}
	if got := projectSchemas(ctx, t, pool); got != before+1 {
		t.Fatalf("schemas = %d, want the one the drop could not remove (%d)", got, before+1)
	}
	if journal != 1 {
		t.Fatalf("the schema that stays is owed by %d journal rows, want 1", journal)
	}

	// The drop works again: the reconciler's claim and run finish it.
	if _, err := pool.Exec(ctx, `DROP EVENT TRIGGER refuse_schema_drop`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE centry.project_deletions SET claimed_until = NULL WHERE project_id = $1`, projectID); err != nil {
		t.Fatal(err)
	}
	claimed, ok, err := provisioner.ClaimNextDeletion(ctx, 0)
	if err != nil || !ok || claimed != projectID {
		t.Fatalf("claim = %v, %v, %v", claimed, ok, err)
	}
	if completed, err := provisioner.ResumeDeletion(ctx, projectID); err != nil || !completed {
		t.Fatalf("resume = %v, %v", completed, err)
	}
	if got := projectSchemas(ctx, t, pool); got != before {
		t.Fatalf("schemas after the cleanup = %d, want %d", got, before)
	}
}

func TestARollbackThatDropsTheSchemaLeavesNoJournalRow(t *testing.T) {
	pool := newProvisioningPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	before := projectSchemas(ctx, t, pool)
	provisioner := newTestProvisioner(t, pool, failingMigrator{err: errors.New("corpus unavailable")})
	result, err := provisioner.Provision(ctx, projectprovisioning.Request{
		Name: "Doomed", OwnerID: objectids.UserIDFromTestNumber(1), Limits: projectprovisioning.DefaultLimits(),
	})
	if err == nil {
		t.Fatal("the provisioning succeeded")
	}
	var journal int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.project_deletions WHERE project_id = $1`, result.ProjectID).Scan(&journal); err != nil {
		t.Fatal(err)
	}
	if journal != 0 || projectSchemas(ctx, t, pool) != before {
		t.Fatalf("a clean rollback left %d journal rows and %d schemas", journal, projectSchemas(ctx, t, pool)-before)
	}
}

// switchableMigrator fails while broken is set.
type switchableMigrator struct {
	inner  projectprovisioning.TenantMigrator
	broken *bool
}

func (m switchableMigrator) ApplyTenant(ctx context.Context, id objectids.ProjectID) error {
	if *m.broken {
		return errors.New("the process ended")
	}
	return m.inner.ApplyTenant(ctx, id)
}

// hiddenPipeline is the pipeline the start gives Ensure.
type hiddenPipeline struct {
	p *projectprovisioning.Provisioner
}

func (h hiddenPipeline) ProvisionHidden(ctx context.Context, name string, owner objectids.UserID) (objectids.ProjectID, error) {
	result, err := h.p.Provision(ctx, projectprovisioning.Request{
		Name: name, OwnerID: owner, Hidden: true, Limits: projectprovisioning.DefaultLimits(),
	})
	return result.ProjectID, err
}

func (h hiddenPipeline) Remove(ctx context.Context, project objectids.ProjectID) error {
	_, err := h.p.Deprovision(ctx, project)
	if errors.Is(err, projectprovisioning.ErrProjectNotFound) {
		return nil
	}
	return err
}

// Whatever interrupts the first provisioning of the hidden project, the next
// Ensure ends with exactly one hidden project (ready) and, once the journal has
// been worked, exactly one more tenant schema than before.
func TestAnInterruptedHiddenProvisioningEndsWithOneProjectAndOneSchema(t *testing.T) {
	interruptions := map[string]func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, p *projectprovisioning.Provisioner, broken *bool){
		"after the project row": func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, _ *projectprovisioning.Provisioner, _ *bool) {
			// A process that ended after the row and the marker, before the schema.
			var id objectids.ProjectID
			if err := pool.QueryRow(ctx, `
INSERT INTO centry.project (name, owner_id, plugins, create_success, keycloak_groups)
VALUES ('Console Assistant', $1, '{}', false, '{}') RETURNING id`, objectids.UserIDFromTestNumber(1)).Scan(&id); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `INSERT INTO elitea_auth.admin_assistant_project (singleton, project_guid) VALUES (true, $1)`, id); err != nil {
				t.Fatal(err)
			}
		},
		"after the schema": func(ctx context.Context, t *testing.T, _ *pgxpool.Pool, p *projectprovisioning.Provisioner, broken *bool) {
			// The corpus fails after the schema was made, and the rollback is clean:
			// nothing may remain, journal row included.
			*broken = true
			if _, err := newHiddenPipeline(p).ProvisionHidden(ctx, "Console Assistant", objectids.UserIDFromTestNumber(1)); err == nil {
				t.Fatal("the provisioning succeeded")
			}
		},
		"during the rollback": func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, p *projectprovisioning.Provisioner, broken *bool) {
			for _, statement := range []string{
				`CREATE FUNCTION public.refuse_schema_drop() RETURNS event_trigger LANGUAGE plpgsql AS
$$ BEGIN RAISE EXCEPTION 'schema drops are refused'; END $$`,
				`CREATE EVENT TRIGGER refuse_schema_drop ON ddl_command_start WHEN TAG IN ('DROP SCHEMA')
 EXECUTE FUNCTION public.refuse_schema_drop()`,
			} {
				if _, err := pool.Exec(ctx, statement); err != nil {
					t.Skipf("the test database does not allow event triggers: %v", err)
				}
			}
			*broken = true
			if _, err := newHiddenPipeline(p).ProvisionHidden(ctx, "Console Assistant", objectids.UserIDFromTestNumber(1)); err == nil {
				t.Fatal("the provisioning succeeded")
			}
			if _, err := pool.Exec(ctx, `DROP EVENT TRIGGER refuse_schema_drop`); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, interrupt := range interruptions {
		t.Run(name, func(t *testing.T) {
			pool := newProvisioningPool(t)
			ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
			defer cancel()
			before := projectSchemas(ctx, t, pool)
			broken := false
			provisioner := newTestProvisioner(t, pool, switchableMigrator{inner: migrate.New(pool, platformmigrations.Files), broken: &broken})
			interrupt(ctx, t, pool, provisioner, &broken)
			broken = false

			id, err := assistantproject.Ensure(ctx, pool, newHiddenPipeline(provisioner))
			if err != nil {
				t.Fatalf("ensure: %v", err)
			}
			// What the journal owes, worked by the reconciler's own calls.
			if _, err := pool.Exec(ctx, `UPDATE centry.project_deletions SET claimed_until = NULL`); err != nil {
				t.Fatal(err)
			}
			for {
				owed, ok, err := provisioner.ClaimNextDeletion(ctx, 0)
				if err != nil {
					t.Fatal(err)
				}
				if !ok {
					break
				}
				if _, err := provisioner.ResumeDeletion(ctx, owed); err != nil {
					t.Fatal(err)
				}
			}

			var projects, markers, ready int
			if err := pool.QueryRow(ctx, `
SELECT (SELECT count(*) FROM centry.project WHERE name = 'Console Assistant'),
       (SELECT count(*) FROM elitea_auth.admin_assistant_project),
       (SELECT count(*) FROM elitea_auth.admin_assistant_project WHERE project_guid = $1 AND ready_at IS NOT NULL)`,
				id).Scan(&projects, &markers, &ready); err != nil {
				t.Fatal(err)
			}
			if projects != 1 || markers != 1 || ready != 1 {
				t.Fatalf("projects %d, markers %d, ready %d: want one each", projects, markers, ready)
			}
			if got := projectSchemas(ctx, t, pool); got != before+1 {
				t.Fatalf("tenant schemas = %d, want %d", got, before+1)
			}
		})
	}
}

func newHiddenPipeline(p *projectprovisioning.Provisioner) hiddenPipeline { return hiddenPipeline{p} }
