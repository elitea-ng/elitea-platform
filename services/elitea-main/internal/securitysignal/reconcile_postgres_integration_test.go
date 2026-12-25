package securitysignal

// The reconcile routine against the real schema (ADR-0058 E1.9a, issue
// 2350): the gateway's verdict and request-log rows of every shared
// migration, the ledger, ingest.

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/jackc/pgx/v5/pgxpool"
)

type reconcileClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *reconcileClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *reconcileClock) add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func insertVerdict(t *testing.T, pool *pgxpool.Pool, at time.Time, eventID any, projectID int, detectorType, outcome string, labels []string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO gateway.guardrail_verdicts
		(occurred_at, project_id, user_id, execution_id, route, stage, row_name, detector, detector_type, action, outcome, fail_mode, labels, event_id)
		VALUES ($1, $2, '00000000-0000-0000-0000-000000000007', 'exec-r', '/llm/v1/chat/completions', 'input', 'row', 'det', $3, 'block', $4, 'open', $5, $6::uuid)`,
		at, testProjectOf(projectID), detectorType, outcome, labels, eventID); err != nil {
		t.Fatal(err)
	}
}

func insertRefusal(t *testing.T, pool *pgxpool.Pool, at time.Time, eventID string, projectID, status int, errorCode string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO gateway.llm_request_logs
		(occurred_at, project_id, user_id, route, method, status, error_code, event_id)
		VALUES ($1, $2, '00000000-0000-0000-0000-000000000007', '/llm/v1/chat/completions', 'POST', $3, $4, $5::uuid)`,
		at, testProjectOf(projectID), status, errorCode, eventID); err != nil {
		t.Fatal(err)
	}
}

// reconciledSQL matches a ledger row whose chained form carries the
// reconciled attribution.
const reconciledSQL = `convert_from(canonical, 'UTF8')::jsonb #>> '{signal,attribution}' = 'reconciled'`

func reconcileID(n int) string { return fmt.Sprintf("0193a1b2-c3d4-7e5f-8a9b-%012x", 0xe000+n) }

