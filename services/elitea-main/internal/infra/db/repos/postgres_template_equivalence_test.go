package repos

// What this file exists to catch.
//
// Every migrated test in this package now receives a database that PostgreSQL
// copied from a template (#425). The template is cheap. It is also a second
// source of truth, and a second source of truth can drift. A test database
// that no longer matches what a deployment applies is worse than a slow one:
// the suite stays green while production diverges.
//
// So this test builds one database on its own — CREATE DATABASE, then the whole
// ledgered corpus and the conversion in place (dbtest.BuildConverted) — and one
// database from the template. It then reads both catalogs and
// compares them line for line.
//
// The comparison covers the schema, not a row count: every schema, column with
// its type, nullability, default, identity and generation, every constraint
// definition, every index definition, every sequence with its parameters and
// current value, every view definition, every routine definition, every
// trigger definition, every user type with its enum labels, and every
// extension. It then compares the migration ledger itself: the scope, version,
// name, and SHA-256 checksum of every applied migration.
//
// Break the template path and this test fails. Point the template at a
// captured dump instead of the corpus and this test fails as soon as the dump
// lags one migration.

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

func TestPostgresTemplateDatabaseMatchesMigrationReplay(t *testing.T) {
	databaseURL := postgresIntegrationURL()
	if databaseURL == "" {
		t.Skipf("set %s to run the PostgreSQL 16-18 service-integration test", postgresIntegrationDatabaseURL)
	}
	ctx, cancel := context.WithTimeout(context.Background(), postgresIntegrationDeadline)
	defer cancel()

	adminConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse %s: %v", postgresIntegrationDatabaseURL, err)
	}
	adminConfig.MaxConns = 4
	adminPool, err := pgxpool.NewWithConfig(ctx, adminConfig)
	if err != nil {
		t.Fatalf("open PostgreSQL admin pool: %v", err)
	}
	t.Cleanup(adminPool.Close)

	buildCtx, buildCancel := dbtest.BuildContext(context.Background())
	template, err := dbtest.EnsureTemplate(buildCtx, adminPool, postgresIntegrationSpec())
	buildCancel()
	if err != nil {
		t.Fatalf("build the PostgreSQL integration template: %v", err)
	}
	replayedPool := replayedEquivalencePool(t, adminPool, adminConfig)
	copiedPool := copiedEquivalencePool(t, adminPool, adminConfig, template)

	replayed := dbtest.ReadSchemaSnapshot(t, replayedPool)
	copied := dbtest.ReadSchemaSnapshot(t, copiedPool)

	if len(replayed) != len(dbtest.SchemaProbes) || len(copied) != len(dbtest.SchemaProbes) {
		t.Fatalf("snapshot sizes: replayed=%d copied=%d probes=%d",
			len(replayed), len(copied), len(dbtest.SchemaProbes))
	}
	for _, probe := range dbtest.SchemaProbes {
		replayedLines := replayed[probe.Name]
		copiedLines := copied[probe.Name]
		t.Logf("probe %q: %d line(s)", probe.Name, len(replayedLines))
		if probe.MustFind && len(replayedLines) == 0 {
			t.Errorf("probe %q read nothing from the replayed database", probe.Name)
			continue
		}
		if difference := dbtest.FirstDifference(replayedLines, copiedLines); difference != "" {
			t.Errorf("probe %q differs between the replayed database and the template copy:\n%s",
				probe.Name, difference)
		}
	}

	// A comparison that reports "no difference" is only evidence when it can
	// report a difference. Change one column in the copy and read the same
	// probes again. Without this step a broken probe would read the same empty
	// result from both databases and look like proof of equivalence.
	t.Run("the comparison detects a schema change", func(t *testing.T) {
		mutateCtx, mutateCancel := context.WithTimeout(context.Background(), postgresIntegrationDeadline)
		defer mutateCancel()
		if _, err := copiedPool.Exec(mutateCtx,
			`ALTER TABLE elitea_runtime.execution_jobs ADD COLUMN template_drift_probe INTEGER`); err != nil {
			t.Fatalf("change the copied database: %v", err)
		}
		mutated := dbtest.ReadSchemaSnapshot(t, copiedPool)
		if dbtest.FirstDifference(replayed["columns"], mutated["columns"]) == "" {
			t.Fatalf("the columns probe reports no difference after an added column")
		}
	})
}

// replayedEquivalencePool builds a database the way the template was built, on
// its own: a plain CREATE DATABASE, then the migrations and the conversion in
// place (dbtest.BuildConverted), with no template involved.
func replayedEquivalencePool(t *testing.T, adminPool *pgxpool.Pool, adminConfig *pgxpool.Config) *pgxpool.Pool {
	t.Helper()
	ctx, cancel := dbtest.BuildContext(context.Background())
	defer cancel()

	name := fmt.Sprintf("elitea_eq_replay_%d_%d", os.Getpid(), time.Now().UnixNano())
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatalf("create replayed comparison database: %v", err)
	}
	// The pool opens after the build, so that nothing holds the database while
	// the command works on it; the drop is registered first.
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), postgresIntegrationDeadline)
		defer dropCancel()
		_, _ = adminPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	})
	if err := dbtest.BuildConverted(ctx, adminPool, name); err != nil {
		t.Fatalf("build the replayed comparison database: %v", err)
	}
	return openEquivalencePool(t, adminPool, adminConfig, name)
}

// copiedEquivalencePool builds a database the way every migrated test now
// does: one CREATE DATABASE ... TEMPLATE.
func copiedEquivalencePool(t *testing.T, adminPool *pgxpool.Pool, adminConfig *pgxpool.Config, template string) *pgxpool.Pool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), postgresIntegrationDeadline)
	defer cancel()

	name := fmt.Sprintf("elitea_eq_copy_%d_%d", os.Getpid(), time.Now().UnixNano())
	if err := dbtest.CreateFromTemplate(ctx, adminPool, template, name); err != nil {
		t.Fatalf("copy the template into the comparison database: %v", err)
	}
	return openEquivalencePool(t, adminPool, adminConfig, name)
}

func openEquivalencePool(t *testing.T, adminPool *pgxpool.Pool, adminConfig *pgxpool.Config, name string) *pgxpool.Pool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), postgresIntegrationDeadline)
	defer cancel()

	config := adminConfig.Copy()
	config.ConnConfig.Database = name
	config.MinConns = 0
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open comparison database %s: %v", name, err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), postgresIntegrationDeadline)
		defer dropCancel()
		if _, err := adminPool.Exec(dropCtx,
			"DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Errorf("drop comparison database %s: %v", name, err)
		}
	})
	return pool
}
