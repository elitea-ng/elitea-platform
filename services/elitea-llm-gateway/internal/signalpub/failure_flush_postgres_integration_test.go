package signalpub

// The gateway half of ADR-0058 E1.10c (issue 2651) against a real
// PostgreSQL with the shipped migration: a refused publish of a
// content.provider_refusal moves the per-type count and, after the flush,
// the replica's row in gateway.security_signal_publish_failures; elitea-main
// raises platform.signal_dropped from that row
// (internal/securitysignal/dropped_postgres_integration_test.go there).
//
// It runs when ELITEA_TEST_DATABASE_URL names a database; CI - Gateway sets
// ELITEA_REQUIRE_GATEWAY_POSTGRES_TEST, which turns a skip into a failure.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/pgtest"
)

const failureMigration = "0307_gateway_signal_publish_failures.sql"

// openFailurePool creates a private database (pgtest, issue 3528) with the
// shipped table, so this package's DDL never takes locks on a database that
// another package's tests write.
func openFailurePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if os.Getenv(pgtest.DatabaseURLEnv) == "" {
		pgtest.Skip(t, "set %s to run the publish failure flush test", pgtest.DatabaseURLEnv)
	}
	sql, err := os.ReadFile(filepath.Join("..", "..", "..", "elitea-main", "migrations", "shared", failureMigration))
	if err != nil {
		t.Fatalf("read the shipped migration: %v", err)
	}
	pool := pgtest.Database(t, "gw_signalpub", 2)
	if _, err := pool.Exec(t.Context(), `CREATE SCHEMA IF NOT EXISTS gateway`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), string(sql)); err != nil {
		t.Fatalf("apply %s: %v", failureMigration, err)
	}
	return pool
}

func TestRefusedPublishMovesTheFailureRowAfterTheFlush(t *testing.T) {
	pool := openFailurePool(t)
	replica := fmt.Sprintf("gw-test-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM gateway.security_signal_publish_failures WHERE replica_id = $1`, replica)
	})
	p := refusedPublisher(t)
	f := NewFailureFlusher(FailureFlusherConfig{Publisher: p, Store: PoolFailureStore{Pool: pool}, ReplicaID: replica, Logger: discard()})
	read := func() (int64, int64) {
		t.Helper()
		var failed, observed int64
		err := pool.QueryRow(t.Context(), `SELECT failed_count, observed_count FROM gateway.security_signal_publish_failures
			WHERE replica_id = $1 AND signal_type = 'content.provider_refusal'`, replica).Scan(&failed, &observed)
		if err != nil {
			t.Fatal(err)
		}
		return failed, observed
	}

	p.Publish(testSignal(t, 1, "content.provider_refusal"))
	waitFor(t, func() bool { return p.Lost()["content.provider_refusal"] == 1 })
	if err := f.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if failed, _ := read(); failed != 1 {
		t.Fatalf("failed_count = %d after one refused publish, want 1", failed)
	}

	// elitea-main's observation is never overwritten by the gateway.
	if _, err := pool.Exec(t.Context(), `UPDATE gateway.security_signal_publish_failures SET observed_count = 1
		WHERE replica_id = $1`, replica); err != nil {
		t.Fatal(err)
	}
	p.Publish(testSignal(t, 2, "content.provider_refusal"))
	waitFor(t, func() bool { return p.Lost()["content.provider_refusal"] == 2 })
	if err := f.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if failed, observed := read(); failed != 2 || observed != 1 {
		t.Fatalf("failed_count %d observed_count %d, want 2 and 1", failed, observed)
	}

	// elitea-main observed the row in full and deleted it as stale (this
	// replica could not write for a day). The next write creates it again
	// from the count of the last successful write, so elitea-main raises
	// only the signals lost since then.
	if _, err := pool.Exec(t.Context(), `DELETE FROM gateway.security_signal_publish_failures WHERE replica_id = $1`, replica); err != nil {
		t.Fatal(err)
	}
	p.Publish(testSignal(t, 3, "content.provider_refusal"))
	waitFor(t, func() bool { return p.Lost()["content.provider_refusal"] == 3 })
	if err := f.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if failed, observed := read(); failed != 3 || observed != 2 {
		t.Fatalf("re-created row: failed_count %d observed_count %d, want 3 and 2", failed, observed)
	}
}
