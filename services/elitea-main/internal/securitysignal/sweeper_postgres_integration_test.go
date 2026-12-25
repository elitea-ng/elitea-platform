package securitysignal

// The window sweeper and the summary signal (issue #2629) against a real
// PostgreSQL built from the ledgered migration corpus. Runs when
// ELITEA_TEST_DATABASE_URL is set; skips otherwise (newLedgerPool). Every
// clock is a test clock: no test sleeps.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// floodStart is inside the minute window [09:00, 09:01).
var floodStart = time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC)

// windowEnd is the end of floodStart's window.
var windowEnd = time.Date(2026, 12, 2, 9, 1, 0, 0, time.UTC)

func newTestSweeper(t *testing.T, db SweeperDB, ing *Ingester, clock *testClock) *Sweeper {
	t.Helper()
	s, err := NewSweeper(SweeperConfig{DB: db, Ingester: ing, Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mustSweep(t *testing.T, s *Sweeper) SweepResult {
	t.Helper()
	res, err := s.Sweep(context.Background())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return res
}

type closedWindow struct {
	closed    bool
	summaryID *int64
}

func windowClosure(t *testing.T, pool *pgxpool.Pool, id objectids.ObjectID) closedWindow {
	t.Helper()
	var w closedWindow
	if err := pool.QueryRow(context.Background(), `
SELECT closed_at IS NOT NULL, summary_signal_id FROM elitea_runtime.security_signal_windows WHERE id = $1`, id).Scan(&w.closed, &w.summaryID); err != nil {
		t.Fatal(err)
	}
	return w
}

func signalByID(t *testing.T, pool *pgxpool.Pool, id int64) Row {
	t.Helper()
	var row Row
	if err := pool.QueryRow(context.Background(), `
SELECT id, event_id::text, canonical FROM elitea_runtime.security_signals WHERE id = $1`, id).Scan(&row.ID, &row.EventID, &row.Canonical); err != nil {
		t.Fatal(err)
	}
	return row
}

// checkSummary asserts one first row plus one summary for the flood's
// window, and that the partition's chain verifies.
func checkSummary(t *testing.T, pool *pgxpool.Pool, first Row, out Outcome, inputs []Input) {
	t.Helper()
	if n := countSignals(t, pool, `signal_type = 'content.prompt_injection'`); n != 2 {
		t.Fatalf("%d ledger rows, want the first and the summary", n)
	}
	w := windowClosure(t, pool, out.WindowID)
	if !w.closed || w.summaryID == nil {
		t.Fatalf("window %+v, want closed with a summary", w)
	}
	summary := canonicalOf(t, signalByID(t, pool, *w.summaryID))
	head := canonicalOf(t, first)
	s := summary.Signal
	if s.Type != head.Signal.Type || s.Count != int64(len(inputs)-1) || len(s.Folded) != maxFolded {
		t.Fatalf("summary type %s count %d folded %d, want %s, %d, %d", s.Type, s.Count, len(s.Folded), head.Signal.Type, len(inputs)-1, maxFolded)
	}
	for k, id := range s.Folded {
		if id != inputs[k+1].EventID {
			t.Fatalf("folded %d is %s, want %s", k, id, inputs[k+1].EventID)
		}
	}
	if s.DedupKey == "" || s.DedupKey != head.Signal.DedupKey || summary.Actor != head.Actor || summary.Partition != head.Partition {
		t.Fatalf("summary does not repeat the first row: %+v vs %+v", summary, head)
	}
	if s.Severity != head.Signal.Severity || s.Disposition != head.Signal.Disposition {
		t.Fatalf("summary severity %s/%s, want %s/%s", s.Severity, s.Disposition, head.Signal.Severity, head.Signal.Disposition)
	}
	if s.FirstSeen == "" || s.LastSeen == "" || s.FirstSeen > s.LastSeen {
		t.Fatalf("summary first_seen %q last_seen %q", s.FirstSeen, s.LastSeen)
	}
	if summary.PartitionSeq != head.PartitionSeq+1 {
		t.Fatalf("summary at %d, first at %d", summary.PartitionSeq, head.PartitionSeq)
	}
	if report := verifyEpoch(t, pool, PartitionFor(objectids.ProjectIDFromTestNumber(uint64(7))), 1); report.Break != nil || report.Checked != 2 {
		t.Fatalf("chain does not verify after the sweep: %+v", report)
	}
}

func TestSweeperHundredEqualSignalsGiveOneSummary(t *testing.T) {
	pool := newLedgerPool(t, 8)
	clock := newTestClock(floodStart)
	ing := coalescingIngester(t, clock, nil)
	first, out, inputs := flood(t, pool, []*Ingester{ing}, 99)
	sweeper := newTestSweeper(t, pool, ing, clock)

	// Not before the grace past the window's end.
	clock.Set(windowEnd.Add(DefaultSweepGrace - time.Microsecond))
	if res := mustSweep(t, sweeper); res != (SweepResult{}) {
		t.Fatalf("sweep inside the grace: %+v", res)
	}
	if w := windowClosure(t, pool, out.WindowID); w.closed {
		t.Fatal("the window closed inside the grace")
	}
	clock.Set(windowEnd.Add(DefaultSweepGrace))
	if res := mustSweep(t, sweeper); res.Summarized != 1 || res.Failed != 0 {
		t.Fatalf("sweep: %+v", res)
	}
	checkSummary(t, pool, first, out, inputs)

	// Idempotent: a second sweep finds nothing.
	clock.Set(windowEnd.Add(time.Hour))
	if res := mustSweep(t, sweeper); res != (SweepResult{}) {
		t.Fatalf("second sweep: %+v", res)
	}
	checkSummary(t, pool, first, out, inputs)

	// A late signal for the closed window (a replica whose clock lags) is
	// its own ledger row.
	clock.Set(floodStart.Add(time.Second))
	if _, o := mustIngest(t, pool, ing, equalInput(500)); o.Coalesced || o.WindowID.Valid() {
		t.Fatalf("late signal: %+v, want a standalone row", o)
	}
}

func TestSweeperSummaryReferenceResolves(t *testing.T) {
	pool := newLedgerPool(t, 8)
	clock := newTestClock(floodStart)
	ing := coalescingIngester(t, clock, nil)
	mustIngest(t, pool, ing, equalInput(0))
	in := equalInput(1)
	in.NoticeReference = "5e0a3a5e6b444b389b0d2c1a8f0e4d11"
	_, out := mustIngest(t, pool, ing, in)
	clock.Set(windowEnd.Add(DefaultSweepGrace))
	if res := mustSweep(t, newTestSweeper(t, pool, ing, clock)); res.Summarized != 1 {
		t.Fatalf("sweep: %+v", res)
	}
	ref, ok, err := ResolveReference(context.Background(), pool, in.NoticeReference)
	if err != nil || !ok {
		t.Fatalf("resolve: %v %v", ok, err)
	}
	w := windowClosure(t, pool, out.WindowID)
	if ref.WindowID != out.WindowID || w.summaryID == nil || ref.SummarySignalID != *w.summaryID {
		t.Fatalf("reference %+v, window %+v", ref, w)
	}
}

func TestSweeperAcrossTwoReplicas(t *testing.T) {
	pool := newLedgerPool(t, 8)
	other := newPoolOnSameDatabase(t, pool, 8)
	clock := newTestClock(floodStart)
	a, b := coalescingIngester(t, clock, nil), coalescingIngester(t, clock, nil)
	first := equalInput(0)
	row, out := mustIngest(t, pool, a, first)
	inputs := []Input{first}
	for k := 1; k <= 99; k++ {
		in := equalInput(k)
		p, ing := pool, a
		if k%2 == 1 {
			p, ing = other, b
		}
		if _, o := mustIngest(t, p, ing, in); !o.Coalesced || o.WindowID != out.WindowID {
			t.Fatalf("signal %d: %+v", k, o)
		}
		inputs = append(inputs, in)
	}
	clock.Set(windowEnd.Add(DefaultSweepGrace))
	if res := mustSweep(t, newTestSweeper(t, other, b, clock)); res.Summarized != 1 {
		t.Fatalf("sweep: %+v", res)
	}
	checkSummary(t, pool, row, out, inputs)
}

// The replica that received every signal is stopped (its context is
// cancelled) before the window ends; the other replica's sweep still writes
// the summary.
func TestSweeperSummaryOutlivesTheReplicaThatReceivedTheSignals(t *testing.T) {
	pool := newLedgerPool(t, 8)
	other := newPoolOnSameDatabase(t, pool, 8)
	clock := newTestClock(floodStart)
	a := coalescingIngester(t, clock, nil)
	ctx, kill := context.WithCancel(context.Background())
	sweeperA, err := NewSweeper(SweeperConfig{DB: pool, Ingester: a, Now: clock.Now, Interval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- sweeperA.Run(ctx) }()
	first, out, inputs := flood(t, pool, []*Ingester{a}, 99)
	kill()
	if err := <-stopped; err != nil {
		t.Fatalf("Run after cancel: %v", err)
	}
	if w := windowClosure(t, pool, out.WindowID); w.closed {
		t.Fatal("the window closed before its end")
	}
	clock.Set(windowEnd.Add(DefaultSweepGrace))
	b := coalescingIngester(t, clock, nil)
	if res := mustSweep(t, newTestSweeper(t, other, b, clock)); res.Summarized != 1 {
		t.Fatalf("sweep: %+v", res)
	}
	checkSummary(t, pool, first, out, inputs)
}

func TestTwoSweepersWriteOneSummaryPerWindow(t *testing.T) {
	pool := newLedgerPool(t, 12)
	other := newPoolOnSameDatabase(t, pool, 12)
	clock := newTestClock(floodStart)
	ing := coalescingIngester(t, clock, nil)
	const windows = 12
	ids := map[objectids.ObjectID]bool{}
	for w := range windows {
		for k := range 3 {
			in := equalInput(w*10 + k)
			// Another person, so another dedup key and window.
			in.Actor.UserID = objectids.UserIDFromTestNumber(uint64(100 + w))
			_, out := mustIngest(t, pool, ing, in)
			ids[out.WindowID] = true
		}
	}
	if len(ids) != windows {
		t.Fatalf("%d windows, want %d", len(ids), windows)
	}
	clock.Set(windowEnd.Add(DefaultSweepGrace))
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	var sweepers []*Sweeper
	for _, db := range []*pgxpool.Pool{pool, other} {
		s, err := NewSweeper(SweeperConfig{DB: db, Ingester: coalescingIngester(t, clock, nil), Now: clock.Now, Meter: meter})
		if err != nil {
			t.Fatal(err)
		}
		sweepers = append(sweepers, s)
	}
	var (
		wg         sync.WaitGroup
		summarized atomic.Int64
		errs       = make(chan error, 8)
	)
	start := make(chan struct{})
	for k := range 8 {
		wg.Go(func() {
			<-start
			res, err := sweepers[k%2].Sweep(context.Background())
			if err != nil {
				errs <- err
				return
			}
			summarized.Add(int64(res.Summarized))
			if res.Failed != 0 {
				errs <- errors.New("a sweep failed a window")
			}
		})
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := summarized.Load(); got != windows {
		t.Fatalf("%d summaries reported, want %d", got, windows)
	}
	if n := countSignals(t, pool, `true`); n != 2*windows {
		t.Fatalf("%d ledger rows, want %d (a first and a summary per window)", n, 2*windows)
	}
	for id := range ids {
		if w := windowClosure(t, pool, id); !w.closed || w.summaryID == nil {
			t.Fatalf("window %d: %+v", id, w)
		}
	}
	if report := verifyEpoch(t, pool, PartitionFor(objectids.ProjectIDFromTestNumber(uint64(7))), 1); report.Break != nil {
		t.Fatalf("chain: %+v", report)
	}
	// A window another sweeper had is not counted, under any label.
	if got := sweepCounts(t, reader); got[sweepSummarized] != windows || len(got) != 1 {
		t.Fatalf("sweep counts %v, want only %d summarized", got, windows)
	}
}

func sweepCounts(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != metricWindowSweep {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				result, _ := dp.Attributes.Value("result")
				out[result.AsString()] += dp.Value
			}
		}
	}
	return out
}

// faultyDB fails the next n ledger inserts made through it.
type faultyDB struct {
	*pgxpool.Pool
	failures atomic.Int64
}

func (f *faultyDB) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := f.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &faultyTx{Tx: tx, db: f}, nil
}

type faultyTx struct {
	pgx.Tx
	db *faultyDB
}

func (t *faultyTx) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := t.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &faultyTx{Tx: tx, db: t.db}, nil
}

func (t *faultyTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "INSERT INTO elitea_runtime.security_signals") && t.db.failures.Add(-1) >= 0 {
		return faultRow{err: &pgconn.PgError{Code: "57014", Message: "injected fault"}}
	}
	return t.Tx.QueryRow(ctx, sql, args...)
}

