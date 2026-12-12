package auditexport

// Per-partition positions and the per-sink delivery_seq counter (ADR-0058
// decision 6, E11.2b, issue 2711), against a real PostgreSQL. No production
// stream has more than one partition yet (the signal stream of E0.8a is the
// first), so these tests drive the relay over a partitioned test table
// through the same code a production stream uses.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const partitionTestStream = "partition_test"

const createPartitionTestTableSQL = `
CREATE TABLE public.export_partition_test (
    id            bigserial PRIMARY KEY,
    partition_key text NOT NULL CHECK (partition_key <> ''),
    export_txid   bigint NOT NULL DEFAULT pg_current_xact_id()::text::bigint
)`

var partitionTestSpec = streamSpec{
	stream:      partitionTestStream,
	partitioned: true,
	newestSQL: `SELECT DISTINCT ON (partition_key) partition_key, export_txid, id
  FROM public.export_partition_test
 ORDER BY partition_key, export_txid DESC, id DESC`,
	rowsSQL: `
SELECT export_txid, id, partition_key FROM public.export_partition_test
 WHERE partition_key = $4
   AND (export_txid, id) > ($1::bigint, $2::bigint)
   AND export_txid < pg_snapshot_xmin(pg_current_snapshot())::text::bigint
 ORDER BY export_txid, id
 LIMIT $3`,
	scan: func(rows pgx.Rows) ([]Event, []position, error) {
		defer rows.Close()
		var (
			events    []Event
			positions []position
		)
		for rows.Next() {
			var (
				txid, id  int64
				partition string
			)
			if err := rows.Scan(&txid, &id, &partition); err != nil {
				return nil, nil, err
			}
			events = append(events, Event{
				Schema: SchemaVersion, EventID: "partition-test-" + strconv.FormatInt(id, 10),
				Source: SourceAdminAudit, EventType: "api", Actor: Actor{Type: "system", ID: "test"},
				Outcome: OutcomeSuccess, Chain: &Chain{Partition: partition},
				ref: partitionTestStream + ":" + strconv.FormatInt(id, 10),
			})
			positions = append(positions, position{txid: txid, id: id})
		}
		return events, positions, rows.Err()
	},
}

func newPartitionPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := newExportPool(t)
	if _, err := pool.Exec(context.Background(), createPartitionTestTableSQL); err != nil {
		t.Fatal(err)
	}
	return pool
}

