package processedevents

// The sweep against a real PostgreSQL holding the REAL table: elitea-main's
// shared 0067 (gateway.processed_event_ids) and 0456 (the index on
// processed_at) applied as they are, so a rename there fails here. A test
// clock decides what is old. Runs when ELITEA_TEST_DATABASE_URL is set; skips
// otherwise.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/testpg"
)

var databaseSequence atomic.Uint64

const (
	day          = 24 * time.Hour
	migrationDir = "../../../elitea-main/migrations/shared"
)

func newLedgerPool(t *testing.T, withIndex bool) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the dedup ledger retention integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("elitea_processed_events_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), databaseSequence.Add(1))
	quoted := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+quoted); err != nil {
		t.Fatal(err)
	}
	config := admin.Config().Copy()
	config.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), time.Minute)
		defer dropCancel()
		_, _ = admin.Exec(dropCtx, "DROP DATABASE "+quoted+" WITH (FORCE)")
		admin.Close()
	})
	files := []string{"0067_gateway_budget_schema.sql"}
	if withIndex {
		files = append(files, "0456_processed_event_ids_processed_at_index.sql")
	}
	for _, file := range files {
		sql, err := os.ReadFile(filepath.Join(migrationDir, file))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply %s: %v", file, err)
		}
	}
	return pool
}

// seedRows writes n rows of the given age before the clock and returns the
// first id.
func seedRows(t *testing.T, pool *pgxpool.Pool, clock time.Time, n int, age time.Duration) string {
	t.Helper()
	var first string
	if err := pool.QueryRow(context.Background(), `
WITH ins AS (
    INSERT INTO gateway.processed_event_ids (event_id, processed_at)
    SELECT gen_random_uuid(), $2::timestamptz - make_interval(secs => $3::float8) - make_interval(secs => g)
      FROM generate_series(1, $1::int) AS g
    RETURNING event_id, processed_at)
SELECT event_id::text FROM ins ORDER BY processed_at DESC LIMIT 1`, n, clock, age.Seconds()).Scan(&first); err != nil {
		t.Fatalf("seed: %v", err)
	}
	return first
}

