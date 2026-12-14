package auditexport

// The sink lock never drains the pool (sink_lock.go). Runs when
// ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// smallPool opens a second pool of at most maxConns connections on base's
// database: the default pool of a 4-CPU replica.
func smallPool(t *testing.T, base *pgxpool.Pool, maxConns int32) *pgxpool.Pool {
	t.Helper()
	config := base.Config().Copy()
	config.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// probePool runs a plain query every 50ms until stop closes, each under a
// one-second deadline, and answers the failures: a request of the replica
// that needs the database while the passes contend for a sink.
func probePool(pool *pgxpool.Pool, stop <-chan struct{}) <-chan []error {
	out := make(chan []error, 1)
	go func() {
		var errs []error
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				out <- errs
				return
			case <-ticker.C:
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			var one int
			if err := pool.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
				errs = append(errs, err)
			}
			cancel()
		}
	}()
	return out
}

func TestSinkLockContentionLeavesThePoolFree(t *testing.T) {
	pool := smallPool(t, newExportPool(t), 4)
	sink := &flakySink{}
	// Slow: a batch holds the sink lock for a while, as a slow receiver
	// does.
	sink.onSend = func() { time.Sleep(150 * time.Millisecond) }
	relay := newRelay(t, pool, sink, nil)
	if _, err := relay.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	ids := insertAudit(t, pool, 24, 0)

	stop := make(chan struct{})
	probed := probePool(pool, stop)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	var took, skipped, refused atomic.Int64
	// Eight other passes of the sink (other streams, the security_audit
	// delivery and catch-up), each doing pooled work while it holds it.
	for i := range 8 {
		wg.Go(func() {
			pass := "contender:" + string(rune('a'+i))
			for range 6 {
				unlock, err := lockSinkFor(ctx, pool, sink.Name(), pass)
				if errors.Is(err, ErrSinkBusy) {
					skipped.Add(1)
					continue
				}
				if err != nil {
					t.Errorf("%s: %v", pass, err)
					return
				}
				took.Add(1)
				if _, err := pool.Exec(ctx, `SELECT pg_sleep(0.05)`); err != nil {
					t.Errorf("%s: work under the sink lock: %v", pass, err)
				}
				unlock()
			}
		})
	}
	// Administrator actions: at most one waits per sink, bounded.
	for range 3 {
		wg.Go(func() {
			unlock, err := waitSinkLock(ctx, pool, sink.Name(), 2*time.Second)
			if err != nil {
				if !errors.Is(err, ErrSinkBusy) {
					t.Errorf("administrator wait: %v", err)
				}
				refused.Add(1)
				return
			}
			if _, err := pool.Exec(ctx, `SELECT pg_sleep(0.05)`); err != nil {
				t.Errorf("administrator work under the sink lock: %v", err)
			}
			unlock()
		})
	}
	wg.Go(func() {
		deadline := time.Now().Add(20 * time.Second)
		for len(sink.refs()) < len(ids) && time.Now().Before(deadline) {
			if _, err := relay.Drain(ctx); err != nil {
				t.Errorf("relay pass: %v", err)
				return
			}
		}
	})
	wg.Wait()
	close(stop)
	if errs := <-probed; len(errs) > 0 {
		t.Fatalf("%d plain queries found no free connection while the passes contended; first: %v", len(errs), errs[0])
	}
	if took.Load() == 0 {
		t.Fatal("no contending pass ever got the sink")
	}
	t.Logf("contenders took the sink %d times and skipped %d; %d administrator waits refused", took.Load(), skipped.Load(), refused.Load())
	counts := map[string]int{}
	for _, r := range sink.refs() {
		counts[r]++
	}
	for _, id := range ids {
		if counts[ref(id)] != 1 {
			t.Fatalf("row %d delivered %d times", id, counts[ref(id)])
		}
	}
	if stat := pool.Stat(); stat.AcquiredConns() != 0 {
		t.Fatalf("%d connections still out of the pool after every pass ended", stat.AcquiredConns())
	}
}

func TestSinkPassSkippedOnABusyLockRunsNextTime(t *testing.T) {
	pool := newExportPool(t)
	sink := &flakySink{}
	relay := newRelay(t, pool, sink, nil)
	if _, err := relay.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	ids := insertAudit(t, pool, 5, 0)

	// Another pass (a replica, the security_audit delivery) holds the sink.
	hold, err := trySinkSession(context.Background(), pool, sink.Name())
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(hold)
	t.Cleanup(release)
	start := time.Now()
	if n, err := relay.Drain(context.Background()); err != nil || n != 0 {
		t.Fatalf("a pass on a busy sink: n=%d err=%v; want it skipped without an error", n, err)
	}
	if waited := time.Since(start); waited > 5*time.Second {
		t.Fatalf("the skipped pass waited %s", waited)
	}
	if got := sink.refs(); len(got) != 0 {
		t.Fatalf("delivered %v under another pass's lock", got)
	}

	// The skipped pass has the next turn: once the sink is free, a pass
	// that did not wait for it does not take it first.
	release()
	if _, err := lockSinkFor(context.Background(), pool, sink.Name(), "late"); !errors.Is(err, ErrSinkBusy) {
		t.Fatalf("a later pass took the sink before the skipped one: %v", err)
	}
	// The late pass stops here; its turn would otherwise hold the relay's
	// next batches back until it lapsed (sinkTurnTTL).
	takeTurn(turnKey(pool, sink.Name()), "late")

	if n := drainUntil(t, relay, len(ids)); n != len(ids) {
		t.Fatalf("the next pass delivered %d of %d rows", n, len(ids))
	}
	counts := map[string]int{}
	for _, r := range sink.refs() {
		counts[r]++
	}
	for _, id := range ids {
		if counts[ref(id)] != 1 {
			t.Fatalf("row %d delivered %d times", id, counts[ref(id)])
		}
	}
	// The relay has the sink now; the late pass's turn comes after it.
	unlock, err := lockSinkFor(context.Background(), pool, sink.Name(), "late")
	if err != nil {
		t.Fatalf("the late pass after the relay's turn: %v", err)
	}
	unlock()
}

