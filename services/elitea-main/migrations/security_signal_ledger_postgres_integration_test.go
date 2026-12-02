package migrations_test

// Shared 0294 (issue 2326, ADR-0058 E0.2): the security signal ledger. It
// applies through the ledgered runner on a database at the previous head,
// and on an empty database; each time a second apply changes nothing, and a
// delete guard that a later migration replaced is not put back.
// The ledger's behaviour is tested in internal/securitysignal.

import (
	"context"
	"io/fs"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	signalLedgerFile      = "0294_security_signal_ledger.sql"
	signalLedgerMigration = "shared/" + signalLedgerFile
)

func TestSecurityLedgerAppliesAtTheHeadAndOnAnEmptyDatabase(t *testing.T) {
	for name, build := range map[string]func(*testing.T) *pgxpool.Pool{
		"previous head, ledgered runner": func(t *testing.T) *pgxpool.Pool {
			pool := newEmptyDatabase(t)
			applyBootstrapSchema(t, pool)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			// 0296 references the ledger, so it is held back with it.
			corpus := withoutFile{FS: withoutFile{FS: migrations.Files, hidden: signalCoalescingFile}, hidden: signalLedgerFile}
			if err := migrate.New(pool, corpus).ApplyShared(ctx); err != nil {
				t.Fatalf("apply the shared corpus without %s: %v", signalLedgerFile, err)
			}
			var present bool
			queryRow(t, pool, `SELECT to_regclass('elitea_runtime.security_signals') IS NOT NULL`, &present)
			if present {
				t.Fatal("the ledger exists before 0294")
			}
			if err := migrate.New(pool, migrations.Files).ApplyShared(ctx); err != nil {
				t.Fatalf("apply 0294 through the runner: %v", err)
			}
			return pool
		},
		"empty database, ledgered runner": func(t *testing.T) *pgxpool.Pool {
			// A database with nothing in it, and a corpus of this one file:
			// 0294 needs no earlier migration.
			pool := newEmptyDatabase(t)
			body, err := fs.ReadFile(migrations.Files, signalLedgerMigration)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := migrate.New(pool, fstest.MapFS{signalLedgerMigration: {Data: body}}).ApplyShared(ctx); err != nil {
				t.Fatalf("apply 0294 alone through the runner: %v", err)
			}
			return pool
		},
	} {
		t.Run(name, func(t *testing.T) {
			pool := build(t)
			ctx := context.Background()
			before := ledgerShape(t, pool)
			if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.security_signal_heads (partition) VALUES ('3');
INSERT INTO elitea_runtime.security_signals
    (partition, epoch, partition_seq, event_id, project_id, signal_type, category, severity,
     occurred_at, canonical, prev_hash, hash)
VALUES ('3', 1, 1, gen_random_uuid(), 3, 'access.authz_denied', 'access', 'low', now(), '{}'::bytea,
        decode(repeat('00', 32), 'hex'), decode(repeat('11', 32), 'hex'))`); err != nil {
				t.Fatalf("insert a row: %v", err)
			}
			// A later story replaces the delete seam; re-applying 0294 must
			// not put the refuse-all body back.
			if _, err := pool.Exec(ctx, `
CREATE OR REPLACE FUNCTION elitea_runtime.security_signal_row_deletable(p_partition text, p_epoch bigint)
RETURNS boolean LANGUAGE sql STABLE AS 'SELECT p_epoch = 99'`); err != nil {
				t.Fatal(err)
			}
			execMigrationFile(t, pool, signalLedgerMigration)
			if after := ledgerShape(t, pool); after != before {
				t.Fatalf("a second apply changed the shape:\n%s\n---\n%s", before, after)
			}
			var rows int
			var replaced bool
			queryRow(t, pool, `SELECT (SELECT count(*) FROM elitea_runtime.security_signals),
			                          elitea_runtime.security_signal_row_deletable('3', 99)`, &rows, &replaced)
			if rows != 1 || !replaced {
				t.Fatalf("after a re-apply: %d rows, replaced guard kept %v", rows, replaced)
			}
			// The partition and category checks hold.
			for check, values := range map[string][2]string{
				"partition is not the project":   {"'4'", "'access'"},
				"category is not the type's own": {"'3'", "'content'"},
			} {
				if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.security_signals
    (partition, epoch, partition_seq, event_id, project_id, signal_type, category, severity,
     occurred_at, canonical, prev_hash, hash)
VALUES (`+values[0]+`, 1, 2, gen_random_uuid(), 3, 'access.authz_denied', `+values[1]+`, 'low', now(), '{}'::bytea,
        decode(repeat('00', 32), 'hex'), decode(repeat('11', 32), 'hex'))`); err == nil {
					t.Fatalf("a row whose %s was accepted", check)
				}
			}
		})
	}
}

// ledgerShape is the ledger's columns, constraints, indexes and triggers.
func ledgerShape(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var shape string
	queryRow(t, pool, `
SELECT string_agg(line, E'\n' ORDER BY line) FROM (
    SELECT 'column ' || table_name || '.' || column_name || ' ' || data_type || ' ' || is_nullable || ' ' || coalesce(column_default, '') AS line
      FROM information_schema.columns
     WHERE table_schema = 'elitea_runtime' AND table_name IN ('security_signals', 'security_signal_heads')
    UNION ALL
    SELECT 'constraint ' || conname || ' ' || pg_get_constraintdef(oid)
      FROM pg_constraint
     WHERE conrelid IN ('elitea_runtime.security_signals'::regclass, 'elitea_runtime.security_signal_heads'::regclass)
    UNION ALL
    SELECT 'index ' || indexdef FROM pg_indexes
     WHERE schemaname = 'elitea_runtime' AND tablename IN ('security_signals', 'security_signal_heads')
    UNION ALL
    SELECT 'trigger ' || tgname || ' ' || pg_get_triggerdef(oid)
      FROM pg_trigger WHERE tgrelid = 'elitea_runtime.security_signals'::regclass AND NOT tgisinternal
) shape`, &shape)
	return shape
}
