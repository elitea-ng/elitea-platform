package securitysignal

// Pre-authentication flood control against a real PostgreSQL (ADR-0058
// E0.6b, #2630): credential-stuffing load tests with a fake clock, through
// the request-path buffer (aggregation, two budgets) and ingest (coalescing
// and the ledger row caps). Runs when ELITEA_TEST_DATABASE_URL is set.
//
// Each test offers its signals one simulated millisecond apart and drains
// the buffer at every simulated second, so the ingest clock, the
// aggregation seconds and the row cap minute all move with the fake clock.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
)

// typePreAuthOnce is a fixture access.* type that never coalesces: every
// signal is a ledger row unless the per-key cap refuses it.
const typePreAuthOnce = "access.preauth_fixture"

func preAuthRegistry(t *testing.T) *Registry {
	t.Helper()
	r, err := buildRegistry(builtinSets, builtinDetectors)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Register(Type{
		Name: typePreAuthOnce, Title: "Fixture pre-authentication type",
		Dispositions: []Disposition{DispositionRejected},
		Severity:     []SeverityRow{{Disposition: DispositionRejected, Severity: SeverityLow}},
		NoCoalesce:   true,
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

// floodRig is a buffer over a real ingester, both on one fake clock.
type floodRig struct {
	t       *testing.T
	pool    *pgxpool.Pool
	clock   *atomicTime
	metrics *SignalMetrics
	buffer  *Buffer
}

func newFloodRig(t *testing.T, caps RowCaps) *floodRig {
	t.Helper()
	pool := newLedgerPool(t, 4)
	registry := preAuthRegistry(t)
	clock := &atomicTime{}
	// The minute starts on a minute boundary: one row cap minute, one
	// coalescing window.
	clock.set(time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC))
	metrics := NewSignalMetrics(registry)
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Registry: registry, Now: clock.get, Metrics: metrics, RowCaps: caps})
	b, err := NewBuffer(BufferConfig{Ingester: ing, DB: pool, Now: clock.get, Ticker: newManualTicker().seam})
	if err != nil {
		t.Fatal(err)
	}
	return &floodRig{t: t, pool: pool, clock: clock, metrics: metrics, buffer: b}
}

// flood offers n pre-authentication failures one millisecond apart, the
// client key of each from key(i), and drains at every second.
func (r *floodRig) flood(n int, signalType string, key func(i int) string) {
	r.t.Helper()
	start := r.clock.get()
	ctx := context.Background()
	for i := range n {
		at := start.Add(time.Duration(i) * 6 * time.Millisecond) // 10 000 in one minute
		if at.Unix() != r.clock.get().Unix() {
			r.clock.set(at)
			r.buffer.flushAggregation(false)
			r.buffer.drain(ctx)
		}
		r.clock.set(at)
		r.buffer.Offer(BudgetPreAuth, Input{
			EventID: uuid.NewString(), Time: at, Type: signalType, Disposition: DispositionRejected,
			Actor: InputActor{Type: "unknown", Role: "subject"}, API: "mcp.endpoint",
			Labels: []string{LabelCode + "agent_assertion_invalid"}, ClientKey: key(i),
		})
	}
	r.buffer.flushAggregation(true)
	r.buffer.drain(ctx)
}

// stood is what the ledger holds for a type inside a client prefix: the
// rows, the signals the rows stand for (signal.count, else 1) and the
// signals folded into the windows those rows opened.
func (r *floodRig) stood(signalType, prefix string) (rows, inRows, inWindows int64) {
	r.t.Helper()
	ctx := context.Background()
	if err := r.pool.QueryRow(ctx, `
SELECT count(*), COALESCE(sum(COALESCE((convert_from(canonical, 'UTF8')::jsonb->'signal'->>'count')::bigint, 1)), 0)
  FROM elitea_runtime.security_signals
 WHERE signal_type = $1 AND client_key::inet <<= $2::inet`, signalType, prefix).Scan(&rows, &inRows); err != nil {
		r.t.Fatal(err)
	}
	if err := r.pool.QueryRow(ctx, `
SELECT COALESCE(sum(w.count), 0)
  FROM elitea_runtime.security_signal_windows w
  JOIN elitea_runtime.security_signals s ON s.event_id = w.first_event_id
 WHERE w.signal_type = $1 AND s.client_key::inet <<= $2::inet`, signalType, prefix).Scan(&inWindows); err != nil {
		r.t.Fatal(err)
	}
	return rows, inRows, inWindows
}

func (r *floodRig) capped() (key, prefix int64) {
	r.metrics.mu.Lock()
	defer r.metrics.mu.Unlock()
	return int64(r.metrics.capped[RowCapKey]), int64(r.metrics.capped[RowCapPrefix])
}

func (r *floodRig) accepted(signalType string) int64 {
	r.metrics.mu.Lock()
	defer r.metrics.mu.Unlock()
	var n uint64
	for s, v := range r.metrics.signals {
		if s.typ == signalType {
			n += v
		}
	}
	return int64(n)
}