func newPartitionRelay(t *testing.T, pool *pgxpool.Pool, sinks ...Sink) *AuditEventsRelay {
	t.Helper()
	relay, err := newTableRelay(pool, AuditEventsConfig{
		Sinks: sinks, BatchSize: 3, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, partitionTestSpec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	return relay
}

// insertPartitionRows inserts n rows of a partition and waits until a relay
// can read them (awaitExportable).
func insertPartitionRows(t *testing.T, pool *pgxpool.Pool, partition string, n int) []string {
	t.Helper()
	refs := insertPartitionRowsHeld(t, pool, partition, n)
	awaitExportable(t, pool)
	return refs
}

// insertPartitionRowsHeld inserts and does not wait: only while the test
// holds the commit-safe bound back on purpose.
func insertPartitionRowsHeld(t *testing.T, pool *pgxpool.Pool, partition string, n int) []string {
	t.Helper()
	refs := make([]string, 0, n)
	for range n {
		var id int64
		if err := pool.QueryRow(context.Background(),
			`INSERT INTO public.export_partition_test (partition_key) VALUES ($1) RETURNING id`, partition).Scan(&id); err != nil {
			t.Fatal(err)
		}
		refs = append(refs, partitionTestStream+":"+strconv.FormatInt(id, 10))
	}
	return refs
}

func partitionOf(e Event) string {
	if e.Chain == nil {
		return ""
	}
	return e.Chain.Partition
}

type partitionCursor struct {
	txid, id, seq int64
}

func partitionCursorOf(t *testing.T, pool *pgxpool.Pool, sink, partition string) partitionCursor {
	t.Helper()
	var c partitionCursor
	if err := pool.QueryRow(context.Background(), `
SELECT c.last_txid, c.last_id, c.delivery_seq FROM elitea_runtime.audit_export_cursors c
  JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
 WHERE c.stream = $1 AND k.name = $2 AND c.partition_key = $3`, partitionTestStream, sink, partition).Scan(&c.txid, &c.id, &c.seq); err != nil {
		t.Fatalf("cursor %s/%s: %v", sink, partition, err)
	}
	return c
}

func sinkCounter(t *testing.T, pool *pgxpool.Pool, sink string) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(context.Background(),
		`SELECT delivery_seq_next FROM elitea_runtime.audit_export_sinks WHERE name = $1`, sink).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// assertConsecutive fails unless seqs is first, first+1, ... in order: no
// gap, no repeat.
func assertConsecutive(t *testing.T, seqs []int64, first int64) {
	t.Helper()
	for i, v := range seqs {
		if v != first+int64(i) {
			t.Fatalf("delivery_seq values %v are not consecutive from %d (index %d)", seqs, first, i)
		}
	}
}

// drainPartitionsUntil drains, tolerating errors, until want events were
// delivered to sink in total (rows wait for older transactions of the shared
// test cluster).
func drainPartitionsUntil(t *testing.T, relay *AuditEventsRelay, sink *flakySink, want int) error {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var last error
	for {
		_, last = relay.Drain(context.Background())
		if refs, _ := sink.deliveries(); len(refs) >= want || time.Now().After(deadline) {
			return last
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestPartitionedRelayAdvancesEachPartitionIndependently(t *testing.T) {
	pool := newPartitionPool(t)
	sink := &flakySink{}
	// p1 stalls at this sink; p2 must keep moving, also past many full
	// batches (the stall does not starve it).
	sink.refuse = func(e Event) bool { return partitionOf(e) == "p1" }
	relay := newPartitionRelay(t, pool, sink)
	if _, err := relay.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	p1 := insertPartitionRows(t, pool, "p1", 2)
	p2 := insertPartitionRows(t, pool, "p2", 10)

	err := drainPartitionsUntil(t, relay, sink, len(p2))
	if err == nil {
		// The pass that finished p2 may have read p1 while another
		// transaction of the shared cluster held the commit-safe bound
		// below p1's rows: an empty read, not a stall. The p2 rows are
		// newer than p1's, so the bound has now passed p1 and the next pass
		// reads and reports it (TestAPassReportsAStallOnlyOnceThePartitionIsReadable).
		_, err = relay.Drain(context.Background())
	}
	if err == nil || !strings.Contains(err.Error(), `partition "p1"`) {
		t.Fatalf("drain error = %v; want the stalled partition p1 named", err)
	}
	refs, seqs := sink.deliveries()
	if !slices.Equal(refs, p2) {
		t.Fatalf("delivered %v; want every p2 row %v and no p1 row", refs, p2)
	}
	assertConsecutive(t, seqs, 1)
	if c := partitionCursorOf(t, pool, sink.Name(), "p1"); c.seq != 0 {
		t.Fatalf("stalled partition p1 recorded delivery_seq %d", c.seq)
	}
	if c := partitionCursorOf(t, pool, sink.Name(), "p2"); c.seq != int64(len(p2)) {
		t.Fatalf("p2 cursor delivery_seq = %d, want %d", c.seq, len(p2))
	}

	// The stall ends: p1 delivers from where it stopped and continues the
	// sink's one sequence.
	sink.refuse = nil
	if err := drainPartitionsUntil(t, relay, sink, len(p1)+len(p2)); err != nil {
		t.Fatal(err)
	}
	refs, seqs = sink.deliveries()
	if !slices.Equal(refs[len(p2):], p1) {
		t.Fatalf("after the stall delivered %v; want %v", refs[len(p2):], p1)
	}
	assertConsecutive(t, seqs, 1)
	if got := sinkCounter(t, pool, sink.Name()); got != int64(len(p1)+len(p2)) {
		t.Fatalf("counter = %d, want %d", got, len(p1)+len(p2))
	}
}

// TestAPassReportsAStallOnlyOnceThePartitionIsReadable pins the interleaving
// behind a CI flake of the test above: each batch reads under its own
// commit-safe bound, so the bound can move during one pass. A partition
// read while an older transaction holds the bound below its rows reads
// nothing and is no error, and a partition read after the bound moved
// delivers. The stall is reported by the first pass that can read it.
func TestAPassReportsAStallOnlyOnceThePartitionIsReadable(t *testing.T) {
	pool := newPartitionPool(t)
	ctx := context.Background()
	sink := &flakySink{}
	sink.refuse = func(e Event) bool { return partitionOf(e) == "p1" }
	relay := newPartitionRelay(t, pool, sink)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	// Partitions are served in key order: p1, then p1x, then p2. p1x's row
	// is readable at once, and its send ends the transaction that holds the
	// bound, so p1 is read before the bound moves and p2 after.
	marker := insertPartitionRows(t, pool, "p1x", 1)
	// Older transactions of a shared cluster must not keep p1x's row behind
	// the bound, or its send (which releases the held one) never comes.
	waitReadable(t, pool, len(marker))
	held, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(ctx) }()
	if _, err := held.Exec(ctx, `SELECT pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
	// held is open: these rows stay behind the bound on purpose.
	p1 := insertPartitionRowsHeld(t, pool, "p1", 2)
	p2 := insertPartitionRowsHeld(t, pool, "p2", 2)
	var once sync.Once
	release := func() {
		once.Do(func() {
			if err := held.Commit(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	sink.onSend = release

	_, err = relay.Drain(ctx)
	release() // in case the pass ended before any send
	if err != nil {
		t.Fatalf("pass that read p1 behind the bound: error %v; want none", err)
	}
	if attempted := func() bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		_, ok := sink.attempted[p1[0]]
		return ok
	}(); attempted {
		t.Fatal("p1 was offered while its rows were behind the commit-safe bound")
	}
	sink.onSend = nil
	// Other transactions of a shared test cluster can hold the bound too.
	_ = drainPartitionsUntil(t, relay, sink, len(marker)+len(p2))
	refs, _ := sink.deliveries()
	if want := append(slices.Clone(marker), p2...); !slices.Equal(refs, want) {
		t.Fatalf("delivered %v; want %v and no p1 row", refs, want)
	}
	if _, err := relay.Drain(ctx); err == nil || !strings.Contains(err.Error(), `partition "p1"`) {
		t.Fatalf("pass after the bound passed p1: error %v; want the stalled partition p1 named", err)
	}
}

func TestPartitionedRelayStartsANewSinkAtHeadAndANewPartitionAtTheSinkStart(t *testing.T) {
	pool := newPartitionPool(t)
	history := insertPartitionRows(t, pool, "p1", 2)
	sink := &flakySink{}
	relay := newPartitionRelay(t, pool, sink)
	if _, err := relay.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	// A partition that appears after the sink started is not history.
	fresh := insertPartitionRows(t, pool, "p9", 2)
	if err := drainPartitionsUntil(t, relay, sink, len(fresh)); err != nil {
		t.Fatal(err)
	}
	refs, _ := sink.deliveries()
	if !slices.Equal(refs, fresh) {
		t.Fatalf("delivered %v; want the new partition's rows %v, not the history %v", refs, fresh, history)
	}
}

func TestDeliverySeqIsSharedByPartitionsAndRelayInstances(t *testing.T) {
	pool := newPartitionPool(t)
	sink := &flakySink{}
	// Prime the sink's start, then alternate partitions and relay instances:
	// each instance is a restart (a new process continues the counter).
	prime := newPartitionRelay(t, pool, sink)
	if _, err := prime.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	prime.Close()
	var want []string
	for round := range 6 {
		partition := []string{"p1", "p2"}[round%2]
		want = append(want, insertPartitionRows(t, pool, partition, 2)...)
		relay := newPartitionRelay(t, pool, sink)
		if err := drainPartitionsUntil(t, relay, sink, len(want)); err != nil {
			t.Fatal(err)
		}
		relay.Close()
	}
	refs, seqs := sink.deliveries()
	if !slices.Equal(refs, want) {
		t.Fatalf("delivered %v; want %v", refs, want)
	}
	assertConsecutive(t, seqs, 1)
	if got := sinkCounter(t, pool, sink.Name()); got != seqs[len(seqs)-1] {
		t.Fatalf("counter = %d; want the highest value sent %d", got, seqs[len(seqs)-1])
	}
	// Each cursor row records the delivery_seq of its partition's last
	// delivered event.
	// Round r wrote two rows of partition p1 (even r) or p2 (odd r).
	lastSeq := map[string]int64{}
	for i := range refs {
		lastSeq[[]string{"p1", "p2"}[(i/2)%2]] = seqs[i]
	}
	for partition, want := range lastSeq {
		if c := partitionCursorOf(t, pool, sink.Name(), partition); c.seq != want {
			t.Fatalf("%s cursor delivery_seq = %d, want %d", partition, c.seq, want)
		}
	}
}

// A second instance records a delivery of another partition while this one
// is sending: the counter compare-and-set is lost, and the batch is read and
// sent again with new values. No value is left without a delivery.
func TestALostDeliverySeqRaceResendsWithNewValues(t *testing.T) {
	pool := newPartitionPool(t)
	sink := &flakySink{}
	a := newPartitionRelay(t, pool, sink)
	if _, err := a.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	p1 := insertPartitionRows(t, pool, "p1", 2)
	p2 := insertPartitionRows(t, pool, "p2", 1)
	// Wait until both batches are readable, so the race is deterministic.
	waitReadable(t, pool, len(p1)+len(p2))
	// The partitions' positions, as a pass makes them before it sends.
	if _, err := pool.Exec(context.Background(), ensureCursorsSQL(partitionTestSpec.headsSQL()),
		partitionTestStream, []string{sink.Name()}, false); err != nil {
		t.Fatal(err)
	}

	other, err := newTableRelay(pool, a.cfg, partitionTestSpec)
	if err != nil {
		t.Fatal(err)
	}
	var injected atomic.Bool
	sink.onSend = func() {
		if !injected.CompareAndSwap(false, true) {
			return
		}
		// The other instance delivers p2 in the middle of a's send of p1,
		// as a replica whose sink-lock session was lost can (the lock is
		// bypassed: the counter check is the guard for this case).
		if _, _, err := other.sendPartitionBatch(context.Background(), sink, "p2"); err != nil {
			t.Error(err)
		}
	}
	if _, _, err := a.exportPartitionBatch(context.Background(), sink, "p1"); err != nil {
		t.Fatal(err)
	}
	refs, seqs := sink.deliveries()
	// p2 (by the other instance, value 1), then p1 sent twice: first with
	// the stale values 1 and 2, refused by the counter check, then with 2
	// and 3. (onSend runs before the delivery is recorded, so p2 comes first.)
	wantRefs := append(append(append([]string{}, p2...), p1...), p1...)
	if !slices.Equal(refs, wantRefs) || !slices.Equal(seqs, []int64{1, 1, 2, 2, 3}) {
		t.Fatalf("deliveries %v %v; want %v with values [1 1 2 2 3]", refs, seqs, wantRefs)
	}
	// The receiver keeps the last delivery of each event_id: 1, 2, 3.
	last := map[string]int64{}
	for i, r := range refs {
		last[r] = seqs[i]
	}
	kept := []int64{last[p2[0]], last[p1[0]], last[p1[1]]}
	assertConsecutive(t, kept, 1)
	if got := sinkCounter(t, pool, sink.Name()); got != 3 {
		t.Fatalf("counter = %d, want 3", got)
	}
	if c := partitionCursorOf(t, pool, sink.Name(), "p1"); c.seq != 3 {
		t.Fatalf("p1 cursor delivery_seq = %d, want 3", c.seq)
	}
}

func waitReadable(t *testing.T, pool *pgxpool.Pool, want int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var n int
		if err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM public.export_partition_test
 WHERE export_txid < pg_snapshot_xmin(pg_current_snapshot())::text::bigint`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d of %d rows readable", n, want)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A retry after a transient failure offers the same event with the same
// value: nothing was recorded, so the counter did not move.
func TestARetriedEventKeepsItsDeliverySeq(t *testing.T) {
	pool := newPartitionPool(t)
	sink := &flakySink{}
	relay := newPartitionRelay(t, pool, sink)
	if _, err := relay.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows := insertPartitionRows(t, pool, "p1", 1)
	waitReadable(t, pool, 1)
	sink.setDown(true)
	for range 2 {
		if _, err := relay.Drain(context.Background()); err == nil {
			t.Fatal("drain succeeded with the receiver down")
		}
	}
	sink.setDown(false)
	if err := drainPartitionsUntil(t, relay, sink, 1); err != nil {
		t.Fatal(err)
	}
	sink.mu.Lock()
	attempts := append([]int64(nil), sink.attempted[rows[0]]...)
	sink.mu.Unlock()
	if !slices.Equal(attempts, []int64{1, 1, 1}) {
		t.Fatalf("offers of the event carried %v; want the value 1 every time", attempts)
	}
}

// refusingSink refuses one event permanently, the rest are accepted.
type refusingSink struct {
	flakySink
	refused string
}

func (r *refusingSink) Send(ctx context.Context, events []Event) error {
	for i, e := range events {
		if e.Ref() == r.refused {
			if err := r.flakySink.Send(ctx, events[:i]); err != nil {
				return err
			}
			return withSettled(i, &PermanentError{Err: errors.New("422"), Events: []Event{e}})
		}
	}
	return r.flakySink.Send(ctx, events)
}

// A dead-lettered event is settled without being delivered: it keeps its
// value, which the receiver sees as the one gap, and the dead letter holds it.
func TestADeadLetteredEventConsumesItsDeliverySeq(t *testing.T) {
	pool := newPartitionPool(t)
	raw := &refusingSink{}
	sink := Wrap(raw, PipelineConfig{DeadLetters: DeadLetterRecorder{DB: pool}, MaxPermanentAttempts: 1,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	relay := newPartitionRelay(t, pool, sink)
	if _, err := relay.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows := insertPartitionRows(t, pool, "p1", 3)
	raw.refused = rows[1]
	if err := drainPartitionsUntil(t, relay, &raw.flakySink, 2); err != nil {
		t.Fatal(err)
	}
	refs, seqs := raw.deliveries()
	if !slices.Equal(refs, []string{rows[0], rows[2]}) || !slices.Equal(seqs, []int64{1, 3}) {
		t.Fatalf("delivered %v %v; want %v with values [1 3]", refs, seqs, []string{rows[0], rows[2]})
	}
	var stored int64
	if err := pool.QueryRow(context.Background(),
		`SELECT (event->>'delivery_seq')::bigint FROM elitea_runtime.audit_export_dead_letters WHERE source_ref = $1`, rows[1]).Scan(&stored); err != nil || stored != 2 {
		t.Fatalf("dead letter delivery_seq = %d (%v), want 2", stored, err)
	}
	if got := sinkCounter(t, pool, raw.Name()); got != 3 {
		t.Fatalf("counter = %d, want 3", got)
	}
}

// The relays of two streams share the sink's one counter and run at the same
// time (each has its own relay lock). The sink lock serialises their batches,
// so neither invalidates the other's send: every event arrives once, in one
// gap-free sequence, with no re-send (review of #3255).
func TestTwoStreamsOnOneSinkDoNotResendEachOther(t *testing.T) {
	pool := newPartitionPool(t)
	sink := &flakySink{}
	sink.onSend = func() { time.Sleep(30 * time.Millisecond) } // a slow receiver widens the race
	audit := newRelay(t, pool, sink, nil)
	parts := newPartitionRelay(t, pool, sink)
	for _, relay := range []*AuditEventsRelay{audit, parts} {
		if _, err := relay.Drain(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	want := len(insertAudit(t, pool, 9, 0))
	want += len(insertPartitionRows(t, pool, "p1", 9))
	deadline := time.Now().Add(30 * time.Second)
	for {
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, relay := range []*AuditEventsRelay{audit, parts} {
			wg.Add(1)
			go func() { defer wg.Done(); _, errs[i] = relay.Drain(context.Background()) }()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatalf("concurrent drains: %v", err)
		}
		if refs, _ := sink.deliveries(); len(refs) >= want || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	refs, seqs := sink.deliveries()
	if len(refs) != want {
		t.Fatalf("delivered %d events, want %d each once: %v", len(refs), want, refs)
	}
	assertConsecutive(t, seqs, 1)
	if got := sinkCounter(t, pool, sink.Name()); got != int64(want) {
		t.Fatalf("counter = %d, want %d", got, want)
	}
}
