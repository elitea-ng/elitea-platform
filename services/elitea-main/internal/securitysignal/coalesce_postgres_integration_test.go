package securitysignal

// Coalescing windows (issue #2329) against a real PostgreSQL built from the
// ledgered migration corpus. Runs when ELITEA_TEST_DATABASE_URL is set;
// skips otherwise (newLedgerPool). The ingest clock is a test clock: no test
// sleeps.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

// testClock is a settable ingest clock.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock(at time.Time) *testClock { return &testClock{now: at} }

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = at
}

// fixtureDailyType is the shape access.admin_local_signin needs (ADR-0059
// R2.4): one window per person per day.
const fixtureDailyType = "test.daily_signin_fixture"

func coalescingRegistry(t *testing.T) *Registry {
	t.Helper()
	r, err := buildRegistry(builtinSets, builtinDetectors)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Register(Type{
		Name: fixtureDailyType, Title: "Fixture: daily sign-in",
		Dispositions: []Disposition{DispositionObserved},
		Severity:     []SeverityRow{{Disposition: DispositionObserved, Severity: SeverityHigh}},
		Window:       24 * time.Hour, Key: KeySubject,
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

func coalescingIngester(t *testing.T, clock *testClock, counters RuleCounters) *Ingester {
	t.Helper()
	return NewIngester(IngesterConfig{Keys: testKeys(), Registry: coalescingRegistry(t), Now: clock.Now, Counters: counters})
}

// equalInput is one of many equal signals: a new event id, run and
// conversation each time, the same dedup key.
func equalInput(n int) Input {
	in := validInput()
	in.ExecutionID = "exec-flood-" + strconv.Itoa(n)
	in.ConversationID = uuid.NewString()
	return in
}

type windowState struct {
	id                                    objectids.ObjectID
	key, partition                        string
	start, end                            time.Time
	firstEvent                            string
	count                                 int64
	foldedEvents, foldedRuns, foldedConvs []string
}

func windowByID(t *testing.T, pool *pgxpool.Pool, id objectids.ObjectID) windowState {
	t.Helper()
	var w windowState
	if err := pool.QueryRow(context.Background(), `
SELECT id, window_key, partition, window_start, window_end, first_event_id::text, count,
       folded_event_ids::text[], folded_run_ids, folded_conversation_ids::text[]
  FROM elitea_runtime.security_signal_windows WHERE id = $1`, id).Scan(
		&w.id, &w.key, &w.partition, &w.start, &w.end, &w.firstEvent, &w.count,
		&w.foldedEvents, &w.foldedRuns, &w.foldedConvs); err != nil {
		t.Fatalf("read window %d: %v", id, err)
	}
	return w
}

func countRows(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func mustIngest(t *testing.T, pool *pgxpool.Pool, ing *Ingester, in Input) (Row, Outcome) {
	t.Helper()
	return ingestOne(t, pool, ing, in)
}

// flood ingests the first signal and n further equal ones, alternating
// between the ingesters (one per replica), and returns the first outcome.
func flood(t *testing.T, pool *pgxpool.Pool, ings []*Ingester, n int) (Row, Outcome, []Input) {
	t.Helper()
	first := equalInput(0)
	row, out := mustIngest(t, pool, ings[0], first)
	if out.Coalesced || !out.WindowID.Valid() || row.ID == 0 {
		t.Fatalf("the first signal: %+v %+v", out, row)
	}
	inputs := []Input{first}
	for k := 1; k <= n; k++ {
		in := equalInput(k)
		_, o := mustIngest(t, pool, ings[k%len(ings)], in)
		if !o.Coalesced || o.Duplicate || o.WindowID != out.WindowID {
			t.Fatalf("signal %d: %+v (window %d)", k, o, out.WindowID)
		}
		inputs = append(inputs, in)
	}
	return row, out, inputs
}

func checkFlood(t *testing.T, pool *pgxpool.Pool, first Row, out Outcome, inputs []Input) {
	t.Helper()
	if n := countSignals(t, pool, `signal_type = 'content.prompt_injection'`); n != 1 {
		t.Fatalf("%d ledger rows, want the first only", n)
	}
	w := windowByID(t, pool, out.WindowID)
	if w.count != int64(len(inputs)-1) || w.firstEvent != first.EventID {
		t.Fatalf("window count %d first %s, want %d and %s", w.count, w.firstEvent, len(inputs)-1, first.EventID)
	}
	if len(w.foldedEvents) != maxFolded || len(w.foldedRuns) != maxFolded || len(w.foldedConvs) != maxFolded {
		t.Fatalf("folded lists %d/%d/%d, want %d each", len(w.foldedEvents), len(w.foldedRuns), len(w.foldedConvs), maxFolded)
	}
	// The folded ids are those of the first later signals, in order.
	for k, id := range w.foldedEvents {
		if id != inputs[k+1].EventID || w.foldedRuns[k] != inputs[k+1].ExecutionID || w.foldedConvs[k] != inputs[k+1].ConversationID {
			t.Fatalf("folded %d: %s %s %s", k, id, w.foldedRuns[k], w.foldedConvs[k])
		}
	}
	if report := verifyEpoch(t, pool, PartitionFor(objectids.ProjectIDFromTestNumber(uint64(7))), 1); report.Break != nil || report.Checked == 0 {
		t.Fatalf("chain does not verify: %+v", report)
	}
}

func TestCoalesceNinetyNineEqualSignalsWriteNoLedgerRow(t *testing.T) {
	pool := newLedgerPool(t, 8)
	clock := newTestClock(time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC))
	first, out, inputs := flood(t, pool, []*Ingester{coalescingIngester(t, clock, nil)}, 99)
	checkFlood(t, pool, first, out, inputs)
}

func TestCoalesceAcrossTwoReplicas(t *testing.T) {
	pool := newLedgerPool(t, 8)
	other := newPoolOnSameDatabase(t, pool, 8)
	clock := newTestClock(time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC))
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
			t.Fatalf("signal %d on replica %d: %+v", k, k%2, o)
		}
		inputs = append(inputs, in)
	}
	checkFlood(t, pool, row, out, inputs)
}