// Acceptance: 10 000 equal pre-authentication failures in one minute write
// at most N ledger rows for the key, and the counters count every signal
// the cap refused.
func TestPreAuthFloodOfOneKeyStaysInsideTheKeyCap(t *testing.T) {
	const n, capN = 10000, 5
	rig := newFloodRig(t, RowCaps{PerKey: capN, PerPrefix: 1000})
	rig.flood(n, typePreAuthOnce, func(int) string { return "203.0.113.7" })

	rows, inRows, inWindows := rig.stood(typePreAuthOnce, "203.0.113.7/32")
	if rows > capN || rows == 0 {
		t.Fatalf("%d ledger rows for the key, want 1..%d", rows, capN)
	}
	key, prefix := rig.capped()
	t.Logf("rows %d stand for %d, folded %d, capped key %d prefix %d", rows, inRows, inWindows, key, prefix)
	// Every signal is counted: in a row (each row stands for its count),
	// or capped. The fixture type never coalesces.
	if inWindows != 0 || key != n-inRows || prefix != 0 {
		t.Fatalf("rows stand for %d, windows %d, capped key %d prefix %d; want capped = %d - %d", inRows, inWindows, key, prefix, n, inRows)
	}
	if got := rig.accepted(typePreAuthOnce); got != n {
		t.Fatalf("elitea_security_signals_total counted %d, want every signal (%d)", got, n)
	}
	// The aggregation made one entry per second: 60 entries for 10 000.
	if inRows < int64(rows) || inRows > n {
		t.Fatalf("rows stand for %d signals", inRows)
	}

	// A coalesced type (access.authn_failed) writes one row and folds the
	// rest into its window: no cap needed, every signal still counted.
	rig2 := newFloodRig(t, RowCaps{PerKey: capN, PerPrefix: 1000})
	rig2.flood(n, "access.authn_failed", func(int) string { return "198.51.100.9" })
	rows, inRows, inWindows = rig2.stood("access.authn_failed", "198.51.100.9/32")
	if key, prefix := rig2.capped(); rows != 1 || inRows+inWindows != n || key != 0 || prefix != 0 {
		t.Fatalf("coalesced: %d rows standing for %d, %d folded, capped %d/%d", rows, inRows, inWindows, key, prefix)
	}
}

// Acceptance: 10 000 failures from 10 000 distinct /64s of one /48 write at
// most M ledger rows for the /48; the counters count every capped signal.
func TestPreAuthFloodRotatingSlash64sStaysInsideTheSlash48Cap(t *testing.T) {
	const n, capM = 10000, 20
	rig := newFloodRig(t, RowCaps{PerKey: 1000, PerPrefix: capM})
	rig.flood(n, "access.authn_failed", func(i int) string { return fmt.Sprintf("2001:db8:7:%x::/64", i) })

	rows, inRows, inWindows := rig.stood("access.authn_failed", "2001:db8:7::/48")
	if rows > capM || rows == 0 {
		t.Fatalf("%d ledger rows for the /48, want 1..%d", rows, capM)
	}
	key, prefix := rig.capped()
	t.Logf("rows %d stand for %d, folded %d, capped key %d prefix %d", rows, inRows, inWindows, key, prefix)
	if key != 0 || prefix != n-inRows-inWindows {
		t.Fatalf("rows stand for %d, windows fold %d, capped key %d prefix %d; want prefix = %d - rows - folds",
			inRows, inWindows, key, prefix, n)
	}
	if got := rig.accepted("access.authn_failed"); got != n {
		t.Fatalf("elitea_security_signals_total counted %d, want %d", got, n)
	}
	// Another /48 is not touched by this one's cap.
	rig.clock.set(rig.clock.get().Add(time.Second))
	rig.flood(1, "access.authn_failed", func(int) string { return "2001:db8:8:1::/64" })
	if rows, _, _ := rig.stood("access.authn_failed", "2001:db8:8::/48"); rows != 1 {
		t.Fatalf("another /48 wrote %d rows, want 1", rows)
	}
}

// Acceptance: the same for IPv4. A /24 holds 256 addresses, so 10 000
// failures cycle through every address of one /24.
func TestPreAuthFloodInsideOneSlash24StaysInsideItsCap(t *testing.T) {
	const n, capM = 10000, 20
	rig := newFloodRig(t, RowCaps{PerKey: 1000, PerPrefix: capM})
	rig.flood(n, "access.authn_failed", func(i int) string { return fmt.Sprintf("192.0.2.%d", i%256) })

	rows, inRows, inWindows := rig.stood("access.authn_failed", "192.0.2.0/24")
	if rows > capM || rows == 0 {
		t.Fatalf("%d ledger rows for the /24, want 1..%d", rows, capM)
	}
	key, prefix := rig.capped()
	t.Logf("rows %d stand for %d, folded %d, capped key %d prefix %d", rows, inRows, inWindows, key, prefix)
	if key != 0 || prefix != n-inRows-inWindows {
		t.Fatalf("rows stand for %d, windows fold %d, capped key %d prefix %d", inRows, inWindows, key, prefix)
	}
	if got := rig.accepted("access.authn_failed"); got != n {
		t.Fatalf("elitea_security_signals_total counted %d, want %d", got, n)
	}
}

