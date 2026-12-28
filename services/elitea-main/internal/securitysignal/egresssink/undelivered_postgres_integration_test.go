package egresssink_test

// platform.signal_dropped from the egress proxy's undelivered signals
// (ADR-0058 section 3, issue #3648; shared/0388) against a real PostgreSQL,
// through the service and the production sink.

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/jackc/pgx/v5/pgxpool"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/egresssink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/egressaudit"
)

const proxyProcess = "elitea-egress-proxy-7f9c-qwert-0a1b2c3d4e5f"

func newUndeliveredService(t *testing.T, pool *pgxpool.Pool, cfg securitysignal.IngesterConfig) *egressaudit.Server {
	t.Helper()
	sink, err := egresssink.New(securitysignal.NewIngester(cfg), pool)
	if err != nil {
		t.Fatal(err)
	}
	server, err := egressaudit.NewServer(noSummaries{}, []string{"dns:" + proxyIdentity})
	if err != nil {
		t.Fatal(err)
	}
	return server.WithUndelivered(sink)
}

func undelivered(process string, hostRefused, ackHostRefused int64) *runtimev1.ReportUndeliveredSignalsRequestV1 {
	request := &runtimev1.ReportUndeliveredSignalsRequestV1{ProcessId: process, Undelivered: []*runtimev1.EgressUndeliveredSignalsV1{{
		Type: runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_HOST_REFUSED, Count: hostRefused,
	}}}
	if ackHostRefused > 0 {
		request.Acknowledged = []*runtimev1.EgressUndeliveredSignalsV1{{
			Type: runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_HOST_REFUSED, Count: ackHostRefused,
		}}
	}
	return request
}

// raisedDrops are the stored platform.signal_dropped, oldest first; none
// may name the proxy process.
func raisedDrops(t *testing.T, pool *pgxpool.Pool) []securitysignal.Canonical {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT canonical FROM elitea_runtime.security_signals
		WHERE signal_type = 'platform.signal_dropped' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []securitysignal.Canonical
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "qwert") {
			t.Fatalf("a raised signal names the proxy process: %s", raw)
		}
		var c securitysignal.Canonical
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

func report(t *testing.T, server *egressaudit.Server, request *runtimev1.ReportUndeliveredSignalsRequestV1) {
	t.Helper()
	if _, err := server.ReportUndeliveredSignals(asProxy(), request); err != nil {
		t.Fatal(err)
	}
}

// A Main that refuses the report (no deployment key yet) stores nothing; the
// proxy reports again, and the Main that accepts raises exactly one
// platform.signal_dropped for the lost batch. Another replica, a retried
// report and a restarted Main raise nothing more.
func TestALostEgressBatchRaisesOneSignalDroppedOnceMainAccepts(t *testing.T) {
	pool := newPool(t)
	refusing := newUndeliveredService(t, pool, securitysignal.IngesterConfig{})
	if _, err := refusing.ReportUndeliveredSignals(asProxy(), undelivered(proxyProcess, 3, 0)); status.Code(err) != codes.Unavailable {
		t.Fatalf("a Main without the key answered %v, want Unavailable", err)
	}
	if n := len(raisedDrops(t, pool)); n != 0 {
		t.Fatalf("the refusing Main raised %d", n)
	}

	mainA := newUndeliveredService(t, pool, securitysignal.IngesterConfig{Keys: signaltest.Keys()})
	report(t, mainA, undelivered(proxyProcess, 3, 0))
	got := raisedDrops(t, pool)
	if len(got) != 1 {
		t.Fatalf("%d raises for the lost batch, want 1", len(got))
	}
	s := got[0].Signal
	if s.Count != 3 || s.Severity != securitysignal.SeverityHigh || s.Disposition != securitysignal.DispositionObserved ||
		len(s.Labels) != 2 || s.Labels[0] != "egress.host_refused" || s.Labels[1] != "producer:elitea-egress-proxy" || got[0].ProjectGUID != securitysignal.PlatformPartition {
		t.Fatalf("raised %+v signal %+v", got[0], s)
	}

	t.Run("another replica, a retry and a restart raise nothing", func(t *testing.T) {
		mainB := newUndeliveredService(t, pool, securitysignal.IngesterConfig{Keys: signaltest.Keys()})
		report(t, mainB, undelivered(proxyProcess, 3, 0))
		report(t, mainA, undelivered(proxyProcess, 3, 3))
		// A late report with a lower count never lowers the row.
		report(t, mainB, undelivered(proxyProcess, 2, 0))
		// A raise whose observation was lost derives the same event id.
		if _, err := pool.Exec(context.Background(), `UPDATE elitea_runtime.egress_proxy_undelivered_signals SET observed_count = 0`); err != nil {
			t.Fatal(err)
		}
		report(t, newUndeliveredService(t, pool, securitysignal.IngesterConfig{Keys: signaltest.Keys()}), undelivered(proxyProcess, 3, 0))
		if n := len(raisedDrops(t, pool)); n != 1 {
			t.Fatalf("%d raises, want 1", n)
		}
	})

	t.Run("a grown count raises what it adds", func(t *testing.T) {
		report(t, mainA, undelivered(proxyProcess, 5, 3))
		got := raisedDrops(t, pool)
		if len(got) != 2 || got[1].Signal.Count != 2 {
			t.Fatalf("%d raises, last %+v", len(got), got[len(got)-1].Signal)
		}
	})

	t.Run("a row Main deleted starts at what it acknowledged", func(t *testing.T) {
		report(t, mainA, undelivered("elitea-egress-proxy-back-000000000000", 120, 100))
		got := raisedDrops(t, pool)
		if len(got) != 3 || got[2].Signal.Count != 20 {
			t.Fatalf("%d raises, last %+v", len(got), got[len(got)-1].Signal)
		}
	})

	t.Run("a stale, fully observed row is deleted", func(t *testing.T) {
		if _, err := pool.Exec(context.Background(), `UPDATE elitea_runtime.egress_proxy_undelivered_signals
			SET updated_at = now() - interval '25 hours' WHERE process_id = $1`, proxyProcess); err != nil {
			t.Fatal(err)
		}
		report(t, mainA, undelivered("elitea-egress-proxy-other-000000000000", 1, 0))
		var n int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.egress_proxy_undelivered_signals
			WHERE process_id = $1`, proxyProcess).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%d stale rows left", n)
		}
	})
}

// Replicas receiving the same report at once store one signal.
func TestConcurrentReportsRaiseOnce(t *testing.T) {
	pool := newPool(t)
	var wg sync.WaitGroup
	for range 4 {
		server := newUndeliveredService(t, pool, securitysignal.IngesterConfig{Keys: signaltest.Keys()})
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := server.ReportUndeliveredSignals(asProxy(), undelivered(proxyProcess, 7, 0)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := raisedDrops(t, pool); len(got) != 1 || got[0].Signal.Count != 7 {
		t.Fatalf("%d raises, want one with count 7", len(got))
	}
}