// newPoolOnSameDatabase opens a second pool on the database of pool: a
// second replica.
func newPoolOnSameDatabase(t *testing.T, pool *pgxpool.Pool, maxConns int32) *pgxpool.Pool {
	t.Helper()
	config := pool.Config().Copy()
	config.MaxConns = maxConns
	other, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	return other
}

func TestCoalesceRacingReplicasGiveOneFirstRow(t *testing.T) {
	pool := newLedgerPool(t, 20)
	other := newPoolOnSameDatabase(t, pool, 20)
	clock := newTestClock(time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC))
	ings := []*Ingester{coalescingIngester(t, clock, nil), coalescingIngester(t, clock, nil)}
	pools := []*pgxpool.Pool{pool, other}
	const racers = 16
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		firsts  int
		windows = map[objectids.ObjectID]bool{}
		errs    []error
	)
	start := make(chan struct{})
	for k := range racers {
		wg.Go(func() {
			<-start
			var out Outcome
			err := pgx.BeginFunc(context.Background(), pools[k%2], func(tx pgx.Tx) error {
				var err error
				_, out, err = ings[k%2].IngestWithOutcome(context.Background(), tx, equalInput(k))
				return err
			})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			if !out.Coalesced {
				firsts++
			}
			windows[out.WindowID] = true
		})
	}
	close(start)
	wg.Wait()
	if len(errs) != 0 {
		t.Fatalf("racing ingests: %v", errs)
	}
	if firsts != 1 || len(windows) != 1 {
		t.Fatalf("%d first rows over %d windows, want one", firsts, len(windows))
	}
	if n := countSignals(t, pool, `true`); n != 1 {
		t.Fatalf("%d ledger rows, want 1", n)
	}
	for id := range windows {
		if w := windowByID(t, pool, id); w.count != racers-1 {
			t.Fatalf("window count %d, want %d", w.count, racers-1)
		}
	}
}

func TestCoalesceClientKeyIsPartOfTheKeyWithNoSubject(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC))
	ing := coalescingIngester(t, clock, nil)
	noSubject := func(clientKey string) Input {
		in := validInput()
		in.Actor = InputActor{Type: "unknown"}
		in.ClientKey = clientKey
		return in
	}
	_, a := mustIngest(t, pool, ing, noSubject("203.0.113.7"))
	_, b := mustIngest(t, pool, ing, noSubject("198.51.100.9"))
	_, again := mustIngest(t, pool, ing, noSubject("203.0.113.7"))
	if a.Coalesced || b.Coalesced || a.WindowID == b.WindowID {
		t.Fatalf("two clients did not give two first rows: %+v %+v", a, b)
	}
	if !again.Coalesced || again.WindowID != a.WindowID {
		t.Fatalf("the same client again was not folded: %+v", again)
	}
	if n := countSignals(t, pool, `true`); n != 2 {
		t.Fatalf("%d ledger rows, want 2", n)
	}
}

