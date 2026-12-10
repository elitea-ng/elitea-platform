package db

// The dev bootstrap (RunMigrations) on a dump-loaded database, whose tenant
// schemas make it skip the baseline set: every vault reader selects
// centry.secrets_key.key_id (issue 2956), so shared 0367 must be applied
// anyway, and the stored rows must be left as they are.

import (
	"context"
	"testing"
	"time"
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