type faultRow struct{ err error }

func (r faultRow) Scan(...any) error { return r.err }

func TestSweeperFailedSummaryLeavesTheWindowForTheNextSweep(t *testing.T) {
	pool := newLedgerPool(t, 8)
	clock := newTestClock(floodStart)
	ing := coalescingIngester(t, clock, nil)
	first, out, inputs := flood(t, pool, []*Ingester{ing}, 99)
	db := &faultyDB{Pool: pool}
	db.failures.Store(1)
	sweeper := newTestSweeper(t, db, ing, clock)
	clock.Set(windowEnd.Add(DefaultSweepGrace))
	if res := mustSweep(t, sweeper); res.Failed != 1 || res.Summarized != 0 {
		t.Fatalf("faulted sweep: %+v", res)
	}
	if w := windowClosure(t, pool, out.WindowID); w.closed || w.summaryID != nil {
		t.Fatalf("window after a failed summary: %+v", w)
	}
	if n := countSignals(t, pool, `true`); n != 1 {
		t.Fatalf("%d ledger rows after a failed summary, want 1", n)
	}
	// The failed window waits out its backoff (one interval).
	if res := mustSweep(t, sweeper); res != (SweepResult{}) {
		t.Fatalf("sweep inside the backoff: %+v", res)
	}
	clock.Set(windowEnd.Add(DefaultSweepGrace + DefaultSweepInterval))
	if res := mustSweep(t, sweeper); res.Summarized != 1 || res.Failed != 0 {
		t.Fatalf("retry sweep: %+v", res)
	}
	checkSummary(t, pool, first, out, inputs)
}

