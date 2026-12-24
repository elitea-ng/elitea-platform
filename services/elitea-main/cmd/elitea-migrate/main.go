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
	var projectID string
	var allTenants bool
	var agentState bool
	flag.StringVar(&projectID, "tenant-project", "", "apply tenant history for this project (its GUID) after the shared history")
	flag.BoolVar(&allTenants, "all-tenants", false, "apply tenant history for every existing legacy project after the shared history")
	flag.BoolVar(&agentState, "agentstate", false, "apply only the native agent history to AGENTSTATE_DATABASE_URL")
	var guidStatus bool
	flag.BoolVar(&guidStatus, "guid-status", false, "print the state of the GUIDs of all objects as JSON, change nothing, and exit 3 when it is not complete")
	flag.Parse()
	if projectID != "" && allTenants {
		exitError(fmt.Errorf("-tenant-project and -all-tenants are mutually exclusive"))
	}
	if agentState && (projectID != "" || allTenants) {
		exitError(fmt.Errorf("-agentstate cannot be combined with tenant migration flags"))
	}

	if guidStatus {
		if projectID != "" || allTenants || agentState {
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

	if err := applyMainMigrations(ctx, pool, mainMigrationOptions{
		Lookup: os.LookupEnv, AppRole: appRole, ProjectID: projectID, AllTenants: allTenants, Log: slog.Default(),
	}); err != nil {
		exitError(err)
	}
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
	return applyAgentStateMigrations(ctx, pool, os.LookupEnv)
}

// applyAgentStateMigrations runs the agent-state history on the pool's database
// and gives the worker role its rights. The pool names the database: the
// original, or the copy that the upgrade works on.
func applyAgentStateMigrations(ctx context.Context, pool *pgxpool.Pool, lookup func(string) (string, bool)) error {
	if err := migrate.New(pool, platformmigrations.Files).ApplyAgentState(ctx); err != nil {
		return fmt.Errorf("apply agentstate migrations: %w", err)
	}
	// The worker's narrow role (issue 2966, agentstate 0018): DML on this
	// database's tables only. Unset, the worker keeps this DSN's role.
	workerRole, err := migrate.WorkerRoleFromEnv(lookup)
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