func dailyInput(userID objectids.UserID, projectID int64) Input {
	in := validInput()
	in.Type, in.Disposition = fixtureDailyType, DispositionObserved
	in.Actor = InputActor{Type: "user", UserID: userID, Role: "subject"}
	in.ProjectID = objectids.ProjectIDFromTestNumber(uint64(projectID))
	return in
}

func TestCoalesceOneRowPerPersonPerDay(t *testing.T) {
	pool := newLedgerPool(t, 4)
	day := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	clock := newTestClock(day.Add(8 * time.Hour))
	ing := coalescingIngester(t, clock, nil)
	firsts := map[string]int{}
	signin := func(user objectids.UserID, at time.Time, mutate func(*Input)) {
		clock.Set(at)
		in := dailyInput(user, 0)
		if mutate != nil {
			mutate(&in)
		}
		if _, out := mustIngest(t, pool, ing, in); !out.Coalesced {
			firsts[fmt.Sprintf("%s/%s", user, at.Format(time.DateOnly))]++
		}
	}
	// Person 11 signs in three times on day one, with a different agent
	// and client each time: the subject key ignores them.
	signin(objectids.UserIDFromTestNumber(11), day.Add(8*time.Hour), nil)
	signin(objectids.UserIDFromTestNumber(11), day.Add(13*time.Hour), func(in *Input) {
		in.Target = &Target{Type: "application", ID: objectids.ApplicationIDFromTestNumber(5).String()}
	})
	signin(objectids.UserIDFromTestNumber(11), day.Add(23*time.Hour+59*time.Minute), func(in *Input) { in.ClientKey = "203.0.113.7" })
	signin(objectids.UserIDFromTestNumber(12), day.Add(9*time.Hour), nil)
	signin(objectids.UserIDFromTestNumber(12), day.Add(10*time.Hour), nil)
	// Day two: one more row per person.
	signin(objectids.UserIDFromTestNumber(11), day.Add(24*time.Hour), nil)
	signin(objectids.UserIDFromTestNumber(12), day.Add(47*time.Hour), nil)
	want := map[string]int{"00000000-0000-0000-0000-000000000011/2026-12-02": 1, "00000000-0000-0000-0000-000000000012/2026-12-02": 1, "00000000-0000-0000-0000-000000000011/2026-12-03": 1, "00000000-0000-0000-0000-000000000012/2026-12-03": 1}
	if fmt.Sprint(firsts) != fmt.Sprint(want) {
		t.Fatalf("first rows %v, want %v", firsts, want)
	}
	if n := countSignals(t, pool, `signal_type = $1`, fixtureDailyType); n != 4 {
		t.Fatalf("%d ledger rows, want one per person per day (4)", n)
	}
	var starts []time.Time
	rows, err := pool.Query(context.Background(), `SELECT DISTINCT window_start FROM elitea_runtime.security_signal_windows ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	starts, err = pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		t.Fatal(err)
	}
	if len(starts) != 2 || !starts[0].Equal(day) || !starts[1].Equal(day.Add(24*time.Hour)) {
		t.Fatalf("window starts %v, want two UTC midnights", starts)
	}
}

func TestCoalesceNoticeReferenceOfTheFiftiethSignalResolvesToTheWindow(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC))
	ing := coalescingIngester(t, clock, nil)
	var (
		firstRow   Row
		windowID   objectids.ObjectID
		references []string
	)
	for k := 1; k <= 50; k++ {
		in := equalInput(k)
		in.NoticeReference = NewReference()
		references = append(references, in.NoticeReference)
		row, out := mustIngest(t, pool, ing, in)
		if k == 1 {
			firstRow, windowID = row, out.WindowID
		}
	}
	ref, ok, err := ResolveReference(context.Background(), pool, references[49])
	if err != nil || !ok {
		t.Fatalf("resolve the 50th reference: %v %v", ok, err)
	}
	if ref.WindowID != windowID || ref.SignalID != 0 || ref.Partition != "00000000-0000-0000-0000-000000000007" {
		t.Fatalf("the 50th reference resolved to %+v, want window %d", ref, windowID)
	}
	ref, ok, err = ResolveReference(context.Background(), pool, references[0])
	if err != nil || !ok || ref.SignalID != firstRow.ID || ref.WindowID.Valid() {
		t.Fatalf("the first reference resolved to %+v %v %v, want signal %d", ref, ok, err, firstRow.ID)
	}
	if _, ok, err := ResolveReference(context.Background(), pool, NewReference()); ok || err != nil {
		t.Fatalf("an unknown reference resolved: %v %v", ok, err)
	}
	if _, _, err := ResolveReference(context.Background(), pool, "not-a-reference"); !errors.Is(err, ErrInvalidReference) {
		t.Fatalf("a malformed reference: %v", err)
	}
	// The summary the sweeper writes later is reachable from the window.
	if _, err := pool.Exec(context.Background(), `UPDATE elitea_runtime.security_signal_windows
   SET closed_at = now(), summary_signal_id = $2 WHERE id = $1`, windowID, firstRow.ID); err != nil {
		t.Fatal(err)
	}
	if ref, _, _ := ResolveReference(context.Background(), pool, references[49]); ref.SummarySignalID != firstRow.ID {
		t.Fatalf("the window's summary is not reachable: %+v", ref)
	}
}

func TestCoalesceWindowEdges(t *testing.T) {
	pool := newLedgerPool(t, 4)
	edge := time.Date(2026, 12, 2, 9, 1, 0, 0, time.UTC) // a multiple of 60 s
	clock := newTestClock(edge.Add(-time.Nanosecond))
	ing := coalescingIngester(t, clock, nil)
	_, before := mustIngest(t, pool, ing, equalInput(1))
	clock.Set(edge)
	_, atEdge := mustIngest(t, pool, ing, equalInput(2))
	_, atEdgeAgain := mustIngest(t, pool, ing, equalInput(3))
	if before.Coalesced || atEdge.Coalesced || before.WindowID == atEdge.WindowID {
		t.Fatalf("a signal exactly at the edge did not open the next window: %+v %+v", before, atEdge)
	}
	if !atEdgeAgain.Coalesced || atEdgeAgain.WindowID != atEdge.WindowID {
		t.Fatalf("a second signal at the edge made another first row: %+v", atEdgeAgain)
	}
	w := windowByID(t, pool, atEdge.WindowID)
	if !w.start.Equal(edge) || !w.end.Equal(edge.Add(DefaultWindow)) {
		t.Fatalf("window [%s, %s), want [%s, +60s)", w.start, w.end, edge)
	}
	if prev := windowByID(t, pool, before.WindowID); !prev.end.Equal(edge) {
		t.Fatalf("the previous window ends at %s, want %s", prev.end, edge)
	}

	// The earlier window is still open (not swept) and ended: it does not
	// block the next window of its key.
	clock.Set(edge.Add(10 * time.Minute))
	if _, later := mustIngest(t, pool, ing, equalInput(4)); later.Coalesced {
		t.Fatalf("an ended, unswept window blocked the next one: %+v", later)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_windows WHERE closed_at IS NULL`); n != 3 {
		t.Fatalf("%d open windows, want 3", n)
	}
}