// A failing window does not hold the batch: while it waits for its backoff,
// the next sweep takes the windows behind it.
func TestSweeperFailingWindowDoesNotStarveNewerOnes(t *testing.T) {
	pool := newLedgerPool(t, 8)
	clock := newTestClock(floodStart)
	ing := coalescingIngester(t, clock, nil)
	var windows []objectids.ObjectID
	for w := range 2 {
		for k := range 2 {
			in := equalInput(w*10 + k)
			in.Actor.UserID = objectids.UserIDFromTestNumber(uint64(200 + w))
			_, out := mustIngest(t, pool, ing, in)
			if k == 0 {
				windows = append(windows, out.WindowID)
			}
		}
	}
	db := &faultyDB{Pool: pool}
	db.failures.Store(1)
	s, err := NewSweeper(SweeperConfig{DB: db, Ingester: ing, Now: clock.Now, Batch: 1})
	if err != nil {
		t.Fatal(err)
	}
	clock.Set(windowEnd.Add(DefaultSweepGrace))
	if res := mustSweep(t, s); res.Failed != 1 {
		t.Fatalf("first sweep: %+v", res)
	}
	if res := mustSweep(t, s); res.Summarized != 1 {
		t.Fatalf("second sweep: %+v, want the window behind the failed one", res)
	}
	// The windows end at one time and their ids are GUIDs, so either may be first.
	closed := 0
	for _, id := range windows {
		if w := windowClosure(t, pool, id); w.closed && w.summaryID != nil {
			closed++
		}
	}
	if closed != 1 {
		t.Fatalf("%d windows closed, want 1: the failed one waits for its backoff", closed)
	}
}

