package securitysignal

// platform.signal_dropped from the gateway's publish failure counts
// (ADR-0058 E1.10c, issue 2651), against the migration corpus: the gateway
// half (signalpub.FailureFlusher) writes gateway.security_signal_publish_failures;
// this test seeds that table and polls it.

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func seedGatewayFailures(t *testing.T, pool *pgxpool.Pool, replica, signalType string, failed int64, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO gateway.security_signal_publish_failures
		(replica_id, signal_type, failed_count, updated_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (replica_id, signal_type) DO UPDATE SET failed_count = EXCLUDED.failed_count, updated_at = EXCLUDED.updated_at`,
		replica, signalType, failed, at); err != nil {
		t.Fatal(err)
	}
}

func droppedRows(t *testing.T, pool *pgxpool.Pool) []Canonical {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT canonical FROM elitea_runtime.security_signals
		WHERE signal_type = 'platform.signal_dropped' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []Canonical
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var c Canonical
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "gw-replica") {
			t.Fatalf("a raised signal names the gateway replica: %s", raw)
		}
		out = append(out, c)
	}
	return out
}

func pollOnce(t *testing.T, i *Ingester, pool *pgxpool.Pool, now time.Time) GatewayDropPoll {
	t.Helper()
	res, err := i.PollGatewayPublishFailures(context.Background(), pool, now)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestGatewayPublishFailuresRaiseOneSignalDroppedPerObservation(t *testing.T) {
	pool := newLedgerPool(t, 6)
	now := time.Now().UTC().Truncate(time.Millisecond)
	mainA := NewIngester(IngesterConfig{Keys: testKeys()})
	mainB := NewIngester(IngesterConfig{Keys: testKeys()})

	// A refused content.provider_refusal publish on replica 1 (count 3), and
	// failed publishes of types with a table backstop.
	seedGatewayFailures(t, pool, "gw-replica-1", "content.provider_refusal", 3, now)
	seedGatewayFailures(t, pool, "gw-replica-1", "content.secret", 4, now)
	seedGatewayFailures(t, pool, "gw-replica-1", "resource.rate_limited", 9, now)

	if res := pollOnce(t, mainA, pool, now); !res.Ran || res.Raised != 1 {
		t.Fatalf("first poll = %+v, want one raise", res)
	}
	got := droppedRows(t, pool)
	if len(got) != 1 {
		t.Fatalf("%d platform.signal_dropped rows, want 1", len(got))
	}
	s := got[0].Signal
	if s.Count != 3 || len(s.Labels) != 1 || s.Labels[0] != "content.provider_refusal" || s.Severity != SeverityHigh || s.Disposition != DispositionObserved {
		t.Fatalf("raised signal = %+v", s)
	}

	t.Run("a second replica and a restart observe the same count once", func(t *testing.T) {
		pollOnce(t, mainB, pool, now)
		pollOnce(t, NewIngester(IngesterConfig{Keys: testKeys()}), pool, now)
		// A poll that lost its observation write (as if it never
		// committed) raises the same event id again: ingest drops it.
		if _, err := pool.Exec(context.Background(), `UPDATE gateway.security_signal_publish_failures SET observed_count = 0
			WHERE signal_type = 'content.provider_refusal'`); err != nil {
			t.Fatal(err)
		}
		pollOnce(t, mainB, pool, now)
		if n := len(droppedRows(t, pool)); n != 1 {
			t.Fatalf("%d rows after a second replica and a restart, want 1", n)
		}
	})

	t.Run("a backstop type raises nothing", func(t *testing.T) {
		for _, c := range droppedRows(t, pool) {
			for _, l := range c.Signal.Labels {
				if l == "content.secret" || l == "resource.rate_limited" {
					t.Fatalf("a type with a table backstop raised platform.signal_dropped: %+v", c.Signal)
				}
			}
		}
	})

	t.Run("a grown count raises the count since the last observation", func(t *testing.T) {
		seedGatewayFailures(t, pool, "gw-replica-1", "content.provider_refusal", 5, now.Add(time.Minute))
		pollOnce(t, mainA, pool, now)
		got := droppedRows(t, pool)
		if len(got) != 2 || got[1].Signal.Count != 2 {
			t.Fatalf("rows = %d, last count %d; want 2 rows, count 2", len(got), got[len(got)-1].Signal.Count)
		}
	})

	t.Run("a count that goes down starts a new episode", func(t *testing.T) {
		seedGatewayFailures(t, pool, "gw-replica-1", "content.provider_refusal", 1, now.Add(2*time.Minute))
		pollOnce(t, mainA, pool, now)
		got := droppedRows(t, pool)
		if len(got) != 3 || got[2].Signal.Count != 1 {
			t.Fatalf("rows = %d; want a third row with count 1", len(got))
		}
		var episode int
		if err := pool.QueryRow(context.Background(), `SELECT episode FROM gateway.security_signal_publish_failures
			WHERE replica_id = 'gw-replica-1' AND signal_type = 'content.provider_refusal'`).Scan(&episode); err != nil {
			t.Fatal(err)
		}
		if episode != 2 {
			t.Fatalf("episode = %d, want 2", episode)
		}
	})

	t.Run("a row the gateway creates again after a stale deletion raises only the new losses", func(t *testing.T) {
		// What the gateway writes for a row Main deleted after observing 100.
		if _, err := pool.Exec(context.Background(), `INSERT INTO gateway.security_signal_publish_failures
			(replica_id, signal_type, failed_count, observed_count, updated_at) VALUES ('gw-replica-back', 'egress.host_refused', 120, 100, $1)`, now); err != nil {
			t.Fatal(err)
		}
		before := len(droppedRows(t, pool))
		pollOnce(t, mainA, pool, now)
		got := droppedRows(t, pool)
		if len(got) != before+1 || got[len(got)-1].Signal.Count != 20 {
			t.Fatalf("rows %d -> %d, last count %d; want one more with count 20", before, len(got), got[len(got)-1].Signal.Count)
		}
	})

	t.Run("a stale row is raised, then deleted", func(t *testing.T) {
		seedGatewayFailures(t, pool, "gw-replica-gone", "egress.host_refused", 2, now.Add(-25*time.Hour))
		res := pollOnce(t, mainA, pool, now)
		if res.Raised != 1 || res.Deleted != 1 {
			t.Fatalf("poll = %+v, want one raise and one deletion", res)
		}
		var n int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM gateway.security_signal_publish_failures
			WHERE replica_id = 'gw-replica-gone'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("stale rows left: %d", n)
		}
	})
}

func TestGatewayDropPollIsOneReplicaAtATime(t *testing.T) {
	pool := newLedgerPool(t, 8)
	now := time.Now().UTC().Truncate(time.Millisecond)
	seedGatewayFailures(t, pool, "gw-replica-1", "access.authn_failed", 7, now)

	// Another replica holds the lock: this one does nothing this round.
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(context.Background(), `SELECT pg_advisory_lock($1)`, gatewayDropLockKey); err != nil {
		t.Fatal(err)
	}
	if res := pollOnce(t, NewIngester(IngesterConfig{Keys: testKeys()}), pool, now); res.Ran || res.Raised != 0 {
		t.Fatalf("poll under another replica's lock = %+v", res)
	}
	if _, err := conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, gatewayDropLockKey); err != nil {
		t.Fatal(err)
	}
	conn.Release()
	if n := len(droppedRows(t, pool)); n != 0 {
		t.Fatalf("%d rows raised under another replica's lock", n)
	}

	// Two replicas polling at once store one signal.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := NewIngester(IngesterConfig{Keys: testKeys()}).PollGatewayPublishFailures(context.Background(), pool, now); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := droppedRows(t, pool); len(got) != 1 || got[0].Signal.Count != 7 {
		t.Fatalf("concurrent polls stored %d rows, want one with count 7", len(got))
	}
}
