package securitysignal

// The reconcile window clamp against the real schema (ADR-0058 section 4,
// story E1.9b, issue 2649): an install whose request log is kept 3 days runs
// with a 3-day stream window; reconcile covers exactly those 3 days, the
// posture says the window was shortened, and platform.control_disabled
// (reconcile_window_shortened) is stored once, across two replicas and a
// restart. The default 7-day window produces neither.

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const windowShortenedSQL = `signal_type = 'platform.control_disabled' AND
	convert_from(canonical, 'UTF8')::jsonb -> 'signal' -> 'labels' ? 'change:reconcile_window_shortened'`

func setRequestLogRetention(t *testing.T, pool *pgxpool.Pool, days int) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `UPDATE elitea_runtime.retention_policy SET max_age_days = $1
		WHERE scope = 'platform' AND data_class = 'gateway_request_log'`, days); err != nil {
		t.Fatal(err)
	}
}

func newWindowReconciler(t *testing.T, pool *pgxpool.Pool, window time.Duration, now func() time.Time) (*Reconciler, *Ingester) {
	t.Helper()
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	r, err := NewReconciler(ReconcileConfig{DB: pool, Ingester: ing, Window: window, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	return r, ing
}

func TestReconcileWindowShortenedToThreeDays(t *testing.T) {
	pool := newLedgerPool(t, 12)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	clock := func() time.Time { return now }
	const window = 72 * time.Hour

	// The upgrade case: the request log is kept 3 days and the chart value
	// says so, so the stream (and the reconcile window) is 3 days.
	setRequestLogRetention(t, pool, 3)
	day := 24 * time.Hour
	inside := now.Add(-(2*day + 12*time.Hour))  // day 2.5
	outside := now.Add(-(3*day + 12*time.Hour)) // day 3.5
	insertRefusal(t, pool, inside, reconcileID(300), 300, 429, "rate_limit_error")
	insertVerdict(t, pool, inside, reconcileID(301), 301, "secrets", "blocked", []string{"confidence:high", "secret:aws_key"})
	insertRefusal(t, pool, outside, reconcileID(302), 302, 402, "budget_exceeded")

	// The posture: the window was shortened; the retention covers it.
	entries, err := ReconcileWindowPosture(ctx, pool, window)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Reason != PostureReconcileWindowShortened ||
		entries[0].Message != "reconcile window shortened to 3 days by the retention setting" {
		t.Fatalf("posture %+v, want the one shortened entry", entries)
	}

	// Two replicas start at once.
	a, ingA := newWindowReconciler(t, pool, window, clock)
	b, ingB := newWindowReconciler(t, pool, window, clock)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for n, r := range []*Reconciler{a, b} {
		wg.Go(func() { _, errs[n] = r.RunOnce(ctx) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	// One of them may have lost the page lock; the next round of a finishes.
	if _, err := a.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{reconcileID(300), reconcileID(301)} {
		if n := countSignals(t, pool, `event_id = $1::uuid AND `+reconciledSQL, id); n != 1 {
			t.Errorf("row %s at day 2.5: %d reconciled signals, want one", id, n)
		}
	}
	if n := countSignals(t, pool, `event_id = $1::uuid`, reconcileID(302)); n != 0 {
		t.Errorf("row at day 3.5, outside the 3-day window: %d signals, want none", n)
	}
	if n := countSignals(t, pool, windowShortenedSQL); n != 1 {
		t.Fatalf("%d reconcile_window_shortened signals after two replicas, want one", n)
	}
	if n := countSignals(t, pool, `event_id = $1::uuid AND project_guid = '00000000-0000-0000-0000-000000000000' AND severity = 'high' AND `+windowShortenedSQL,
		ReconcileWindowEventID(window)); n != 1 {
		t.Fatalf("the signal is not the platform's high signal of the window's event id")
	}
	if got := ingA.Metrics().reconciled.Load() + ingB.Metrics().reconciled.Load(); got != 2 {
		t.Fatalf("the reconciled counters moved by %d over the two replicas, want 2", got)
	}

	// A restart raises nothing new.
	c, _ := newWindowReconciler(t, pool, window, clock)
	if _, err := c.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countSignals(t, pool, windowShortenedSQL); n != 1 {
		t.Fatalf("%d reconcile_window_shortened signals after a restart, want one", n)
	}

	// A new window value is a new change: one more signal.
	d, _ := newWindowReconciler(t, pool, 48*time.Hour, clock)
	if _, err := d.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countSignals(t, pool, windowShortenedSQL); n != 2 {
		t.Fatalf("%d reconcile_window_shortened signals after the window changed, want two", n)
	}
}

func TestReconcileDefaultWindowRaisesNothing(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)

	entries, err := ReconcileWindowPosture(ctx, pool, DefaultGatewaySignalMaxAge)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("posture %+v for the default window and the seeded 92 days, want none", entries)
	}
	r, _ := newWindowReconciler(t, pool, 0, func() time.Time { return now })
	if _, err := r.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countSignals(t, pool, `signal_type = 'platform.control_disabled'`); n != 0 {
		t.Fatalf("%d platform.control_disabled signals for the default window, want none", n)
	}

	// A policy stored shorter than the window before the upgrade (the chart
	// value left empty): the posture names it, and only it.
	setRequestLogRetention(t, pool, 3)
	entries, err = ReconcileWindowPosture(ctx, pool, DefaultGatewaySignalMaxAge)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Reason != PostureReconcileWindowExceedsRetention || entries[0].RetentionDays != 3 ||
		!strings.Contains(entries[0].Message, "natsBootstrap.securitySignals.retentionDays to 3") {
		t.Fatalf("posture %+v, want the one exceeds-retention entry", entries)
	}
}