// switchedKeys is a deployment key source that can be taken away and given
// back.
type switchedKeys struct{ on atomic.Bool }

func (k *switchedKeys) DigestKeys() ([]DigestKey, error) {
	if !k.on.Load() {
		return nil, nil
	}
	return testKeys(), nil
}

// A summary refused for a missing deployment key (key_missing) is retried
// with a backoff and never given up for it: once the key is back, the
// summary is written.
func TestSweeperWaitsForAMissingKey(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(floodStart)
	ing := coalescingIngester(t, clock, nil)
	mustIngest(t, pool, ing, equalInput(0))
	_, out := mustIngest(t, pool, ing, equalInput(1))
	keys := &switchedKeys{}
	sweeping := NewIngester(IngesterConfig{Keys: keys, Registry: coalescingRegistry(t), Now: clock.Now})
	s := newTestSweeper(t, pool, sweeping, clock)
	at := windowEnd.Add(DefaultSweepGrace)
	for n := 1; n <= 2*MaxSummaryRejects; n++ {
		clock.Set(at)
		if res := mustSweep(t, s); res.Failed != 1 || res.ClosedNoSummary != 0 {
			t.Fatalf("sweep %d without the key: %+v", n, res)
		}
		at = at.Add(MaxSweepBackoff)
	}
	if w := windowClosure(t, pool, out.WindowID); w.closed {
		t.Fatal("the window closed while the key was missing")
	}
	keys.on.Store(true)
	clock.Set(at)
	if res := mustSweep(t, s); res.Summarized != 1 {
		t.Fatalf("sweep with the key back: %+v", res)
	}
	if w := windowClosure(t, pool, out.WindowID); !w.closed || w.summaryID == nil {
		t.Fatalf("window %+v, want closed with its summary", w)
	}
}