func TestCoalesceClosedWindowTakesNoFold(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC))
	ing := coalescingIngester(t, clock, nil)
	_, first := mustIngest(t, pool, ing, equalInput(1))
	mustIngest(t, pool, ing, equalInput(2))
	if _, err := pool.Exec(context.Background(), `UPDATE elitea_runtime.security_signal_windows SET closed_at = now() WHERE id = $1`, first.WindowID); err != nil {
		t.Fatal(err)
	}
	row, late := mustIngest(t, pool, ing, equalInput(3))
	if late.Coalesced || late.WindowID.Valid() || row.ID == 0 {
		t.Fatalf("a late signal of a closed window: %+v", late)
	}
	if w := windowByID(t, pool, first.WindowID); w.count != 1 {
		t.Fatalf("a closed window changed: count %d", w.count)
	}
	if n := countSignals(t, pool, `true`); n != 2 {
		t.Fatalf("%d ledger rows, want the first and the late one", n)
	}
}

func TestCoalesceRedelivery(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC))
	ing := coalescingIngester(t, clock, nil)
	var inputs []Input
	for k := 0; k <= 25; k++ {
		in := equalInput(k)
		if k%2 == 0 {
			in.NoticeReference = NewReference()
		}
		mustIngest(t, pool, ing, in)
		inputs = append(inputs, in)
	}
	_, firstOut := mustIngest(t, pool, ing, inputs[0])
	windowID := windowByID(t, pool, countWindowID(t, pool)).id
	count := func() int64 { return windowByID(t, pool, windowID).count }
	if !firstOut.Duplicate || firstOut.Coalesced {
		t.Fatalf("the first signal again: %+v", firstOut)
	}
	base := count()
	for _, c := range []struct {
		name string
		in   Input
		want int64
	}{
		{"folded, with a reference, within the cap", inputs[2], 0},
		{"folded, without a reference, within the cap", inputs[3], 0},
		{"folded, with a reference, past the cap", inputs[24], 0},
		// Past the cap and with no reference the redelivery cannot be
		// recognised: counted again (count is "at least", a documented
		// decision).
		{"folded, without a reference, past the cap", inputs[25], 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := count()
			_, out := mustIngest(t, pool, ing, c.in)
			if got := count() - before; got != c.want {
				t.Fatalf("count moved by %d, want %d (%+v)", got, c.want, out)
			}
			if c.want == 0 && (!out.Duplicate || !out.Coalesced || out.WindowID != windowID) {
				t.Fatalf("outcome %+v, want a coalesced duplicate of window %d", out, windowID)
			}
		})
	}
	if base != 25 {
		t.Fatalf("window count %d before the redeliveries, want 25", base)
	}
	// 13 producer references, and one minted at ingest for the first folded
	// refusal sent without one (E6.8): later minted ones, the redelivery
	// past the cap included, find the window referenced and write none.
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_references`); n != 14 {
		t.Fatalf("%d references, want 14", n)
	}
}

func countWindowID(t *testing.T, pool *pgxpool.Pool) objectids.ObjectID {
	t.Helper()
	var id objectids.ObjectID
	if err := pool.QueryRow(context.Background(), `SELECT id FROM elitea_runtime.security_signal_windows`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// keyed is a signal whose window key is set by its agent and project.
func keyed(projectID int64, agent string) Input {
	in := validInput()
	in.ProjectID = objectids.ProjectIDFromTestNumber(uint64(projectID))
	if n, err := strconv.ParseUint(agent, 10, 64); err == nil {
		agent = objectids.ApplicationIDFromTestNumber(n).String() // an agent is a GUID after the switch
	}
	in.Target = &Target{Type: "application", ID: agent}
	return in
}

func TestCoalesceBatchWithSeveralWindowKeys(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC))
	ing := coalescingIngester(t, clock, nil)
	inputs := []Input{keyed(9, "1"), keyed(7, "2"), keyed(9, "1"), keyed(7, "3"), keyed(7, "2"), keyed(9, "1")}
	inputs[2].NoticeReference = NewReference()
	var results []BatchResult
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		var err error
		results, err = ing.IngestBatch(context.Background(), tx, inputs)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wantCoalesced := []bool{false, false, true, false, true, true}
	for k, r := range results {
		if r.Err != nil || r.Outcome.Coalesced != wantCoalesced[k] {
			t.Fatalf("input %d: %+v %v", k, r.Outcome, r.Err)
		}
	}
	if results[2].Outcome.WindowID != results[0].Outcome.WindowID || results[4].Outcome.WindowID != results[1].Outcome.WindowID {
		t.Fatalf("folds landed in the wrong windows: %+v", results)
	}
	if n := countSignals(t, pool, `true`); n != 3 {
		t.Fatalf("%d ledger rows, want 3", n)
	}
	if w := windowByID(t, pool, results[0].Outcome.WindowID); w.count != 2 || w.firstEvent != results[0].Row.EventID {
		t.Fatalf("window of 9/1: %+v", w)
	}
	if ref, ok, _ := ResolveReference(context.Background(), pool, inputs[2].NoticeReference); !ok || ref.WindowID != results[0].Outcome.WindowID {
		t.Fatalf("a folded batch reference: %+v", ref)
	}
	for _, p := range []int64{7, 9} {
		if report := verifyEpoch(t, pool, PartitionFor(objectids.ProjectIDFromTestNumber(uint64(p))), 1); report.Break != nil || report.Checked == 0 {
			t.Fatalf("partition %d: %+v", p, report)
		}
	}
}

func TestCoalesceConcurrentBatchesDoNotDeadlock(t *testing.T) {
	pool := newLedgerPool(t, 8)
	clock := newTestClock(time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC))
	ing := coalescingIngester(t, clock, nil)
	// Two batches in opposite orders over two partitions and four window
	// keys, and two transactions of single ingests that take two window
	// keys of one partition in opposite orders. (Single ingests over
	// several partitions in one transaction lock partitions in call order,
	// as before coalescing; AppendAll and IngestBatch are the ordered way.)
	// Two more batches each mix a raw signal and a summary in opposite
	// partitions: a summary's partition is locked with the others, before
	// any window row.
	orders := [][]Input{
		{keyed(7, "1"), keyed(9, "2"), keyed(7, "3"), keyed(9, "4")},
		{keyed(9, "4"), keyed(7, "3"), keyed(9, "2"), keyed(7, "1")},
		{keyed(7, "1"), keyed(7, "3")},
		{keyed(7, "3"), keyed(7, "1")},
		{keyed(9, "5"), summaryOf(keyed(3, "9"))},
		{keyed(3, "6"), summaryOf(keyed(9, "9"))},
	}
	const rounds = 25
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for g := range len(orders) {
		wg.Go(func() {
			for range rounds {
				err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
					var inputs []Input
					for _, in := range orders[g] {
						in.EventID = uuid.NewString()
						inputs = append(inputs, in)
					}
					if g == 2 || g == 3 {
						for _, in := range inputs {
							if _, err := ing.Ingest(context.Background(), tx, in); err != nil {
								return err
							}
						}
						return nil
					}
					results, err := ing.IngestBatch(context.Background(), tx, inputs)
					if err != nil {
						return err
					}
					for _, r := range results {
						if r.Err != nil {
							return r.Err
						}
					}
					return nil
				})
				if err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
			t.Fatalf("deadlock: %v", err)
		}
	}
	if len(errs) != 0 {
		t.Fatalf("concurrent batches: %v", errs[0])
	}
	// One first row per window key (6) and every summary.
	if n, want := countSignals(t, pool, `true`), 6+2*rounds; n != want {
		t.Fatalf("%d ledger rows, want %d", n, want)
	}
	if want := 14*rounds - 6; countRows(t, pool, `SELECT sum(count)::int FROM elitea_runtime.security_signal_windows`) != want {
		t.Fatalf("folded count is not %d", want)
	}
}

func summaryOf(in Input) Input {
	in.Summary = &Summary{Count: 3, Folded: []string{uuid.NewString()}}
	return in
}

func TestCoalesceRedeliveryAfterTheWindowRolledOver(t *testing.T) {
	pool := newLedgerPool(t, 4)
	start := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	clock := newTestClock(start.Add(10 * time.Second))
	ing := coalescingIngester(t, clock, nil)
	_, first := mustIngest(t, pool, ing, equalInput(1))
	folded := equalInput(2)
	mustIngest(t, pool, ing, folded)
	clock.Set(start.Add(90 * time.Second))
	if _, out := mustIngest(t, pool, ing, folded); !out.Duplicate || !out.Coalesced || out.WindowID != first.WindowID {
		t.Fatalf("a folded signal redelivered in the next window: %+v", out)
	}
	if n := countSignals(t, pool, `true`); n != 1 {
		t.Fatalf("%d ledger rows, want 1", n)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_windows`); n != 1 {
		t.Fatalf("%d windows, want 1 (the redelivery opened none)", n)
	}
	// A new signal in the next window still opens it.
	if _, out := mustIngest(t, pool, ing, equalInput(3)); out.Coalesced || out.Duplicate {
		t.Fatalf("a new signal in the next window: %+v", out)
	}
}

