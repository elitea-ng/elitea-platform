package securitysignal

// Runtime control plane refusals (#2361) against a real PostgreSQL. Runs
// when ELITEA_TEST_DATABASE_URL is set; skips otherwise (newLedgerPool).

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
)

// The execution id a refused workload names is a claim: even when it names
// a real run of another tenant's project, the signal stays in the platform
// partition, attribution unresolved, with nothing of that run attached
// (no agent, release or conversation). The clear client key is kept (an
// access.* type).
func TestARuntimeRefusalNeverAttachesTheRunItNames(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := newTestIngester()
	const execution = "fedcba9876543210fedcba9876543210"
	seedRun(t, pool, execution, 7, 42, 8, uuid.NewString())

	r := runtimeRefusal()
	r.ExecutionID = execution
	in, ok := DeriveRuntimeRefusalSignal(r)
	if !ok {
		t.Fatal("not derived")
	}
	row, _ := ingestOne(t, pool, ing, in)
	c := canonicalOf(t, row)
	if c.Signal.Attribution != AttributionUnresolved || c.Target != nil || c.Correlation == nil ||
		c.Correlation.CorrelationID != execution || c.Correlation.ConversationID != "" {
		t.Fatalf("the named run was attached: %s", row.Canonical)
	}
	var (
		partition       string
		project         *string
		clientKey, conv *string
	)
	if err := pool.QueryRow(context.Background(),
		`SELECT partition, project_guid::text, client_key, conversation_id::text FROM elitea_runtime.security_signals WHERE id = $1`, row.ID,
	).Scan(&partition, &project, &clientKey, &conv); err != nil {
		t.Fatal(err)
	}
	if partition != PlatformPartition || project == nil || *project != PlatformPartition || conv != nil || clientKey == nil || *clientKey != r.ClientKey() {
		t.Fatalf("partition %s project %d conversation %v client key %v", partition, project, conv, clientKey)
	}
	if n := countSignals(t, pool, `project_guid = '`+testProjectOf(7).String()+`'`); n != 0 {
		t.Fatalf("%d signals in the named run's project", n)
	}
}

// The flood bound of a refusal that names an execution, through the real
// sink: the first of a key in a second keeps its id, the rest fold, then
// the ledger's row caps and coalescing apply. The execution id is not part
// of the dedup key, so forging a new one per call opens no new window and
// no new row-cap key: a flood of distinct forged ids from one peer writes
// one row and every refusal is still counted.
func TestARuntimeRefusalFloodWithForgedExecutionIDsWritesOneRowPerKey(t *testing.T) {
	const n = 2000
	for name, mutate := range map[string]func(r *runtimesignal.Refusal){
		"a verified peer identity": func(*runtimesignal.Refusal) {},
		"a peer address":           func(r *runtimesignal.Refusal) { r.PeerIdentity = "" },
	} {
		t.Run(name, func(t *testing.T) {
			rig := newFloodRig(t, RowCaps{PerKey: 5, PerPrefix: 50})
			ctx := context.Background()
			start := rig.clock.get()
			sink := NewRuntimeRefusalSignals(rig.buffer)
			var key string
			for i := range n {
				at := start.Add(time.Duration(i) * 25 * time.Millisecond) // 50 s
				if at.Unix() != rig.clock.get().Unix() {
					rig.clock.set(at)
					rig.buffer.flushAggregation(false)
					rig.buffer.drain(ctx)
				}
				rig.clock.set(at)
				r := runtimeRefusal()
				mutate(&r)
				r.Time = at
				r.ExecutionID = fmt.Sprintf("%032x", i+1)
				key = r.ClientKey()
				sink.WorkloadRefused(r)
			}
			rig.buffer.flushAggregation(true)
			rig.buffer.drain(ctx)
			var rows, inWindows int64
			if err := rig.pool.QueryRow(ctx, `
SELECT count(*), COALESCE((SELECT sum(w.count) FROM elitea_runtime.security_signal_windows w
                            JOIN elitea_runtime.security_signals s ON s.event_id = w.first_event_id
                           WHERE s.client_key = $1), 0)
  FROM elitea_runtime.security_signals WHERE client_key = $1`, key).Scan(&rows, &inWindows); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || rows+inWindows < n-1 || rig.accepted("access.authn_failed") != n {
				t.Fatalf("%d rows, %d folded, %d counted of %d", rows, inWindows, rig.accepted("access.authn_failed"), n)
			}
			if n := countSignals(t, rig.pool, `project_guid <> '00000000-0000-0000-0000-000000000000'`); n != 0 {
				t.Fatalf("%d refusals left the platform partition", n)
			}
		})
	}
}

// A reporter's prefix-level summary (the sub-application host's folded
// refusals, #2363), as reportsink.Input builds it, is stored with the key
// exactly as sent, keyed by its digest, in the platform partition.
func TestAReportedPrefixKeySummaryIsStoredAsSent(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := newTestIngester()
	at := time.Now().UTC().Truncate(time.Millisecond)
	for _, key := range []string{"203.0.113.0/24", "2001:db8:1::/48"} {
		in := Input{
			EventID: uuid.NewString(), Time: at, Type: runtimeRefusalType, Disposition: DispositionRejected,
			Labels: []string{"aggregation:prefix", "reason:peer_not_allowed", "rpc:/elitea.subapp.v1.ProviderService/Slots"},
			Origin: OriginServer, Actor: InputActor{Type: "unknown"}, ClientKey: key,
			Summary: &Summary{Count: 40, FirstSeen: at.Add(-time.Second), LastSeen: at},
		}
		row, _ := ingestOne(t, pool, ing, in)
		var stored *string
		var partition string
		if err := pool.QueryRow(context.Background(),
			`SELECT client_key, partition FROM elitea_runtime.security_signals WHERE id = $1`, row.ID).Scan(&stored, &partition); err != nil {
			t.Fatal(err)
		}
		if stored == nil || *stored != key || partition != PlatformPartition {
			t.Fatalf("%s: stored %v in partition %s", key, stored, partition)
		}
		if c := canonicalOf(t, row); c.ClientKeyDigest == "" || c.Signal.Count != 40 {
			t.Fatalf("%s: canonical %s", key, row.Canonical)
		}
	}
}
