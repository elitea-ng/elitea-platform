package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

func main() {
	// "upgrade" is the one automatic upgrade to GUIDs, the migrate job of every
	// platform (ADR-0068, Amendment 2).
	if len(os.Args) > 1 && os.Args[1] == "upgrade" {
		os.Exit(runUpgrade(os.Args[2:], os.Stdout, os.Stderr))
	}
	// "switch" is a command of its own with its own flags (ADR-0068, story 14).
	if len(os.Args) > 1 && os.Args[1] == "switch" {
		os.Exit(runSwitch(os.Args[2:], os.Stdout, os.Stderr))
	}
	var projectID int64
	var allTenants bool
	var agentState bool
	flag.Int64Var(&projectID, "tenant-project", 0, "apply tenant history for this project after the shared history")
	flag.BoolVar(&allTenants, "all-tenants", false, "apply tenant history for every existing legacy project after the shared history")
	flag.BoolVar(&agentState, "agentstate", false, "apply only the native agent history to AGENTSTATE_DATABASE_URL")
	var guidStatus bool
	flag.BoolVar(&guidStatus, "guid-status", false, "print the state of the GUIDs of all objects as JSON, change nothing, and exit 3 when it is not complete")
	flag.Parse()
	if projectID > 0 && allTenants {
		exitError(fmt.Errorf("-tenant-project and -all-tenants are mutually exclusive"))
	}
	if agentState && (projectID > 0 || allTenants) {
		exitError(fmt.Errorf("-agentstate cannot be combined with tenant migration flags"))
	}

	if guidStatus {
		if projectID > 0 || allTenants || agentState {
			exitError(fmt.Errorf("-guid-status cannot be combined with other flags"))
		}
		os.Exit(runGUIDStatus(os.Stdout, os.Stderr))
	}

	// The shared handler (FU-299): the same JSON lines and level as before,
	// plus the cause chain, typed-fault fields and support_ref.
	logger := slog.New(logx.Wrap(slog.NewJSONHandler(os.Stdout, nil), nil))
	slog.SetDefault(logger)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if agentState {
		if err := applyAgentState(ctx); err != nil {
			exitError(err)
		}
		slog.Info("agentstate migrations applied")
		return
	}

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		exitError(fmt.Errorf("DATABASE_URL is required"))
	}

	// The app role (issue 2965): this binary runs as the OWNER role, and the
	// services connect as the app role. Empty means one role for everything.
	appRole, err := migrate.AppRoleFromEnv(os.LookupEnv)
	if err != nil {
		exitError(err)
	}
	poolConfig, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		exitError(fmt.Errorf("parse DATABASE_URL: %w", err))
	}
	migrate.WithAppRoleSetting(poolConfig, appRole)
	migrate.WithServerWarnings(poolConfig, slog.Default())
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		exitError(fmt.Errorf("open database: %w", err))
	}
	defer pool.Close()

	// The legacy-era schema FIRST, and only when the database does not already
	// carry it. The histories below cannot run without it — shared/0030 has a
	// foreign key to centry.project — so an empty database used to need a human
	// with psql before this binary could do anything at all.
	bootstrapped, err := migrate.Bootstrap(ctx, pool, bootstrapschema.Initial)
	if err != nil {
		exitError(err)
	}
	if bootstrapped {
		slog.Info("applied the legacy-era schema to an empty database")
	}

	runner := migrate.New(pool, platformmigrations.Files)
	if err := runner.ApplyShared(ctx); err != nil {
		exitError(err)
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
			exitError(err)
		}
	}
	if projectID > 0 {
		if err := runner.ApplyTenant(ctx, projectID); err != nil {
			exitError(err)
		}
	}
	tenantCount := 0
	if allTenants {
		for _, key := range projectKeys {
			if err := runner.ApplyTenantProject(ctx, key); err != nil {
				exitError(err)
			}
		}
		tenantCount = len(projectKeys)
	}
	// What the histories leave for a step outside their transactions: NOT NULL
	// on large tables and GUIDs that two objects share (issue 4470).
	if allTenants {
		if err := guids.Finish(ctx, pool, slog.Default()); err != nil {
			exitError(err)
		}
	}
	// After the histories, on every run: the tables this run created in an
	// existing schema get their grants, and so does an install that switched
	// to two roles after shared 0374 ran.
	granted, err := migrate.GrantAppRole(ctx, pool, appRole)
	if err != nil {
		exitError(err)
	}
	// The LLM gateway's narrow role (issue 2966, shared 0377), after the app
	// role so the two can be told apart.
	gatewayRole, err := migrate.GatewayRoleFromEnv(os.LookupEnv)
	if err != nil {
		exitError(err)
	}
	gatewayGranted, err := migrate.GrantGatewayRole(ctx, pool, gatewayRole, appRole)
	if err != nil {
		exitError(err)
	}
	if gatewayRole != "" {
		slog.Info("gateway role granted", "gateway_role", gatewayRole, "objects", gatewayGranted)
	}
	// elitea-scheduler's role (issue 3579, shared 0389), after the app role:
	// the grant takes the audit retention sweep from the app role.
	schedulerRole, err := migrate.SchedulerRoleFromEnv(os.LookupEnv)
	if err != nil {
		exitError(err)
	}
	schedulerGranted, err := migrate.GrantSchedulerRole(ctx, pool, schedulerRole, appRole, gatewayRole)
	if err != nil {
		exitError(err)
	}
	if schedulerRole != "" {
		slog.Info("scheduler role granted", "scheduler_role", schedulerRole, "objects", schedulerGranted)
	} else if recorded, err := migrate.RecordedSchedulerRole(ctx, pool); err != nil {
		exitError(err)
	} else if recorded != "" {
		slog.Warn("a scheduler role is recorded but none is configured: only that role may run the audit retention sweep, "+
			"so a scheduler on the app role deletes nothing. Set ELITEA_SCHEDULER_ROLE or ELITEA_SCHEDULER_DATABASE_URL, "+
			"or, to hand the sweep back to the app role, run SELECT elitea_runtime.forget_scheduler_role() as the owner and migrate again",
			"recorded_scheduler_role", recorded)
	}
	if appRole == "" {
		slog.Warn("no app role configured: the services connect as the migrating role, which owns every object; set ELITEA_APP_ROLE or ELITEA_APP_DATABASE_URL to run them with DML rights only")
	} else {
		slog.Info("app role granted", "app_role", appRole, "objects", granted)
	}
	slog.Info(
		"migrations applied",
		"tenant_project", projectID,
		"all_tenants", allTenants,
		"tenant_count", tenantCount,
	)
}

