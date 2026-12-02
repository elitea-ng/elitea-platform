package migrations_test

// Shared 0296 (issue 2329, ADR-0058 E0.5a): the coalescing windows and the
// notice reference index. It applies through the ledgered runner on a
// database at the previous head, and on an empty database with the ledger
// it references; each time a second apply changes nothing. The write path is
// tested in internal/securitysignal.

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
	signalCoalescingFile      = "0296_security_signal_coalescing.sql"
	signalCoalescingMigration = "shared/" + signalCoalescingFile
)

func TestSecuritySignalCoalescingAppliesAtTheHeadAndOnAnEmptyDatabase(t *testing.T) {
	for name, build := range map[string]func(*testing.T) *pgxpool.Pool{
		"previous head, ledgered runner": func(t *testing.T) *pgxpool.Pool {
			pool := newEmptyDatabase(t)
			applyBootstrapSchema(t, pool)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if err := migrate.New(pool, withoutFile{FS: migrations.Files, hidden: signalCoalescingFile}).ApplyShared(ctx); err != nil {
				t.Fatalf("apply the shared corpus without %s: %v", signalCoalescingFile, err)
			}
			var present bool
			queryRow(t, pool, `SELECT to_regclass('elitea_runtime.security_signal_windows') IS NOT NULL`, &present)
			if present {
				t.Fatal("the windows table exists before 0296")
			}
			if err := migrate.New(pool, migrations.Files).ApplyShared(ctx); err != nil {
				t.Fatalf("apply 0296 through the runner: %v", err)
			}
			return pool
		},
		"empty database, ledgered runner": func(t *testing.T) *pgxpool.Pool {
			// Nothing but the ledger 0296 references, and 0296.
			pool := newEmptyDatabase(t)
			corpus := fstest.MapFS{}
			for _, f := range []string{signalLedgerMigration, signalCoalescingMigration} {
				body, err := fs.ReadFile(migrations.Files, f)
				if err != nil {
					t.Fatal(err)
				}
				corpus[f] = &fstest.MapFile{Data: body}
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := migrate.New(pool, corpus).ApplyShared(ctx); err != nil {
				t.Fatalf("apply 0294 and 0296 through the runner: %v", err)
			}
			return pool
		},
	} {
		t.Run(name, func(t *testing.T) {
			pool := build(t)
			ctx := context.Background()
			before := coalescingShape(t, pool)
			if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.security_signal_heads (partition) VALUES ('3');
INSERT INTO elitea_runtime.security_signals
    (partition, epoch, partition_seq, event_id, project_id, signal_type, category, severity,
     occurred_at, canonical, prev_hash, hash)
VALUES ('3', 1, 1, gen_random_uuid(), 3, 'access.authz_denied', 'access', 'low', now(), '{}'::bytea,
        decode(repeat('00', 32), 'hex'), decode(repeat('11', 32), 'hex'));
INSERT INTO elitea_runtime.security_signal_windows
    (window_key, window_start, window_end, partition, project_id, signal_type, first_event_id, first_seen, last_seen)
VALUES ('k1:ab', '2026-12-02T09:00:00Z', '2026-12-02T09:01:00Z', '3', 3, 'access.authz_denied',
        gen_random_uuid(), now(), now());
INSERT INTO elitea_runtime.security_signal_references (reference, window_id, created_at)
SELECT gen_random_uuid(), id, now() FROM elitea_runtime.security_signal_windows;
INSERT INTO elitea_runtime.security_signal_references (reference, signal_id, created_at)
SELECT gen_random_uuid(), id, now() FROM elitea_runtime.security_signals`); err != nil {
				t.Fatalf("insert rows: %v", err)
			}
			execMigrationFile(t, pool, signalCoalescingMigration)
			if after := coalescingShape(t, pool); after != before {
				t.Fatalf("a second apply changed the shape:\n%s\n---\n%s", before, after)
			}
			for check, stmt := range map[string]string{
				"a second window of one key and start": `
INSERT INTO elitea_runtime.security_signal_windows
    (window_key, window_start, window_end, partition, project_id, signal_type, first_event_id, first_seen, last_seen)
VALUES ('k1:ab', '2026-12-02T09:00:00Z', '2026-12-02T09:01:00Z', '3', 3, 'access.authz_denied', gen_random_uuid(), now(), now())`,
				"a window of another partition than its project": `
INSERT INTO elitea_runtime.security_signal_windows
    (window_key, window_start, window_end, partition, project_id, signal_type, first_event_id, first_seen, last_seen)
VALUES ('k1:cd', '2026-12-02T09:00:00Z', '2026-12-02T09:01:00Z', '4', 3, 'access.authz_denied', gen_random_uuid(), now(), now())`,
				"more than 20 folded ids": `
UPDATE elitea_runtime.security_signal_windows
   SET folded_event_ids = ARRAY(SELECT gen_random_uuid() FROM generate_series(1, 21))`,
				"a reference to two targets": `
INSERT INTO elitea_runtime.security_signal_references (reference, signal_id, window_id, created_at)
SELECT gen_random_uuid(), s.id, w.id, now() FROM elitea_runtime.security_signals s, elitea_runtime.security_signal_windows w`,
				"a reference to nothing": `
INSERT INTO elitea_runtime.security_signal_references (reference, created_at) VALUES (gen_random_uuid(), now())`,
			} {
				if _, err := pool.Exec(ctx, stmt); err == nil {
					t.Fatalf("%s was accepted", check)
				}
			}
			// A deleted window takes its references with it.
			if _, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.security_signal_windows`); err != nil {
				t.Fatal(err)
			}
			var references int
			queryRow(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_references WHERE window_id IS NOT NULL`, &references)
			if references != 0 {
				t.Fatalf("%d references of a deleted window remain", references)
			}
		})
	}
}

// coalescingShape is the two tables' columns, constraints and indexes.
func coalescingShape(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var shape string
	queryRow(t, pool, `
SELECT string_agg(line, E'\n' ORDER BY line) FROM (
    SELECT 'column ' || table_name || '.' || column_name || ' ' || data_type || ' ' || is_nullable || ' ' || coalesce(column_default, '') AS line
      FROM information_schema.columns
     WHERE table_schema = 'elitea_runtime' AND table_name IN ('security_signal_windows', 'security_signal_references')
    UNION ALL
    SELECT 'constraint ' || conname || ' ' || pg_get_constraintdef(oid)
      FROM pg_constraint
     WHERE conrelid IN ('elitea_runtime.security_signal_windows'::regclass, 'elitea_runtime.security_signal_references'::regclass)
    UNION ALL
    SELECT 'index ' || indexdef FROM pg_indexes
     WHERE schemaname = 'elitea_runtime' AND tablename IN ('security_signal_windows', 'security_signal_references')
) shape`, &shape)
	return shape
}