func TestCoalesceBatchRepeatOfAFoldedEventCarriesItsWindow(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC))
	ing := coalescingIngester(t, clock, nil)
	a, b := equalInput(1), equalInput(2)
	var results []BatchResult
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		var err error
		results, err = ing.IngestBatch(context.Background(), tx, []Input{a, b, b})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	window := results[0].Outcome.WindowID
	if !results[1].Outcome.Coalesced || results[1].Outcome.WindowID != window {
		t.Fatalf("b: %+v", results[1].Outcome)
	}
	if o := results[2].Outcome; !o.Duplicate || !o.Coalesced || o.WindowID != window {
		t.Fatalf("the repeat of a folded b: %+v", o)
	}
	if w := windowByID(t, pool, window); w.count != 1 {
		t.Fatalf("window count %d, want 1", w.count)
	}
}

func TestCoalesceReusedNoticeReferenceNeverDropsASignal(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC))
	ing := coalescingIngester(t, clock, nil)
	ref := NewReference()
	first := equalInput(1)
	first.NoticeReference = ref
	firstRow, firstOut := mustIngest(t, pool, ing, first)

	// A reference of a ledger row reused by another signal: stored
	// without the reference (here folded), the reference keeps its row.
	other := equalInput(2)
	other.NoticeReference = ref
	if _, out := mustIngest(t, pool, ing, other); out.Duplicate || !out.Coalesced {
		t.Fatalf("a signal reusing a ledger row's reference: %+v", out)
	}
	if r, _, _ := ResolveReference(context.Background(), pool, ref); r.SignalID != firstRow.ID {
		t.Fatalf("the reference moved: %+v", r)
	}

	// A reference of a window that lists every folded id, reused by a
	// signal it does not hold: folded without the reference.
	windowRef := NewReference()
	folded := equalInput(3)
	folded.NoticeReference = windowRef
	mustIngest(t, pool, ing, folded)
	reuse := equalInput(4)
	reuse.NoticeReference = windowRef
	if _, out := mustIngest(t, pool, ing, reuse); out.Duplicate || !out.Coalesced {
		t.Fatalf("a signal reusing a window's reference: %+v", out)
	}
	if w := windowByID(t, pool, firstOut.WindowID); w.count != 3 {
		t.Fatalf("window count %d, want 3", w.count)
	}

	// Past the folded cap the window cannot tell: the reference decides,
	// a redelivery (documented).
	for k := 5; k < 30; k++ {
		mustIngest(t, pool, ing, equalInput(k))
	}
	late := equalInput(31)
	late.NoticeReference = windowRef
	if _, out := mustIngest(t, pool, ing, late); !out.Duplicate || !out.Coalesced {
		t.Fatalf("a reference past the cap: %+v", out)
	}
}

