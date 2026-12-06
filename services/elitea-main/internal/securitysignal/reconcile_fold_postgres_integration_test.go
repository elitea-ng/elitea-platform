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
	if c, p := countOf(bucket); c != bucketRows || p != PartitionFor(120) {
		t.Fatalf("the bucket's reconciled signal counts %d in partition %s, want %d in %s", c, p, bucketRows, PartitionFor(120))
	}
	if c, p := countOf(overflow); c != 3 || p != PartitionFor(0) {
		t.Fatalf("the overflow bucket's reconciled signal counts %d in partition %s, want 3 in %s (no project)", c, p, PartitionFor(0))
	}
	if n := countSignals(t, pool, `signal_type = 'resource.rate_limited'`); n != 2 {
		t.Fatalf("%d rate-limit ledger rows, want 2", n)
	}
}