func count(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM gateway.processed_event_ids`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func sweeperOn(t *testing.T, store Store, age time.Duration, clock time.Time, cfg Config) *Sweeper {
	t.Helper()
	s, err := New(store, never, streamAge(age, nil), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return clock }
	return s
}

// dedupClaim is the write-back consumer's claim (budgetwriteback dedupSQL):
// a returned row means the event is new, no row means it was applied.
func dedupClaim(pool *pgxpool.Pool, id string) (bool, error) {
	var got string
	err := pool.QueryRow(context.Background(), `INSERT INTO gateway.processed_event_ids (event_id) VALUES ($1)
	ON CONFLICT DO NOTHING RETURNING event_id`, id).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// Rows past the window go and younger ones stay; a delta redelivered inside
// the window is still a duplicate afterwards (the same table, the same key).
func TestSweepDeletesOnlyRowsPastTheWindow(t *testing.T) {
	pool := newLedgerPool(t, true)
	clock := time.Date(2030, 3, 1, 12, 0, 0, 0, time.UTC)
	// Stream of 72h: window 14 days.
	oldID := seedRows(t, pool, clock, 3, 15*day)
	youngID := seedRows(t, pool, clock, 4, 13*day)
	s := sweeperOn(t, pool, 72*time.Hour, clock, Config{Pause: -1})
	stats, err := s.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Deleted != 3 || count(t, pool) != 4 {
		t.Fatalf("deleted %d, left %d; want 3 deleted and 4 left", stats.Deleted, count(t, pool))
	}
	isNew, err := dedupClaim(pool, youngID)
	if err != nil || isNew {
		t.Fatalf("a delta redelivered inside the window: new=%v err=%v; want a duplicate", isNew, err)
	}
	if isNew, err := dedupClaim(pool, oldID); err != nil || !isNew {
		t.Fatalf("a row past the window: new=%v err=%v; the ledger no longer holds it", isNew, err)
	}
	// A longer stream keeps what a 72h stream would have deleted.
	pool2 := newLedgerPool(t, true)
	seedRows(t, pool2, clock, 5, 15*day)
	s = sweeperOn(t, pool2, 10*day, clock, Config{Pause: -1})
	if stats, err := s.Sweep(context.Background()); err != nil || stats.Deleted != 0 || count(t, pool2) != 5 {
		t.Fatalf("stream of 10 days: stats %+v err %v left %d; want the window of 20 days to keep 15 day old rows", stats, err, count(t, pool2))
	}
}

// timingStore records the duration of every statement.
type timingStore struct {
	pool      *pgxpool.Pool
	durations []time.Duration
}

func (s *timingStore) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return s.pool.QueryRow(ctx, sql, args...)
}

func (s *timingStore) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	start := time.Now()
	tag, err := s.pool.Exec(ctx, sql, args...)
	s.durations = append(s.durations, time.Since(start))
	return tag, err
}

// No batch holds its row locks for a second, and the sweep drains a table
// larger than one batch.
func TestNoBatchHoldsItsLocksForASecond(t *testing.T) {
	pool := newLedgerPool(t, true)
	clock := time.Date(2030, 3, 1, 12, 0, 0, 0, time.UTC)
	seedRows(t, pool, clock, 20000, 30*day)
	store := &timingStore{pool: pool}
	s := sweeperOn(t, store, 72*time.Hour, clock, Config{BatchSize: 5000, Pause: -1})
	stats, err := s.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Deleted != 20000 || count(t, pool) != 0 {
		t.Fatalf("deleted %d, left %d; want the table empty", stats.Deleted, count(t, pool))
	}
	if len(store.durations) < 4 {
		t.Fatalf("%d batches; want at least 4 of 5000 rows", len(store.durations))
	}
	for i, d := range store.durations {
		if d >= time.Second {
			t.Errorf("batch %d took %s; a batch must stay under one second", i, d)
		}
	}
}

// Without the index the sweeper deletes nothing; the migration is repeatable
// and leaves an index that was built first as it is.
func TestTheSweeperWaitsForTheIndexAndTheMigrationIsRepeatable(t *testing.T) {
	pool := newLedgerPool(t, false)
	clock := time.Date(2030, 3, 1, 12, 0, 0, 0, time.UTC)
	seedRows(t, pool, clock, 5, 30*day)
	s := sweeperOn(t, pool, 72*time.Hour, clock, Config{Pause: -1})
	stats, err := s.Sweep(context.Background())
	if err != nil || stats.Refused != ReasonNoIndex || count(t, pool) != 5 {
		t.Fatalf("stats %+v err %v left %d; want a refusal and 5 rows left", stats, err, count(t, pool))
	}
	// The index an operator builds first on a very large table.
	if _, err := pool.Exec(context.Background(),
		`CREATE INDEX CONCURRENTLY processed_event_ids_processed_at_idx ON gateway.processed_event_ids (processed_at)`); err != nil {
		t.Fatal(err)
	}
	migration, err := os.ReadFile(filepath.Join(migrationDir, "0456_processed_event_ids_processed_at_index.sql"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := pool.Exec(context.Background(), string(migration)); err != nil {
			t.Fatalf("run %d of the migration: %v", i+1, err)
		}
	}
	var indexes int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_indexes
		WHERE schemaname = 'gateway' AND tablename = 'processed_event_ids' AND indexdef ILIKE '%(processed_at)%'`).Scan(&indexes); err != nil || indexes != 1 {
		t.Fatalf("%d indexes on processed_at (err %v); want exactly one", indexes, err)
	}
	if stats, err := s.Sweep(context.Background()); err != nil || stats.Deleted != 5 {
		t.Fatalf("with the index: stats %+v err %v; want the 5 old rows deleted", stats, err)
	}
}

// An INVALID index, which an interrupted CREATE INDEX CONCURRENTLY leaves, is
// dropped and built again by the migration; IF NOT EXISTS alone would accept
// it and the sweeper would refuse for ever.
func TestTheMigrationRebuildsAnInvalidIndex(t *testing.T) {
	pool := newLedgerPool(t, false)
	ctx := context.Background()
	if _, err := pool.Exec(ctx,
		`CREATE INDEX processed_event_ids_processed_at_idx ON gateway.processed_event_ids (processed_at)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE pg_index SET indisvalid = false WHERE indexrelid = 'gateway.processed_event_ids_processed_at_idx'::regclass`); err != nil {
		t.Skipf("the test role cannot mark an index invalid: %v", err)
	}
	migration, err := os.ReadFile(filepath.Join(migrationDir, "0456_processed_event_ids_processed_at_index.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		t.Fatalf("migration: %v", err)
	}
	var valid bool
	if err := pool.QueryRow(ctx,
		`SELECT indisvalid FROM pg_index WHERE indexrelid = 'gateway.processed_event_ids_processed_at_idx'::regclass`).Scan(&valid); err != nil || !valid {
		t.Fatalf("index valid=%v err=%v; want it rebuilt valid", valid, err)
	}
}