// deletingProvider answers its sinks, deleting the first one's record
// before it answers once: an administrator who deletes a sink after a pass
// read the sink set.
type deletingProvider struct {
	pool  *pgxpool.Pool
	sinks []Sink
	once  sync.Once
	err   error
}

func (p *deletingProvider) Sinks(ctx context.Context) ([]Sink, error) {
	p.once.Do(func() {
		_, p.err = p.pool.Exec(ctx, `DELETE FROM elitea_runtime.audit_export_sinks WHERE name = $1`, p.sinks[0].Name())
	})
	return p.sinks, p.err
}

func TestDeletingASinkDuringAPassStopsTheSinkCleanly(t *testing.T) {
	pool := newExportPool(t)
	gone := &flakySink{name: "gone"}
	if _, err := pool.Exec(context.Background(), ensureSinksSQL, []string{gone.Name()}, []string{"webhook"}, true); err != nil {
		t.Fatal(err)
	}
	insertAudit(t, pool, 2, 0)
	provider := &deletingProvider{pool: pool, sinks: []Sink{gone}}
	relay := newRelay(t, pool, gone, func(cfg *AuditEventsConfig) { cfg.Provider = provider })
	if _, err := relay.Drain(context.Background()); err != nil {
		t.Fatalf("a pass whose sink was deleted after the set was read: %v", err)
	}
	if provider.err != nil {
		t.Fatal(provider.err)
	}
	var positions int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.audit_export_cursors c
		   LEFT JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
		  WHERE k.id IS NULL OR k.name = $1`, gone.Name()).Scan(&positions); err != nil {
		t.Fatal(err)
	}
	if positions != 0 {
		t.Fatalf("%d positions for the deleted sink", positions)
	}
	if got := gone.refs(); len(got) != 0 {
		t.Fatalf("the deleted sink was sent %v", got)
	}
}

// A checkpoint skipped on a busy sink runs again on the next tick for that
// sink only: a sink already served this interval gets no extra checkpoint.
func TestABusySinksCheckpointIsRetriedForThatSinkOnly(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	a, b := &keepingSink{name: "cp_a"}, &keepingSink{name: "cp_b"}
	relay := newRelay(t, pool, a, func(c *AuditEventsConfig) {
		c.Sinks = []Sink{a, b}
		c.FromBeginning = true
		c.BatchSize = 50
		c.Chain.Signer = testCheckpointSigner()
		c.CheckpointInterval = time.Hour
	})
	insertAudit(t, pool, 3, 0)
	drainEach(t, relay, []recordSink{a, b}, 3)

	hold, err := trySinkSession(ctx, pool, b.Name())
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(hold)
	t.Cleanup(release)
	if n, err := relay.Checkpoint(ctx); err != nil || n != 1 {
		t.Fatalf("checkpoint pass with cp_b busy: %d, %v; want cp_a's only", n, err)
	}
	// cp_a moves on; a retry while cp_b is still busy sends nothing, and
	// in particular no checkpoint of cp_a's new row before its interval.
	insertAudit(t, pool, 1, 0)
	deadline := time.Now().Add(20 * time.Second)
	for a.records() < 4 && time.Now().Before(deadline) {
		if _, err := relay.Drain(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := relay.retryCheckpoints(ctx); err != nil || n != 0 {
		t.Fatalf("retry with cp_b still busy: %d, %v", n, err)
	}
	release()
	if n, err := relay.retryCheckpoints(ctx); err != nil || n != 1 {
		t.Fatalf("retry once cp_b is free: %d, %v; want cp_b's checkpoint", n, err)
	}
	if got := len(a.checkpoints()); got != 1 {
		t.Fatalf("cp_a got %d checkpoints; want 1 in the interval", got)
	}
	if got := len(b.checkpoints()); got != 1 {
		t.Fatalf("cp_b got %d checkpoints; want 1", got)
	}
	if n, err := relay.retryCheckpoints(ctx); err != nil || n != 0 {
		t.Fatalf("a retry after cp_b was served: %d, %v", n, err)
	}
}