func TestSweeperWindowOfOneSignalHasNoSummary(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(floodStart)
	ing := coalescingIngester(t, clock, nil)
	_, out := mustIngest(t, pool, ing, equalInput(0))
	clock.Set(windowEnd.Add(DefaultSweepGrace))
	if res := mustSweep(t, newTestSweeper(t, pool, ing, clock)); res.ClosedEmpty != 1 || res.Summarized != 0 {
		t.Fatalf("sweep: %+v", res)
	}
	if w := windowClosure(t, pool, out.WindowID); !w.closed || w.summaryID != nil {
		t.Fatalf("window %+v, want closed with no summary", w)
	}
	if n := countSignals(t, pool, `true`); n != 1 {
		t.Fatalf("%d ledger rows, want the first only", n)
	}
}

// A person the first row names who is pending erasure by the time of the
// sweep is withheld from the summary; the summary is still written.
func TestSweeperWithholdsAPersonPendingErasure(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(floodStart)
	ing := coalescingIngester(t, clock, nil)
	mustIngest(t, pool, ing, equalInput(0))
	_, out := mustIngest(t, pool, ing, equalInput(1))
	if _, err := pool.Exec(context.Background(),
		`UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = '00000000-0000-0000-0000-000000000011'`); err != nil {
		t.Fatal(err)
	}
	clock.Set(windowEnd.Add(DefaultSweepGrace))
	if res := mustSweep(t, newTestSweeper(t, pool, ing, clock)); res.Summarized != 1 {
		t.Fatalf("sweep: %+v", res)
	}
	w := windowClosure(t, pool, out.WindowID)
	c := canonicalOf(t, signalByID(t, pool, *w.summaryID))
	if c.Actor != (Actor{Type: "unknown", ID: WithheldActorID, Role: "affected"}) || c.Signal.DedupKey != "" || c.Signal.Count != 1 {
		t.Fatalf("summary actor %+v dedup %q count %d", c.Actor, c.Signal.DedupKey, c.Signal.Count)
	}
}

// The sweep prunes the rule state through the hook it was given.
func TestSweeperCallsPrune(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(floodStart)
	var got time.Time
	s, err := NewSweeper(SweeperConfig{
		DB: pool, Ingester: coalescingIngester(t, clock, nil), Now: clock.Now,
		Prune: func(_ context.Context, _ SweeperDB, now time.Time) error { got = now; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	mustSweep(t, s)
	if !got.Equal(floodStart) {
		t.Fatalf("prune called with %v, want %v", got, floodStart)
	}
	// At most once per PruneEvery.
	clock.Set(floodStart.Add(PruneEvery - time.Second))
	mustSweep(t, s)
	if !got.Equal(floodStart) {
		t.Fatalf("prune ran again after %v", got.Sub(floodStart))
	}
	clock.Set(floodStart.Add(PruneEvery))
	mustSweep(t, s)
	if !got.Equal(floodStart.Add(PruneEvery)) {
		t.Fatalf("prune not run after PruneEvery: last %v", got)
	}
}
