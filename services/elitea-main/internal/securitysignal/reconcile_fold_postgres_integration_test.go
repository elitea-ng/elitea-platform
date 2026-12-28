package securitysignal

// Reconcile after a lost folded message (ADR-0058 E1.20b, issue 2653): the
// refused rows of one gateway fold bucket share the bucket's event id, and
// reconcile rebuilds them as ONE signal whose count is the number of rows,
// across reconcile pages, so a lost message is not counted N times and the
// reconciled counter moves once per bucket. An overflow bucket (rows of
// several users or projects under one id) names neither. Runs when
// ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestReconcileRebuildsALostFoldedMessageAsOneSignalWithItsCount(t *testing.T) {
	pool := newLedgerPool(t, 8)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	clock := &reconcileClock{now: now}
	old := now.Add(-10 * time.Minute)

	// One bucket of 250 refusals (more than a reconcile page of 200), and an
	// overflow bucket of 3 refusals in two projects.
	const bucketRows = 250
	bucket, overflow := reconcileID(100), reconcileID(101)
	for n := range bucketRows {
		insertRefusal(t, pool, old.Add(time.Duration(n)*time.Millisecond), bucket, 120, 429, "rate_limit_error")
	}
	for n, project := range []int{121, 122, 122} {
		insertRefusal(t, pool, old.Add(time.Duration(n)*time.Millisecond), overflow, project, 429, "rate_limit_error")
	}

	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	r := newTestReconciler(t, pool, ing, clock)
	var backfilled int
	for range 3 {
		round, err := r.RunOnce(ctx)
		if err != nil {
			t.Fatal(err)
		}
		backfilled += round.Backfilled
		clock.add(time.Minute)
	}
	if backfilled != 2 {
		t.Fatalf("reconcile backfilled %d signals over three rounds, want 2 (one per bucket)", backfilled)
	}
	if got := ing.Metrics().reconciled.Load(); got != 2 {
		t.Fatalf("reconciled counter %d, want 2: a lost folded message is one reconciled signal", got)
	}
	countOf := func(id string) (count int64, partition string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT COALESCE((convert_from(canonical, 'UTF8')::jsonb #>> '{signal,count}')::bigint, 1), partition
			FROM elitea_runtime.security_signals WHERE event_id = $1::uuid AND `+reconciledSQL, id).Scan(&count, &partition); err != nil {
			t.Fatalf("the reconciled signal of %s: %v", id, err)
		}
		return count, partition
	}
	if c, p := countOf(bucket); c != bucketRows || p != PartitionFor(objectids.ProjectIDFromTestNumber(uint64(120))) {
		t.Fatalf("the bucket's reconciled signal counts %d in partition %s, want %d in %s", c, p, bucketRows, PartitionFor(objectids.ProjectIDFromTestNumber(uint64(120))))
	}
	if c, p := countOf(overflow); c != 3 || p != PartitionFor(objectids.ProjectIDFromTestNumber(uint64(0))) {
		t.Fatalf("the overflow bucket's reconciled signal counts %d in partition %s, want 3 in %s (no project)", c, p, PartitionFor(objectids.ProjectIDFromTestNumber(uint64(0))))
	}
	if n := countSignals(t, pool, `signal_type = 'resource.rate_limited'`); n != 2 {
		t.Fatalf("%d rate-limit ledger rows, want 2", n)
	}
}

// insertTimedRefusal is a refused row of user 7 in project that started at
// start and ended at end (duration_ms).
func insertTimedRefusal(t *testing.T, pool *pgxpool.Pool, project int, start, end time.Time, eventID string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO gateway.llm_request_logs
		(occurred_at, duration_ms, project_id, user_id, route, method, status, error_code, event_id)
		VALUES ($1, $2, $3, '00000000-0000-0000-0000-000000000007', '/llm/v1/chat/completions', 'POST', 429, 'rate_limit_error', $4::uuid)`,
		start, end.Sub(start).Milliseconds(), testProjectOf(project), eventID); err != nil {
		t.Fatal(err)
	}
}

// A bucket's rows end within its second, but a slow upload STARTS a row
// long before: the count still holds it. A bucket whose last row ended
// inside the grace is left for a later round, so its count is never taken
// while rows may still be written.
func TestReconcileCountsASlowUploadAndWaitsForAYoungBucket(t *testing.T) {
	pool := newLedgerPool(t, 8)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	clock := &reconcileClock{now: now}

	// Bucket A, decided 10 minutes ago: 3 rows started within the second,
	// one row started 8 minutes before its refusal (more than any page
	// margin on occurred_at alone).
	decided := now.Add(-10 * time.Minute)
	a := reconcileID(200)
	insertTimedRefusal(t, pool, 120, decided.Add(-8*time.Minute), decided.Add(300*time.Millisecond), a)
	for n := range 3 {
		insertTimedRefusal(t, pool, 120, decided.Add(time.Duration(n)*10*time.Millisecond), decided.Add(time.Duration(n)*10*time.Millisecond+5), a)
	}
	// Bucket B (another project, so the two never share a coalescing
	// window), decided 30 seconds ago (inside the grace) by requests that
	// started 5 minutes ago: young.
	b := reconcileID(201)
	for range 2 {
		insertTimedRefusal(t, pool, 121, now.Add(-5*time.Minute), now.Add(-30*time.Second), b)
	}

	// Pages of one row: the page that meets bucket A holds only its slow
	// row, whose start is minutes before the others'.
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	r, err := NewReconciler(ReconcileConfig{DB: pool, Ingester: ing, Window: 24 * time.Hour, Now: clock.Now, PageSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	countOf := func(id string) (int64, bool) {
		t.Helper()
		var c int64
		err := pool.QueryRow(ctx, `SELECT COALESCE((convert_from(canonical, 'UTF8')::jsonb #>> '{signal,count}')::bigint, 1)
			FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, id).Scan(&c)
		return c, err == nil
	}
	if c, ok := countOf(a); !ok || c != 4 {
		t.Fatalf("bucket A rebuilt with count %d (found %v), want 4 including the slow upload", c, ok)
	}
	if _, ok := countOf(b); ok {
		t.Fatal("a bucket whose last row ended inside the grace was rebuilt")
	}
	// Later, past the grace, a full pass rebuilds it with its whole count.
	clock.add(7 * time.Hour)
	for range 3 {
		if _, err := r.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if c, ok := countOf(b); !ok || c != 2 {
		t.Fatalf("bucket B rebuilt with count %d (found %v) after the grace, want 2", c, ok)
	}
}
