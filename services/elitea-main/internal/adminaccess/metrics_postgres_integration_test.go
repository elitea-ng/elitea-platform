package adminaccess_test

// The elevation gauge on the real ledger (ADR-0059 R2.10a, issue 2524): it is
// computed from PostgreSQL at scrape time, so an elevation that ran out reads
// as inactive with no reconciler pass, and two replicas report one value.

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

func gaugeAt(t *testing.T, metrics *adminaccess.BreakGlassMetrics) int64 {
	t.Helper()
	active, err := metrics.ActiveElevations(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := metrics.WriteTextContext(t.Context(), &b); err != nil {
		t.Fatal(err)
	}
	if want := adminaccess.MetricElevationsActive + " " + strconv.FormatInt(active, 10) + "\n"; !strings.Contains(b.String(), want) {
		t.Fatalf("the exposition does not carry %q:\n%s", want, b.String())
	}
	return active
}

// 1 with one active elevation, 0 after its end; and, for a second one, 0
// one second after its expiry with no reconciler pass.
func TestTheElevationGaugeIsComputedFromTheLedger(t *testing.T) {
	pool := newElevationDatabase(t)
	clock := elevationClock.Add(time.Minute)
	metrics := adminaccess.NewBreakGlassMetrics(pool).WithClock(func() time.Time { return clock })
	if got := gaugeAt(t, metrics); got != 0 {
		t.Fatalf("an empty ledger: %d, want 0", got)
	}

	ended := startElevation(t, pool, seededStart(t, pool))
	if got := gaugeAt(t, metrics); got != 1 {
		t.Fatalf("one active elevation: %d, want 1", got)
	}
	if _, changed := endElevation(t, pool, adminaccess.ElevationEnd{
		ID: ended.ID, At: clock, Reason: adminaccess.ElevationEndHolder,
	}); !changed {
		t.Fatal("the end changed nothing")
	}
	if got := gaugeAt(t, metrics); got != 0 {
		t.Fatalf("after its end: %d, want 0", got)
	}

	expiring := startElevation(t, pool, seededStart(t, pool))
	if got := gaugeAt(t, metrics); got != 1 {
		t.Fatalf("a second active elevation: %d, want 1", got)
	}
	clock = expiring.ExpiresAt.Add(time.Second)
	if got := gaugeAt(t, metrics); got != 0 {
		t.Fatalf("one second after its expiry, no reconciler pass: %d, want 0", got)
	}
	if read := readElevation(t, pool, expiring.ID); !read.EndedAt.IsZero() {
		t.Fatal("premise: something ended the expired elevation in the ledger")
	}
}

// Two collectors on one database (two replicas) report the same value.
func TestTwoReplicasReportTheSameElevationGauge(t *testing.T) {
	pool := newElevationDatabase(t)
	clock := func() time.Time { return elevationClock.Add(time.Minute) }
	startElevation(t, pool, seededStart(t, pool))
	startElevation(t, pool, seededStart(t, pool))
	first := adminaccess.NewBreakGlassMetrics(pool).WithClock(clock)
	second := adminaccess.NewBreakGlassMetrics(pool).WithClock(clock)
	a, b := gaugeAt(t, first), gaugeAt(t, second)
	if a != 2 || a != b {
		t.Fatalf("replica one reports %d, replica two %d; want 2 on both", a, b)
	}
}

// The overdue gauge on the real ledger (R2.10b, issue 2605): 0 while an
// ended elevation's review is inside its review time, 1 one second past it,
// with no reconciler pass, and 0 again once the review is recorded. Two
// replicas report the same value.
func TestTheOverdueGaugeIsComputedFromTheLedger(t *testing.T) {
	pool := newElevationDatabase(t)
	clock := elevationClock.Add(time.Minute)
	times := func(context.Context) (time.Duration, time.Duration, error) {
		return 72 * time.Hour, 24 * time.Hour, nil
	}
	metrics := adminaccess.NewBreakGlassMetrics(pool).WithReviewTimes(times).
		WithClock(func() time.Time { return clock })
	other := adminaccess.NewBreakGlassMetrics(pool).WithReviewTimes(times).
		WithClock(func() time.Time { return clock })
	overdue := func() int64 {
		t.Helper()
		got, err := metrics.OverdueReviews(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if second, err := other.OverdueReviews(t.Context()); err != nil || second != got {
			t.Fatalf("replica two reports %d (%v), replica one %d", second, err, got)
		}
		var b strings.Builder
		if err := metrics.WriteTextContext(t.Context(), &b); err != nil {
			t.Fatal(err)
		}
		if want := adminaccess.MetricElevationReviewsOverdue + " " + strconv.FormatInt(got, 10) + "\n"; !strings.Contains(b.String(), want) {
			t.Fatalf("the exposition does not carry %q:\n%s", want, b.String())
		}
		return got
	}

	elevation := startElevation(t, pool, seededStart(t, pool))
	if got := overdue(); got != 0 {
		t.Fatalf("an active elevation: %d overdue, want 0", got)
	}
	ended, changed := endElevation(t, pool, adminaccess.ElevationEnd{
		ID: elevation.ID, At: clock, Reason: adminaccess.ElevationEndHolder,
	})
	if !changed || ended.ReviewState != adminaccess.ElevationReviewPending {
		t.Fatalf("premise: the end left the review state %q (changed %v)", ended.ReviewState, changed)
	}
	clock = ended.EndedAt.Add(72 * time.Hour).Add(-time.Second)
	if got := overdue(); got != 0 {
		t.Fatalf("one second inside the review time: %d overdue, want 0", got)
	}
	clock = ended.EndedAt.Add(72 * time.Hour).Add(time.Second)
	if got := overdue(); got != 1 {
		t.Fatalf("one second past the review time, no reconciler pass: %d overdue, want 1", got)
	}
	if _, err := pool.Exec(t.Context(),
		`UPDATE elitea_auth.admin_elevations SET review_state = $2 WHERE id = $1`, elevation.ID, adminaccess.ElevationReviewed); err != nil {
		t.Fatal(err)
	}
	if got := overdue(); got != 0 {
		t.Fatalf("after the review: %d overdue, want 0", got)
	}
}