func markErasurePending(t *testing.T, pool *pgxpool.Pool, userID objectids.UserID) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := SurrogateFor(ctx, tx, userID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_subjects SET erasure_pending = true WHERE user_id = $1`, userID); err != nil {
		t.Fatal(err)
	}
}

func TestCoalesceWithheldSignalsKeepTheNoSubjectKey(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC))
	ing := coalescingIngester(t, clock, nil)
	markErasurePending(t, pool, objectids.UserIDFromTestNumber(41))
	markErasurePending(t, pool, objectids.UserIDFromTestNumber(42))
	for _, c := range []struct {
		name string
		in   func(user objectids.UserID) Input
	}{
		{"dedup-keyed type", func(user objectids.UserID) Input {
			in := validInput()
			in.Actor.UserID = user
			return in
		}},
		{"subject-keyed type", func(user objectids.UserID) Input { return dailyInput(user, 7) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, a := mustIngest(t, pool, ing, c.in(objectids.UserIDFromTestNumber(41)))
			_, b := mustIngest(t, pool, ing, c.in(objectids.UserIDFromTestNumber(42)))
			if !a.Withheld || !b.Withheld || a.Coalesced || !b.Coalesced || a.WindowID != b.WindowID {
				t.Fatalf("two withheld persons did not share one window: %+v %+v", a, b)
			}
			in := c.in(objectids.UserIDFromTestNumber(41))
			want, err := DedupKey(testKeys(), DedupFields{Type: in.Type, ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)), Disposition: in.Disposition})
			if err != nil {
				t.Fatal(err)
			}
			if w := windowByID(t, pool, a.WindowID); w.key != want {
				t.Fatalf("withheld window key %s, want the no-subject dedup key %s", w.key, want)
			}
		})
	}
}

func TestCoalesceWindowNeverCarriesAnotherProjectsIDs(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC))
	ing := coalescingIngester(t, clock, nil)
	byProject := map[int64][]string{}
	for k := range 12 {
		project := []int64{7, 9}[k%2]
		for _, in := range []Input{dailyInput(objectids.UserIDFromTestNumber(11), project), keyed(project, "1")} {
			in.ConversationID = uuid.NewString()
			mustIngest(t, pool, ing, in)
			byProject[project] = append(byProject[project], in.EventID, in.ConversationID)
		}
	}
	rows, err := pool.Query(context.Background(), `SELECT id FROM elitea_runtime.security_signal_windows`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[objectids.ObjectID])
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 4 {
		t.Fatalf("%d windows, want one per type per project (4)", len(ids))
	}
	for _, id := range ids {
		w := windowByID(t, pool, id)
		project := numberOfTestGUID(w.partition)
		for _, folded := range append(append([]string{w.firstEvent}, w.foldedEvents...), w.foldedConvs...) {
			if !slices.Contains(byProject[project], folded) {
				t.Fatalf("window %d of partition %s carries %s of another project", id, w.partition, folded)
			}
		}
	}
}

// countingCounters records every signal the rule counter hook sees.
type countingCounters struct {
	mu   sync.Mutex
	seen []string
}

func (c *countingCounters) ObserveSignal(_ context.Context, _ pgx.Tx, e Entry, _ DerivedWriter) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = append(c.seen, e.EventID)
	return nil
}

func TestCoalesceRuleCountersSeeEveryRawSignalAndSummariesAreNotCoalesced(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC))
	counters := &countingCounters{}
	ing := coalescingIngester(t, clock, counters)
	for k := range 30 {
		mustIngest(t, pool, ing, equalInput(k))
	}
	if len(counters.seen) != 30 {
		t.Fatalf("the hook saw %d signals, want every raw signal (30)", len(counters.seen))
	}
	for range 2 {
		in := equalInput(99)
		in.Summary = &Summary{Count: 29, Folded: []string{uuid.NewString()}}
		if _, out := mustIngest(t, pool, ing, in); out.Coalesced || out.WindowID.Valid() {
			t.Fatalf("a summary signal was coalesced: %+v", out)
		}
	}
	if len(counters.seen) != 30 {
		t.Fatalf("the hook saw a summary signal")
	}
	if n := countSignals(t, pool, `true`); n != 3 {
		t.Fatalf("%d ledger rows, want the first and two summaries", n)
	}
}

func TestCoalesceReferencesTableHoldsTwoIdsAndATime(t *testing.T) {
	pool := newLedgerPool(t, 2)
	rows, err := pool.Query(context.Background(), `
SELECT column_name || ' ' || data_type FROM information_schema.columns
 WHERE table_schema = 'elitea_runtime' AND table_name = 'security_signal_references'
 ORDER BY ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	cols, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"reference uuid", "signal_id bigint", "window_id bigint", "created_at timestamp with time zone"}
	if !slices.Equal(cols, want) {
		t.Fatalf("columns %v, want %v", cols, want)
	}
}