// Acceptance: a flood of pre-authentication failures, from the same /24 as
// the authenticated caller, does not stop an authenticated
// access.cross_tenant being ingested: it is never aggregated or capped.
func TestPreAuthFloodDoesNotStopAnAuthenticatedCrossTenantSignal(t *testing.T) {
	rig := newFloodRig(t, RowCaps{PerKey: 1, PerPrefix: 1})
	inB, _, _ := seedCrossTenant(t, rig.pool)
	// The pre-auth budget fills: distinct /24s over a few seconds (a second's
	// table holds fewer entries than the budget), offered without a drain.
	for i := range 3 * DefaultPreAuthBudget {
		if i%900 == 899 {
			rig.clock.set(rig.clock.get().Add(time.Second))
		}
		rig.buffer.Offer(BudgetPreAuth, Input{
			EventID: uuid.NewString(), Time: rig.clock.get(), Type: "access.authn_failed", Disposition: DispositionRejected,
			Actor: InputActor{Type: "unknown", Role: "subject"}, ClientKey: fmt.Sprintf("10.%d.%d.1", i/256, i%256),
		})
	}
	rig.clock.set(rig.clock.get().Add(time.Second))
	rig.buffer.flushAggregation(false)
	if rig.buffer.Len(BudgetPreAuth) != DefaultPreAuthBudget {
		t.Fatalf("the pre-auth budget holds %d, want it full", rig.buffer.Len(BudgetPreAuth))
	}
	// Two authenticated refusals from inside the flooded /24s: neither is
	// capped (caps of 1) nor dropped.
	sink := AccessRefusalSignals{Buffer: rig.buffer}
	sink.AccessRefused(accesssignal.Refusal{Kind: accesssignal.KindCrossTenant, UserGUID: crossCaller, ProjectID: objectids.ProjectIDFromTestNumber(uint64(crossProjectA)),
		Check: accesssignal.CheckEntityOwner, Reason: "foreign_entity", EntityKind: accesssignal.EntityConversation, EntityID: inB,
		ClientKey: "10.0.0.1", Time: rig.clock.get()})
	sink.AccessRefused(accesssignal.Refusal{Kind: accesssignal.KindAuthzDenied, UserGUID: crossCaller, ProjectID: objectids.ProjectIDFromTestNumber(uint64(crossProjectA)),
		Code: "missing_permission", ClientKey: "10.0.0.1", Time: rig.clock.get()})
	rig.buffer.drain(context.Background())
	if n := countSignals(t, rig.pool, `signal_type = $1 AND client_key = '10.0.0.1'`, TypeCrossTenant); n != 1 {
		t.Fatalf("%d access.cross_tenant rows, want 1", n)
	}
	if n := countSignals(t, rig.pool, `signal_type = $1`, TypeAuthzDenied); n != 1 {
		t.Fatalf("%d access.authz_denied rows, want 1", n)
	}
	// The pre-auth flood itself stayed inside the caps: one row per /24 at
	// most (each /24 here is one key).
	if n := countSignals(t, rig.pool, `signal_type = 'access.authn_failed'`); n > DefaultPreAuthBudget {
		t.Fatalf("%d pre-auth rows", n)
	}
}

// A full aggregation table stores its overflow entries like any other: per
// type, every signal counted once, nothing lost between the table and the
// ledger. A coalesced type's window holds every signal the opening row does
// not (the window count starts at 0; the opening row carries its own).
func TestPreAuthOverflowEntriesReachTheLedgerPerType(t *testing.T) {
	const n = 2000
	rig := newFloodRig(t, RowCaps{PerKey: 1000, PerPrefix: 100000})
	rig.buffer.preauth = newPreAuthTable(PreAuthAggregation{Size: MinPreAuthTableSize}, nil, rig.metrics)
	types := []string{"access.authn_failed", typePreAuthOnce}
	for _, typ := range types {
		// Distinct /24s, about 167 a second against 60 own places.
		rig.flood(n, typ, func(i int) string { return fmt.Sprintf("10.%d.%d.1", i/256, i%256) })
	}
	for _, typ := range types {
		rows, inRows, inWindows := rig.stood(typ, "10.0.0.0/8")
		t.Logf("%s: %d rows stand for %d, %d in windows", typ, rows, inRows, inWindows)
		if inRows+inWindows != n {
			t.Fatalf("%s: rows %d stand for %d and windows %d, want %d in all", typ, rows, inRows, inWindows, n)
		}
		if got := rig.accepted(typ); got != n {
			t.Fatalf("%s: counted %d, want %d", typ, got, n)
		}
	}
	var overflowRows int64
	if err := rig.pool.QueryRow(context.Background(), `
SELECT count(*) FROM elitea_runtime.security_signals
 WHERE convert_from(canonical, 'UTF8')::jsonb->'signal'->'labels' ? 'aggregation:overflow'`).Scan(&overflowRows); err != nil {
		t.Fatal(err)
	}
	if overflowRows == 0 {
		t.Fatal("no overflow entry reached the ledger")
	}
	if key, prefix := rig.capped(); key != 0 || prefix != 0 {
		t.Fatalf("capped %d/%d", key, prefix)
	}
}