func applyAgentState(ctx context.Context) error {
	dsn := os.Getenv("AGENTSTATE_DATABASE_URL")
	if dsn == "" {
		return fmt.Errorf("AGENTSTATE_DATABASE_URL is required with -agentstate")
	}
	poolConfig, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return fmt.Errorf("parse AGENTSTATE_DATABASE_URL: %w", err)
	}
	migrate.WithServerWarnings(poolConfig, slog.Default())
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return fmt.Errorf("open agentstate database: %w", err)
	}
	defer pool.Close()
	if err := migrate.New(pool, platformmigrations.Files).ApplyAgentState(ctx); err != nil {
		return fmt.Errorf("apply agentstate migrations: %w", err)
	}
	// The worker's narrow role (issue 2966, agentstate 0018): DML on this
	// database's tables only. Unset, the worker keeps this DSN's role.
	workerRole, err := migrate.WorkerRoleFromEnv(os.LookupEnv)
	if err != nil {
		return err
	}
	granted, err := migrate.GrantWorkerRole(ctx, pool, workerRole)
	if err != nil {
		return err
	}
	if workerRole == "" {
		slog.Warn("no worker role configured: the worker connects to the agent-state database as the migrating role; set ELITEA_WORKER_ROLE or ELITEA_WORKER_DATABASE_URL to give it DML on that database only")
	} else {
		slog.Info("worker role granted", "worker_role", workerRole, "objects", granted)
	}
	return nil
}

func exitError(err error) {
	slog.Error("migration failed", "err", err)
	os.Exit(1)
}
