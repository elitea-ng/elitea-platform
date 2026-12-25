package requestlog

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
)

type recordingExecer struct {
	statements []string
	args       [][]any
	fail       map[string]error
}

func (r *recordingExecer) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	r.statements = append(r.statements, sql)
	r.args = append(r.args, args)
	for prefix, err := range r.fail {
		if strings.Contains(sql, prefix) {
			return pgconn.CommandTag{}, err
		}
	}
	return pgconn.CommandTag{}, nil
}

func TestWriteBatchWritesGuardrailVerdictsAfterTheLogRows(t *testing.T) {
	db := &recordingExecer{}
	store := NewStore(db)
	err := store.WriteBatch(context.Background(), []Record{{
		ProjectID: "00000000-0000-0000-0000-000000000042", ExecutionID: "exec-1", Route: "/llm/v1/chat/completions",
		Guardrails: []guardrail.Verdict{{Stage: "output", Row: "r", Detector: "secrets", DetectorType: "secrets",
			Action: "mask", Outcome: "masked", FailMode: "closed", Labels: []string{"github-token"}, Findings: 1, MaxScore: 1, Runs: 2}},
	}, {ProjectID: "00000000-0000-0000-0000-000000000042"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(db.statements) != 2 || !strings.Contains(db.statements[1], "gateway.guardrail_verdicts") {
		t.Fatalf("statements = %v", db.statements)
	}
	args := db.args[1]
	if len(args) != verdictColumnsPerRow {
		t.Fatalf("bound %d args for %d columns", len(args), verdictColumnsPerRow)
	}
	if args[3] != "exec-1" || args[6] != "r" || args[10] != "masked" {
		t.Fatalf("args = %v", args)
	}
}

func TestWriteBatchWithoutVerdictsWritesNoVerdictStatement(t *testing.T) {
	db := &recordingExecer{}
	if err := NewStore(db).WriteBatch(context.Background(), []Record{{ProjectID: "00000000-0000-0000-0000-000000000001"}}); err != nil {
		t.Fatal(err)
	}
	if len(db.statements) != 1 {
		t.Fatalf("statements = %v", db.statements)
	}
}

func TestMissingVerdictTableLatchesAndKeepsTheLogRows(t *testing.T) {
	db := &recordingExecer{fail: map[string]error{"guardrail_verdicts": &pgconn.PgError{Code: "42P01"}}}
	store := quickStore(db)
	rec := []Record{{ProjectID: "00000000-0000-0000-0000-000000000001", Guardrails: []guardrail.Verdict{{Outcome: "pass"}}}}
	if err := store.WriteBatch(context.Background(), rec); err != nil {
		t.Fatalf("a missing verdict table failed the batch: %v", err)
	}
	if err := store.WriteBatch(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	if len(db.statements) != 3 {
		t.Fatalf("the latch did not skip the second verdict insert: %v", db.statements)
	}
}

// pruneExecer reports a DELETE of `backlog` rows, at most the bound ($2) per
// statement, for each table.
type pruneExecer struct {
	backlog    map[string]int64
	statements map[string]int
	now        *time.Time
	step       time.Duration
}

func (p *pruneExecer) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	table := "gateway.llm_request_logs"
	if strings.Contains(sql, "guardrail_verdicts") {
		table = "gateway.guardrail_verdicts"
	}
	p.statements[table]++
	if p.now != nil {
		*p.now = p.now.Add(p.step)
	}
	limit, _ := args[1].(int)
	n := min(p.backlog[table], int64(limit))
	p.backlog[table] -= n
	return pgconn.NewCommandTag("DELETE " + strconv.FormatInt(n, 10)), nil
}

// TestPruneDeletesEveryExpiredVerdictInBatches is the regression for a prune
// that removed at most 10000 verdicts per hour. A request writes several
// verdicts, so the table outgrew its retention window. The prune now runs
// bounded batches until nothing expired is left.
func TestPruneDeletesEveryExpiredVerdictInBatches(t *testing.T) {
	db := &pruneExecer{
		backlog:    map[string]int64{"gateway.llm_request_logs": 25_000, "gateway.guardrail_verdicts": 125_000},
		statements: map[string]int{},
	}
	removed, err := NewStore(db).Prune(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if removed != 150_000 {
		t.Fatalf("removed = %d, want 150000", removed)
	}
	if db.backlog["gateway.guardrail_verdicts"] != 0 || db.backlog["gateway.llm_request_logs"] != 0 {
		t.Fatalf("expired rows remain: %v", db.backlog)
	}
	// 125000 rows in batches of 10000: 12 full batches and one short one.
	if got := db.statements["gateway.guardrail_verdicts"]; got != 13 {
		t.Fatalf("verdict DELETE statements = %d, want 13", got)
	}
}

// TestPruneStopsAtItsCaps keeps one prune bounded: at most pruneMaxBatches
// statements, and no new statement after pruneMaxDuration.
func TestPruneStopsAtItsCaps(t *testing.T) {
	db := &pruneExecer{
		backlog:    map[string]int64{"gateway.guardrail_verdicts": 100 * pruneMaxBatches * pruneBatchRows},
		statements: map[string]int{},
	}
	store := NewStore(db)
	removed, err := store.pruneVerdicts(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if db.statements["gateway.guardrail_verdicts"] != pruneMaxBatches || removed != pruneMaxBatches*pruneBatchRows {
		t.Fatalf("statements = %d, removed = %d", db.statements["gateway.guardrail_verdicts"], removed)
	}

	clock := time.Unix(0, 0)
	timed := &pruneExecer{
		backlog:    map[string]int64{"gateway.guardrail_verdicts": 100 * pruneMaxBatches * pruneBatchRows},
		statements: map[string]int{},
		now:        &clock,
		step:       pruneMaxDuration / 4,
	}
	store = NewStore(timed)
	store.now = func() time.Time { return clock }
	if _, err := store.pruneVerdicts(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := timed.statements["gateway.guardrail_verdicts"]; got != 4 {
		t.Fatalf("statements after the time cap = %d, want 4", got)
	}
}

// TestVerdictWriteFailureDoesNotFailTheLogBatch is the regression for a
// WriteBatch that returned the verdict error after the request log rows were
// committed: the Recorder then counted the whole batch as failed. The batch
// now succeeds, the verdicts are held (not dropped), and a clean shutdown
// counts what it still holds.
func TestVerdictWriteFailureDoesNotFailTheLogBatch(t *testing.T) {
	db := &recordingExecer{fail: map[string]error{"guardrail_verdicts": errors.New("connection reset")}}
	before := VerdictWriteFailures()
	rec := []Record{{ProjectID: "00000000-0000-0000-0000-000000000001", Guardrails: []guardrail.Verdict{{Outcome: "pass"}, {Outcome: "masked"}}}}
	store := quickStore(db)
	if err := store.WriteBatch(context.Background(), rec); err != nil {
		t.Fatalf("a verdict write failure failed the request log batch: %v", err)
	}
	if got := VerdictWriteFailures() - before; got != 0 {
		t.Fatalf("a failed verdict write dropped %d verdicts; they must be held", got)
	}
	if len(store.pendingVerdicts) != 2 {
		t.Fatalf("held %d verdicts, want 2", len(store.pendingVerdicts))
	}

	recorder := New(quickStore(db), nil)
	recorder.Record(rec[0])
	stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	before = VerdictWriteFailures()
	recorder.Stop(stop)
	if recorder.Written() != 1 || recorder.Failed() != 0 {
		t.Fatalf("written = %d, failed = %d; the log row was written", recorder.Written(), recorder.Failed())
	}
	if got := VerdictWriteFailures() - before; got != 2 {
		t.Fatalf("verdicts held at shutdown counted = %d, want 2", got)
	}
}

// The reliable verdict write of ADR-0058 E1.1 (#2342): a failed insert is
// retried and held, never dropped, until the bounded queue overflows.

// quickStore is a Store whose retry waits return at once.
func quickStore(db execer) *Store {
	store := NewStore(db)
	store.sleep = func(context.Context, time.Duration) {}
	return store
}

// scriptedExecer answers the verdict INSERTs from a script of errors, in
// order (nil = success; past the end, success), and records every verdict
// INSERT it accepted. Request-log INSERTs always succeed.
type scriptedExecer struct {
	script   []error
	always   error // when set, every verdict INSERT fails with it
	calls    int
	accepted [][]any
	columns  []string
}

func (s *scriptedExecer) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if !strings.Contains(sql, "guardrail_verdicts") {
		return pgconn.CommandTag{}, nil
	}
	call := s.calls
	s.calls++
	if s.always != nil {
		return pgconn.CommandTag{}, s.always
	}
	if call < len(s.script) && s.script[call] != nil {
		return pgconn.CommandTag{}, s.script[call]
	}
	s.accepted = append(s.accepted, args)
	s.columns = append(s.columns, sql[:strings.Index(sql, "VALUES")])
	return pgconn.CommandTag{}, nil
}

// acceptedRows is the number of verdict rows written.
func (s *scriptedExecer) acceptedRows() int {
	rows := 0
	for i, args := range s.accepted {
		perRow := legacyVerdictColumnsPerRow
		if strings.Contains(s.columns[i], "request_event_id") {
			perRow = verdictColumnsPerRow
		}
		rows += len(args) / perRow
	}
	return rows
}

func verdictRecord(n int) Record {
	verdicts := make([]guardrail.Verdict, n)
	for i := range verdicts {
		verdicts[i] = guardrail.Verdict{Stage: "input", Row: "r", Detector: "d", Outcome: "flagged", Findings: i}
	}
	return Record{ProjectID: "00000000-0000-0000-0000-000000000001", Guardrails: verdicts}
}

func TestVerdictsAreWrittenOnTheRetryAfterAFailedInsert(t *testing.T) {
	db := &scriptedExecer{script: []error{errors.New("connection reset")}}
	before := VerdictWriteFailures()
	if err := quickStore(db).WriteBatch(context.Background(), []Record{verdictRecord(3)}); err != nil {
		t.Fatal(err)
	}
	if db.calls != 2 || db.acceptedRows() != 3 {
		t.Fatalf("calls = %d, rows written = %d; want the 3 verdicts written on the retry", db.calls, db.acceptedRows())
	}
	if VerdictWriteFailures() != before {
		t.Fatal("a retried write counted a failure")
	}
}

func TestVerdictsFailingEveryRetryAreHeldAndWrittenByTheNextBatch(t *testing.T) {
	failures := make([]error, len(verdictRetryDelays)+1)
	for i := range failures {
		failures[i] = errors.New("connection reset")
	}
	db := &scriptedExecer{script: failures}
	var waits []time.Duration
	store := quickStore(db)
	store.sleep = func(_ context.Context, d time.Duration) { waits = append(waits, d) }
	if err := store.WriteBatch(context.Background(), []Record{verdictRecord(2)}); err != nil {
		t.Fatal(err)
	}
	if len(waits) != len(verdictRetryDelays) || db.acceptedRows() != 0 || len(store.pendingVerdicts) != 2 {
		t.Fatalf("waits = %v, written = %d, held = %d", waits, db.acceptedRows(), len(store.pendingVerdicts))
	}
	if err := store.WriteBatch(context.Background(), []Record{verdictRecord(1)}); err != nil {
		t.Fatal(err)
	}
	if db.acceptedRows() != 3 || len(store.pendingVerdicts) != 0 {
		t.Fatalf("written = %d, held = %d; want the held 2 and the new 1 written", db.acceptedRows(), len(store.pendingVerdicts))
	}
	// The held rows go first: the oldest verdict leads the INSERT.
	if got := db.accepted[0][13]; got != 0 {
		t.Fatalf("first row findings = %v, want the oldest held verdict", got)
	}
}

func TestVerdictsMissingIDColumnsAreWrittenWithoutThemAtOnce(t *testing.T) {
	db := &scriptedExecer{script: []error{&pgconn.PgError{Code: "42703", Message: `column "event_id" of relation "guardrail_verdicts" does not exist`}}}
	store := quickStore(db)
	waited := false
	store.sleep = func(context.Context, time.Duration) { waited = true }
	if err := store.WriteBatch(context.Background(), []Record{verdictRecord(2)}); err != nil {
		t.Fatal(err)
	}
	if waited || db.acceptedRows() != 2 || strings.Contains(db.columns[0], "event_id") {
		t.Fatalf("waited = %v, rows = %d, columns = %q; want the rows written at once without the ids", waited, db.acceptedRows(), db.columns)
	}
	// The latch holds: the next batch does not name the ids again.
	if err := store.WriteBatch(context.Background(), []Record{verdictRecord(1)}); err != nil {
		t.Fatal(err)
	}
	if db.calls != 3 || strings.Contains(db.columns[1], "event_id") {
		t.Fatalf("calls = %d, columns = %q; the latch did not hold", db.calls, db.columns)
	}
}

func TestVerdictsMissingTableAreHeldWithoutAnInBatchRetry(t *testing.T) {
	db := &scriptedExecer{script: []error{&pgconn.PgError{Code: "42P01"}}}
	clock := time.Unix(1_000, 0)
	store := quickStore(db)
	store.now = func() time.Time { return clock }
	waited := false
	store.sleep = func(context.Context, time.Duration) { waited = true }
	before := VerdictWriteFailures()
	if err := store.WriteBatch(context.Background(), []Record{verdictRecord(2)}); err != nil {
		t.Fatal(err)
	}
	if waited || db.calls != 1 || len(store.pendingVerdicts) != 2 || VerdictWriteFailures() != before {
		t.Fatalf("waited = %v, calls = %d, held = %d; want one attempt and both verdicts held", waited, db.calls, len(store.pendingVerdicts))
	}
	// While the latch holds, nothing is tried and the new verdicts are held too.
	if err := store.WriteBatch(context.Background(), []Record{verdictRecord(1)}); err != nil {
		t.Fatal(err)
	}
	if db.calls != 1 || len(store.pendingVerdicts) != 3 {
		t.Fatalf("calls = %d, held = %d", db.calls, len(store.pendingVerdicts))
	}
	// After the latch expires (the migration landed), all of them are written.
	clock = clock.Add(legacyColumnsRetry + time.Second)
	if err := store.WriteBatch(context.Background(), []Record{verdictRecord(1)}); err != nil {
		t.Fatal(err)
	}
	if db.acceptedRows() != 4 || len(store.pendingVerdicts) != 0 {
		t.Fatalf("written = %d, held = %d; want all 4 written", db.acceptedRows(), len(store.pendingVerdicts))
	}
}

func TestVerdictQueueOverflowDropsTheOldestAndCountsThem(t *testing.T) {
	db := &scriptedExecer{always: &pgconn.PgError{Code: "53300"}}
	store := quickStore(db)
	before := VerdictWriteFailures()
	// Fill the queue exactly, then overflow it by 5 with newer verdicts.
	full := verdictRecord(maxPendingVerdicts)
	if err := store.WriteBatch(context.Background(), []Record{full}); err != nil {
		t.Fatal(err)
	}
	if VerdictWriteFailures() != before {
		t.Fatal("a full, not overflowing, queue dropped verdicts")
	}
	newer := verdictRecord(5)
	for i := range newer.Guardrails {
		newer.Guardrails[i].Findings = maxPendingVerdicts + i
	}
	if err := store.WriteBatch(context.Background(), []Record{newer}); err != nil {
		t.Fatal(err)
	}
	if got := VerdictWriteFailures() - before; got != 5 {
		t.Fatalf("dropped count = %d, want 5", got)
	}
	held := store.pendingVerdicts
	if len(held) != maxPendingVerdicts {
		t.Fatalf("held %d, want %d", len(held), maxPendingVerdicts)
	}
	// Oldest dropped (findings 0..4), newest kept (the last 5 are the new ones).
	if held[0].verdict.Findings != 5 {
		t.Fatalf("oldest held findings = %d, want 5 (0..4 dropped)", held[0].verdict.Findings)
	}
	if last := held[len(held)-1].verdict.Findings; last != maxPendingVerdicts+4 {
		t.Fatalf("newest held findings = %d, want %d", last, maxPendingVerdicts+4)
	}
}

func TestVerdictRowsCarryTheirIDs(t *testing.T) {
	db := &scriptedExecer{}
	request := [16]byte{1}
	verdict := [16]byte{2}
	record := verdictRecord(1)
	record.Guardrails[0].EventID = verdict
	record.Guardrails[0].RequestEventID = request
	if err := quickStore(db).WriteBatch(context.Background(), []Record{record}); err != nil {
		t.Fatal(err)
	}
	args := db.accepted[0]
	if len(args) != verdictColumnsPerRow || args[17] != record.Guardrails[0].EventID.String() || args[18] != record.Guardrails[0].RequestEventID.String() {
		t.Fatalf("args = %v", args)
	}
}
