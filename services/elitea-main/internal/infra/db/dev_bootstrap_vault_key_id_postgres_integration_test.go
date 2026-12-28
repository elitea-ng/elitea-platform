package db

// The dev bootstrap (RunMigrations) on a dump-loaded database, whose tenant
// schemas make it skip the baseline set: every vault reader selects
// centry.secrets_key.key_id (issue 2956), so shared 0367 must be applied
// anyway, and the stored rows must be left as they are.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
)

func TestDevBootstrapAddsTheVaultKeyIDColumnToADumpLoadedDatabase(t *testing.T) {
	pool := newDevBootstrapPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// A dump of the release before: a tenant schema and a key row, no key_id.
	if _, err := pool.Exec(ctx, `
CREATE SCHEMA p_1;
CREATE SCHEMA centry;
CREATE TABLE centry.secrets_key (id text PRIMARY KEY, data bytea NOT NULL);
INSERT INTO centry.secrets_key (id, data) VALUES ('project-1', 'wrapped');
`); err != nil {
		t.Fatalf("seed the dump: %v", err)
	}
	if err := RunMigrations(ctx, pool); err != nil {
		t.Fatalf("dev bootstrap RunMigrations: %v", err)
	}
	var kid *string
	var data []byte
	if err := pool.QueryRow(ctx, `SELECT key_id, data FROM centry.secrets_key WHERE id = 'project-1'`).Scan(&kid, &data); err != nil {
		t.Fatalf("read key_id after the dev bootstrap (add 0367 to dumpGuardExemptMigrations): %v", err)
	}
	if kid != nil || string(data) != "wrapped" {
		t.Fatalf("the stored row changed: key_id %v, data %q; want NULL and the row as dumped", kid, data)
	}
	// Idempotent: the bootstrap runs on every dev start.
	if err := RunMigrations(ctx, pool); err != nil {
		t.Fatalf("second dev bootstrap: %v", err)
	}
}

// newDevBootstrapPool opens a throwaway, empty database for RunMigrations (the unversioned
// legacy-era bootstrap, which no server path calls any more: its result is a catalog of
// numbers).
func newDevBootstrapPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	const environment = "ELITEA_TEST_DATABASE_URL"
	databaseURL := testpg.DSN(os.Getenv(environment))
	if databaseURL == "" {
		t.Skipf("set %s to run the PostgreSQL dev-bootstrap integration test", environment)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open admin pool: %v", err)
	}
	defer adminPool.Close()

	databaseName := fmt.Sprintf("elitea_dev_bootstrap_%d_%d", os.Getpid(), time.Now().UnixNano())
	quoted := pgx.Identifier{databaseName}.Sanitize()
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+quoted); err != nil {
		t.Fatalf("create isolated database: %v", err)
	}

	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse %s: %v", environment, err)
	}
	config.ConnConfig.Database = databaseName
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open isolated pool: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		// 120 s, not the old 20 s to 30 s. This DROP queues behind the
		// CREATE DATABASE calls of every package that `go test ./...` runs at
		// the same time, so the wait is server load and not a hang. Two full
		// runs failed here with "drop isolated ... database: timeout" (#409).
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		dropPool, dropErr := pgxpool.New(dropCtx, databaseURL)
		if dropErr != nil {
			return
		}
		defer dropPool.Close()
		if _, err := dropPool.Exec(dropCtx,
			"DROP DATABASE IF EXISTS "+quoted+" WITH (FORCE)"); err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("drop isolated database: %v", err)
		}
	})
	return pool
}
