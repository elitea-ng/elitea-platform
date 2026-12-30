package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// mainMigrationOptions say what applyMainMigrations does.
type mainMigrationOptions struct {
	// Lookup reads the role settings (os.LookupEnv, or the upgrade's own).
	Lookup func(string) (string, bool)
	// AppRole is the role the services connect as; "" gives no grants to it.
	AppRole    string
	ProjectID  string
	AllTenants bool
	Log        *slog.Logger
	// NoGrants skips every grant: a throw-away database only needs the catalog.
	NoGrants bool
}

// applyMainMigrations is what the migrate command does to the main database after
// the legacy-era schema: the shared history, the tenant histories, the steps that
// run outside them, and the grants. The command and the upgrade use the same
// code, so a database that the upgrade converts was migrated as the command
// migrates one.
func applyMainMigrations(ctx context.Context, pool *pgxpool.Pool, o mainMigrationOptions) error {
	appRole, projectID, allTenants := o.AppRole, o.ProjectID, o.AllTenants
	lookup := o.Lookup
	if lookup == nil {
		lookup = os.LookupEnv
	}
	log := o.Log
	if log == nil {
		log = slog.Default()
	}
	var err error
	runner := migrate.New(pool, platformmigrations.Files)
	if err := runner.ApplyShared(ctx); err != nil {
		return err
	}

	// Enumerated AFTER the shared history, not before it.
	//
	// TenantProjects reads centry.project. On a database the legacy runtime
	// populated that table is already there, so reading it first worked and
	// this ordering never mattered. On an EMPTY database it does not exist yet,
	// and -all-tenants failed before applying anything:
	//
	//   preflight legacy tenant projects: ERROR: relation "centry.project"
	//   does not exist (SQLSTATE 42P01)
	//
	// which made the flag the chart passes by default unusable on a first
	// install. The shared history is what creates that table, so the list has
	// to be taken once it has run. Reading it later cannot lose a project
	// either: nothing between these two statements creates one.
	var projectKeys []string
	if allTenants {
		projectKeys, err = migrate.TenantProjects(ctx, pool)
		if err != nil {
			return err
		}
	}
	if projectID != "" {
		if err := runner.ApplyTenantProject(ctx, projectID); err != nil {
			return err
		}
	}
	tenantCount := 0
	if allTenants {
		// One line a minute with done and total: a large installation migrates for
		// the better part of an hour (about 2.5 s for each project).
		progress := migrate.StartProgress(ctx, log, "tenant migrations: progress", len(projectKeys), migrate.ProgressEvery)
		for _, key := range projectKeys {
			if err := runner.ApplyTenantProject(ctx, key); err != nil {
				progress.Stop()
				return err
			}
			progress.Add(1)
		}
		progress.Stop()
		tenantCount = len(projectKeys)
	}
	// What the histories leave for a step outside their transactions: NOT NULL
	// on large tables and GUIDs that two objects share (issue 4470).
	if allTenants {
		if err := guids.Finish(ctx, pool, log); err != nil {
			return err
		}
	}
	// After the histories, on every run: the tables this run created in an
	// existing schema get their grants, and so does an install that switched
	// to two roles after shared 0374 ran.
	if o.NoGrants {
		log.Info("migrations applied, no grants", "tenant_count", tenantCount)
		return nil
	}
	granted, err := migrate.GrantAppRole(ctx, pool, appRole)
	if err != nil {
		return err
	}
	// The LLM gateway's narrow role (issue 2966, shared 0377), after the app
	// role so the two can be told apart.
	gatewayRole, err := migrate.GatewayRoleFromEnv(lookup)
	if err != nil {
		return err
	}
	gatewayGranted, err := migrate.GrantGatewayRole(ctx, pool, gatewayRole, appRole)
	if err != nil {
		return err
	}
	if gatewayRole != "" {
		log.Info("gateway role granted", "gateway_role", gatewayRole, "objects", gatewayGranted)
	}
	// elitea-scheduler's role (issue 3579, shared 0389), after the app role:
	// the grant takes the audit retention sweep from the app role.
	schedulerRole, err := migrate.SchedulerRoleFromEnv(lookup)
	if err != nil {
		return err
	}
	schedulerGranted, err := migrate.GrantSchedulerRole(ctx, pool, schedulerRole, appRole, gatewayRole)
	if err != nil {
		return err
	}
	if schedulerRole != "" {
		log.Info("scheduler role granted", "scheduler_role", schedulerRole, "objects", schedulerGranted)
	} else if recorded, err := migrate.RecordedSchedulerRole(ctx, pool); err != nil {
		return err
	} else if recorded != "" {
		log.Warn("a scheduler role is recorded but none is configured: only that role may run the audit retention sweep, "+
			"so a scheduler on the app role deletes nothing. Set ELITEA_SCHEDULER_ROLE or ELITEA_SCHEDULER_DATABASE_URL, "+
			"or, to hand the sweep back to the app role, run SELECT elitea_runtime.forget_scheduler_role() as the owner and migrate again",
			"recorded_scheduler_role", recorded)
	}
	// The mapping table of the upgrade is written by the owner role alone. The
	// grants above cover every table of the owner, so the table is taken from the
	// roles again here, on every run. Then the server role gets back the one right
	// it needs: reading, to find the number a project had (decision 5).
	if err := guidswitch.RevokeMappingTable(ctx, pool, []string{appRole, gatewayRole, schedulerRole}); err != nil {
		return err
	}
	if err := guidswitch.GrantMappingTableRead(ctx, pool, appRole); err != nil {
		return err
	}
	if appRole == "" {
		log.Warn("no app role configured: the services connect as the migrating role, which owns every object; set ELITEA_APP_ROLE or ELITEA_APP_DATABASE_URL to run them with DML rights only")
	} else {
		log.Info("app role granted", "app_role", appRole, "objects", granted)
	}
	log.Info(
		"migrations applied",
		"tenant_project", projectID,
		"all_tenants", allTenants,
		"tenant_count", tenantCount,
	)
	return nil
}