func newTestReconciler(t *testing.T, pool *pgxpool.Pool, ing *Ingester, clock *reconcileClock) *Reconciler {
	t.Helper()
	r, err := NewReconciler(ReconcileConfig{DB: pool, Ingester: ing, Window: 24 * time.Hour, Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestReconcileBackfillsWhatTheStreamDidNotDeliverOnce(t *testing.T) {
	pool := newLedgerPool(t, 8)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	clock := &reconcileClock{now: now}
	old := now.Add(-10 * time.Minute)

	// Distinct projects, so that no two fold into one coalescing window.
	insertVerdict(t, pool, old, reconcileID(1), 101, "secrets", "blocked", []string{"confidence:high", "secret:aws_key"})
	insertVerdict(t, pool, old, reconcileID(1), 101, "secrets", "blocked", []string{"confidence:high", "secret:aws_key"}) // a retried INSERT
	insertRefusal(t, pool, old, reconcileID(2), 102, 429, "rate_limit_error")
	insertRefusal(t, pool, old, reconcileID(3), 103, 402, "budget_exceeded")
	// No signal: a NULL event id, a pass, a too-young row, a provider's
	// own quota answer, a prompt-attack verdict a gateway wrote before
	// #2647 (no origin label: the stream carried nothing), a row older
	// than the window.
	insertVerdict(t, pool, old, nil, 104, "secrets", "blocked", []string{})
	insertVerdict(t, pool, old, reconcileID(5), 105, "secrets", "pass", []string{})
	insertVerdict(t, pool, now.Add(-30*time.Second), reconcileID(6), 106, "secrets", "blocked", []string{})
	insertRefusal(t, pool, old, reconcileID(7), 107, 429, "insufficient_quota")
	insertRefusal(t, pool, old, reconcileID(8), 108, 429, "rate_limit_exceeded")
	insertVerdict(t, pool, old, reconcileID(9), 109, "prompt_injection", "blocked", []string{"slot:prompt_injection"})
	insertVerdict(t, pool, now.Add(-25*time.Hour), reconcileID(10), 110, "secrets", "blocked", []string{})

	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	r := newTestReconciler(t, pool, ing, clock)
	round, err := r.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !round.Ran || round.Backfilled != 3 {
		t.Fatalf("round %+v, want three backfilled", round)
	}
	for id, typ := range map[string]string{
		reconcileID(1): "content.secret", reconcileID(2): "resource.rate_limited", reconcileID(3): "resource.budget_exceeded",
	} {
		if n := countSignals(t, pool, `event_id = $1::uuid AND signal_type = $2 AND `+reconciledSQL, id, typ); n != 1 {
			t.Errorf("%s: %d reconciled %s rows, want one", id, n, typ)
		}
	}
	for _, n := range []int{5, 6, 7, 8, 9, 10} {
		if c := countSignals(t, pool, `event_id = $1::uuid`, reconcileID(n)); c != 0 {
			t.Errorf("row %d gave %d signals, want none", n, c)
		}
	}
	if got := ing.Metrics().reconciled.Load(); got != 3 {
		t.Fatalf("reconciled counter %d, want 3", got)
	}

	// A second round backfills nothing; the counter does not move.
	clock.add(time.Minute)
	round, err = r.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if round.Backfilled != 0 {
		t.Fatalf("second round %+v, want nothing backfilled", round)
	}
	if got := ing.Metrics().reconciled.Load(); got != 3 {
		t.Fatalf("reconciled counter %d after the second round, want 3", got)
	}

	// The young row comes of age: the next round backfills it (the overlap
	// re-reads it).
	clock.add(2 * time.Minute)
	if round, err = r.RunOnce(ctx); err != nil || round.Backfilled != 1 {
		t.Fatalf("round %+v err %v, want the aged row backfilled", round, err)
	}

	// A late stream message for a backfilled event is a duplicate at
	// ingest: no second row.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	late, _ := reconcileInput(reconcileSourceRefusals, reconcileRow{id: 1, at: old, eventID: reconcileID(2), projectID: objectids.ProjectIDFromTestNumber(uint64(102)), userID: objectids.UserIDFromTestNumber(7),
		route: "/llm/v1/chat/completions", errorCode: "rate_limit_error"})
	late.Attribution = ""
	res, err := ing.IngestBatch(ctx, tx, []Input{late})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if res[0].Err != nil || !res[0].Outcome.Duplicate {
		t.Fatalf("late stream message: %+v, want a duplicate", res[0])
	}
	if n := countSignals(t, pool, `event_id = $1::uuid`, reconcileID(2)); n != 1 {
		t.Fatalf("%d rows after the late stream message, want one", n)
	}
}

// A signal the stream delivered first is not reconciled again.
func TestReconcileLeavesDeliveredSignalsAlone(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	old := now.Add(-10 * time.Minute)
	insertRefusal(t, pool, old, reconcileID(20), 120, 429, "rate_limit_error")
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	delivered, _ := reconcileInput(reconcileSourceRefusals, reconcileRow{id: 1, at: old, eventID: reconcileID(20), projectID: objectids.ProjectIDFromTestNumber(uint64(120)), userID: objectids.UserIDFromTestNumber(7),
		route: "/llm/v1/chat/completions", errorCode: "rate_limit_error"})
	delivered.Attribution = ""
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ing.IngestBatch(ctx, tx, []Input{delivered}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r := newTestReconciler(t, pool, ing, &reconcileClock{now: now})
	round, err := r.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if round.Read != 0 || round.Backfilled != 0 {
		t.Fatalf("round %+v, want the delivered signal not even read", round)
	}
	if n := countSignals(t, pool, `event_id = $1::uuid AND `+reconciledSQL, reconcileID(20)); n != 0 {
		t.Fatalf("%d reconciled rows for a delivered signal", n)
	}
}

// Two replicas reconciling at once write one row per event id, and between
// them backfill every row; a page larger than one transaction is paged.
func TestReconcileTwoReplicasWriteOneRowPerEventID(t *testing.T) {
	pool := newLedgerPool(t, 12)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	const rows = 60
	for n := range rows {
		insertRefusal(t, pool, now.Add(-time.Hour+time.Duration(n)*time.Second), reconcileID(100+n), 1000+n, 429, "rate_limit_error")
	}
	clock := &reconcileClock{now: now}
	replicas := make([]*Reconciler, 2)
	ings := make([]*Ingester, 2)
	for n := range replicas {
		ings[n] = NewIngester(IngesterConfig{Keys: testKeys()})
		var err error
		replicas[n], err = NewReconciler(ReconcileConfig{DB: pool, Ingester: ings[n], Window: 24 * time.Hour, Now: clock.Now, PageSize: 7})
		if err != nil {
			t.Fatal(err)
		}
	}
	for range 5 {
		var wg sync.WaitGroup
		errs := make([]error, len(replicas))
		for n, r := range replicas {
			wg.Add(1)
			go func() { defer wg.Done(); _, errs[n] = r.RunOnce(ctx) }()
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		clock.add(time.Minute)
	}
	var total, distinct int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(DISTINCT event_id) FROM elitea_runtime.security_signals
		WHERE signal_type = 'resource.rate_limited'`).Scan(&total, &distinct); err != nil {
		t.Fatal(err)
	}
	if total != rows || distinct != rows {
		t.Fatalf("%d rows, %d distinct event ids; want %d of each", total, distinct, rows)
	}
	if got := ings[0].Metrics().reconciled.Load() + ings[1].Metrics().reconciled.Load(); got != rows {
		t.Fatalf("the replicas counted %d reconciled, want %d", got, rows)
	}
}

// A signal the stream delivered and ingest folded into a coalescing window
// has no ledger row under its own event id; reconcile must not ingest it
// again (a second count in the window, or a standalone row once the window
// closed). Neither may it rebuild a row whose event time a window of its
// type and project spans.
func TestReconcileLeavesFoldedSignalsAlone(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	at := now.Add(-10 * time.Minute)
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	delivered := func(id string, when time.Time) Input {
		in, ok := reconcileInput(reconcileSourceRefusals, reconcileRow{id: 1, at: when, eventID: id, projectID: objectids.ProjectIDFromTestNumber(uint64(130)), userID: objectids.UserIDFromTestNumber(7),
			route: "/llm/v1/chat/completions", errorCode: "rate_limit_error"})
		if !ok {
			t.Fatal("no input")
		}
		in.Attribution = ""
		return in
	}
	// Three refusals of one key: the first opens the window, the other two
	// fold into it. The third row's signal was lost on the way.
	insertRefusal(t, pool, at, reconcileID(30), 130, 429, "rate_limit_error")
	insertRefusal(t, pool, at.Add(time.Second), reconcileID(31), 130, 429, "rate_limit_error")
	insertRefusal(t, pool, at.Add(500*time.Millisecond), reconcileID(32), 130, 429, "rate_limit_error")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ing.IngestBatch(ctx, tx, []Input{delivered(reconcileID(30), at), delivered(reconcileID(31), at.Add(time.Second))})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if !res[1].Outcome.Coalesced {
		t.Fatalf("the second refusal was not folded: %+v", res[1].Outcome)
	}
	windowCount := func() int64 {
		var n int64
		if err := pool.QueryRow(ctx, `SELECT COALESCE(sum(count), 0) FROM elitea_runtime.security_signal_windows WHERE signal_type = 'resource.rate_limited'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := windowCount()

	r := newTestReconciler(t, pool, ing, &reconcileClock{now: now})
	round, err := r.RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if round.Backfilled != 0 || round.Duplicates != 2 {
		t.Fatalf("round %+v, want the folded and the spanned rows left alone", round)
	}
	if after := windowCount(); after != before {
		t.Fatalf("window count %d after reconcile, was %d", after, before)
	}
	if n := countSignals(t, pool, `signal_type = 'resource.rate_limited'`); n != 1 {
		t.Fatalf("%d ledger rows, want only the window's first", n)
	}
	if got := ing.Metrics().reconciled.Load(); got != 0 {
		t.Fatalf("reconciled counter %d, want 0", got)
	}
}

type metricslessIngester struct{ DrainIngester }

func TestNewReconcilerNeedsMetrics(t *testing.T) {
	if _, err := NewReconciler(ReconcileConfig{DB: &pgxpool.Pool{}, Ingester: metricslessIngester{}}); err == nil {
		t.Fatal("a reconciler with nowhere to count was built")
	}
}

// Deletion (ADR-0058 decision 7): a deleted project's rows are not rebuilt
// (the scheduler deleted its partition; a rebuilt signal would start it
// again), and a deleted user's rows are rebuilt without the person, so no
// subject mapping is created again for an erased user id. A user who still
// exists is the signal's actor.
func TestReconcileRespectsDeletedProjectsAndUsers(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	old := now.Add(-10 * time.Minute)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Project 140 was deleted: a journal row and no project row.
	exec(`INSERT INTO centry.project_deletions (project_id, cleanup) VALUES ($1, '{}')`, testProjectOf(140))
	insertRefusal(t, pool, old, reconcileID(40), 140, 429, "rate_limit_error")

	var alive int64
	if err := pool.QueryRow(ctx, `INSERT INTO public.auth_core__user (email, name) VALUES ('alive@example.test', 'alive') RETURNING id`).Scan(&alive); err != nil {
		t.Fatal(err)
	}
	const erased = 987654 // no account: deleted
	insertRow := func(id string, project int, user int64) {
		t.Helper()
		exec(`INSERT INTO gateway.llm_request_logs (occurred_at, project_id, user_id, route, method, status, error_code, event_id)
			VALUES ($1, $2, $3, '/llm/v1/chat/completions', 'POST', 429, 'rate_limit_error', $4::uuid)`, old, testProjectOf(project), objectids.UserIDFromTestNumber(uint64(user)), id)
	}
	insertRow(reconcileID(41), 141, alive)
	insertRow(reconcileID(42), 142, erased)

	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	round, err := newTestReconciler(t, pool, ing, &reconcileClock{now: now}).RunOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if round.Backfilled != 2 {
		t.Fatalf("round %+v, want the two rows of live projects backfilled", round)
	}
	if n := countSignals(t, pool, `partition = '00000000-0000-0000-0000-000000000140'`); n != 0 {
		t.Fatalf("%d signals in the deleted project's partition", n)
	}
	var heads int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_signal_heads WHERE partition = '00000000-0000-0000-0000-000000000140'`).Scan(&heads); err != nil {
		t.Fatal(err)
	}
	if heads != 0 {
		t.Fatal("reconcile started the deleted project's chain again")
	}
	mapped := func(user int64) bool {
		var ok bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM elitea_runtime.security_signal_subjects WHERE user_id = $1)`, objectids.UserIDFromTestNumber(uint64(user))).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if mapped(erased) {
		t.Fatal("reconcile created a subject mapping for an erased user id")
	}
	if !mapped(alive) {
		t.Fatal("the live user is not the reconciled signal's actor")
	}
	if n := countSignals(t, pool, `event_id = $1::uuid AND convert_from(canonical, 'UTF8')::jsonb #>> '{actor,type}' = 'user'`, reconcileID(42)); n != 0 {
		t.Fatalf("the erased user's row: %d signals with a person actor, want none", n)
	}
}
