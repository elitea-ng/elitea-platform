package budgetwriteback

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// gatedDB is tableDB whose first accumulator write waits for the test, the
// way a real transaction is in flight when SIGTERM arrives. Like pgx, a write
// whose context ends fails with the context's error, and so does a commit.
type gatedDB struct {
	tbl     *acctTable
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (d *gatedDB) Begin(ctx context.Context) (Tx, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &gatedTx{tableTx: &tableTx{tbl: d.tbl}, db: d}, nil
}

type gatedTx struct {
	*tableTx
	db *gatedDB
}

func (g *gatedTx) ExecAffected(ctx context.Context, sql string, args ...any) (int64, error) {
	if sql != upsertSQL {
		// The usage-ledger prune and the usage rows are not the write the test
		// holds in flight: only the accumulator write waits.
		return g.tableTx.ExecAffected(ctx, sql, args...)
	}
	g.db.once.Do(func() {
		close(g.db.entered)
		select {
		case <-g.db.release:
		case <-ctx.Done():
		}
	})
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return g.tableTx.ExecAffected(ctx, sql, args...)
}

func (g *gatedTx) Commit(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return g.tableTx.Commit(ctx)
}

// SIGTERM in the middle of a batch: the group in flight is committed and
// acked, the group that had not begun is handed back and writes nothing, the
// consumer's Run returns only after the in-flight group is settled, and after
// the restart (the same deltas delivered again, one of them a second time)
// the accumulators hold the sum of the deltas, each once.
func TestShutdownInTheMiddleOfABatchKeepsTheSum(t *testing.T) {
	const period = int64(1_700_000_000)
	tbl := newAcctTable()
	db := &gatedDB{tbl: tbl, entered: make(chan struct{}), release: make(chan struct{})}

	d1 := deltaFor("aaaaaaaa-0000-0000-0000-000000000001", "project", "7", period, 2_000_000_000)
	d2 := deltaFor("aaaaaaaa-0000-0000-0000-000000000002", "project", "8", period, 3_000_000_000)
	m1, m2 := msg(d1), msg(d2)

	c := NewConsumer(&scriptedFetcher{batches: [][]Message{{m1, m2}}}, NewStore(db), quietLogger())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()

	select {
	case <-db.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the first group never began its write")
	}
	cancel() // SIGTERM while the group is in flight
	select {
	case <-done:
		t.Fatal("Run returned while a transaction was in flight: the stop does not wait for it")
	case <-time.After(100 * time.Millisecond):
	}
	close(db.release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the in-flight group ended")
	}

	key1 := deltaKey{scope: "project", scopeID: "7", periodStart: period}
	key2 := deltaKey{scope: "project", scopeID: "8", periodStart: period}
	if row := tbl.rows[key1]; row == nil || row.accumulatedNano != 2_000_000_000 {
		t.Fatalf("the in-flight group is not committed: %+v", row)
	}
	if m1.acks.Load() != 1 || m1.naks.Load() != 0 {
		t.Errorf("in-flight group: acks=%d naks=%d, want it acked", m1.acks.Load(), m1.naks.Load())
	}
	if tbl.rows[key2] != nil || m2.acks.Load() != 0 {
		t.Errorf("the group that had not begun was applied or acked: row=%+v acks=%d", tbl.rows[key2], m2.acks.Load())
	}
	if m2.naks.Load() != 1 {
		t.Errorf("the group that had not begun was not handed back: naks=%d", m2.naks.Load())
	}

	// The restart: the stream delivers m2, and m1 again (its ack was lost).
	restarted := NewConsumer(nil, NewStore(&tableDB{tbl: tbl}), quietLogger())
	restarted.processBatch(context.Background(), []Message{msg(d1), msg(d2)})
	if got := tbl.rows[key1].accumulatedNano + tbl.rows[key2].accumulatedNano; got != 5_000_000_000 {
		t.Fatalf("after the restart the accumulators hold %d nano-USD, want 5000000000", got)
	}
	if tbl.rows[key1].accumulatedNano != 2_000_000_000 {
		t.Fatalf("a redelivered delta was counted twice: %d", tbl.rows[key1].accumulatedNano)
	}
}

// A batch that arrives after the stop began is handed back whole: nothing is
// written, nothing is acked, and each message is returned for redelivery.
func TestABatchAfterTheStopIsHandedBack(t *testing.T) {
	tbl := newAcctTable()
	c := NewConsumer(nil, NewStore(&tableDB{tbl: tbl}), quietLogger())
	m := msg(deltaFor("aaaaaaaa-0000-0000-0000-000000000003", "project", "9", 1_700_000_000, 1_000_000_000))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.processBatch(ctx, []Message{m})
	if m.acks.Load() != 0 || m.naks.Load() != 1 || len(tbl.rows) != 0 {
		t.Fatalf("acks=%d naks=%d rows=%d; want nothing written and the message handed back", m.acks.Load(), m.naks.Load(), len(tbl.rows))
	}
}

func TestWaitStoppedIsBounded(t *testing.T) {
	done := make(chan struct{})
	start := time.Now()
	if WaitStopped(done, 30*time.Millisecond) {
		t.Fatal("WaitStopped reported a stop that did not happen")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("WaitStopped did not honour its timeout")
	}
	close(done)
	if !WaitStopped(done, time.Second) {
		t.Fatal("WaitStopped missed a stop")
	}
}

// The detached gauge: 0 while attached, the seconds since the drain was last
// attached while it waits or is refused, nothing while it is disabled.
func TestDetachedSecondsGauge(t *testing.T) {
	t.Cleanup(func() { metrics.status.Store(nil) })
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	s := NewStatus()
	s.now = func() time.Time { return now }
	s.since = now
	s.ExportMetrics()

	line := func() string {
		for _, l := range strings.Split(metrics.render(), "\n") {
			if strings.HasPrefix(l, "budget_writeback_detached_seconds ") {
				return l
			}
		}
		return ""
	}
	if got := line(); got != "" {
		t.Fatalf("a disabled consumer writes %q", got)
	}
	s.set(StateAttached, 1, nil)
	if got := line(); got != "budget_writeback_detached_seconds 0" {
		t.Fatalf("attached: %q", got)
	}
	s.set(StateWaiting, 1, context.DeadlineExceeded)
	now = now.Add(6 * time.Minute)
	if got := line(); got != "budget_writeback_detached_seconds 360" {
		t.Fatalf("waiting six minutes: %q", got)
	}
	s.SetMisconfigured(context.Canceled)
	now = now.Add(2 * time.Minute)
	if got := line(); got != "budget_writeback_detached_seconds 120" {
		t.Fatalf("refused two minutes: %q", got)
	}
}