func TestCoalesceWithheldFoldIsLoggedAndCountedAsWithheld(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 2, 9, 0, 10, 0, time.UTC))
	var logs bytes.Buffer
	reader := sdkmetric.NewManualReader()
	ing := NewIngester(IngesterConfig{
		Keys: testKeys(), Registry: coalescingRegistry(t), Now: clock.Now,
		Logger: slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Meter:  sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"),
	})
	markErasurePending(t, pool, objectids.UserIDFromTestNumber(41))
	first, second := validInput(), validInput()
	first.Actor.UserID, second.Actor.UserID = objectids.UserIDFromTestNumber(41), objectids.UserIDFromTestNumber(41)
	mustIngest(t, pool, ing, first)
	if _, out := mustIngest(t, pool, ing, second); !out.Coalesced || !out.Withheld {
		t.Fatalf("the second withheld signal: %+v", out)
	}
	if !bytes.Contains(logs.Bytes(), []byte(`"event_id":"`+second.EventID+`","partition":"`+testProjectOf(7).String()+`"`)) {
		t.Fatalf("the folded withheld signal is not logged with its ids: %s", logs.String())
	}
	if got := ingestCounts(t, reader); got["subject_withheld/"] != 2 || got["coalesced/"] != 0 {
		t.Fatalf("counts %v, want both as subject_withheld", got)
	}
}
