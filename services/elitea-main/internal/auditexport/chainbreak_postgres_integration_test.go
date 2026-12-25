package auditexport

// The export's chain continuity check against a real PostgreSQL (ADR-0058
// E4.8a, issue 2395). For each stream (admin_audit, security_audit,
// run_steps, security_signal) a planted break, found by two sinks and two
// relay instances, raises platform.chain_broken once (one ingest, one ledger
// row), the batch is still sent, and every later event of the partition
// carries chain.status broken_since=<sequence>. A sequence gap is a break,
// rows exported out of chain order by concurrent writers are not, the
// admin_audit prefix from before 0206 is not, a sink that filters still sees
// the status, and on the signal ledger an epoch link that cannot be vouched
// for marks its epoch unverifiable without a signal, while a stored
// previous epoch that does not match the link is a break even when the link
// is unsigned.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

// chainRaises counts the platform.chain_broken ingests, through the real
// ingester.
type chainRaises struct {
	mu    sync.Mutex
	calls []securitysignal.ChainBreak
}

func (c *chainRaises) check(t *testing.T) ChainCheck {
	t.Helper()
	ingester := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: signaltest.Keys()})
	return ChainCheck{Signal: func(ctx context.Context, tx pgx.Tx, b securitysignal.ChainBreak) error {
		c.mu.Lock()
		c.calls = append(c.calls, b)
		c.mu.Unlock()
		return ingester.IngestChainBreak(ctx, tx, b)
	}}
}

func (c *chainRaises) all() []securitysignal.ChainBreak {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]securitysignal.ChainBreak(nil), c.calls...)
}

// assertOneRaise checks one ingest, one ledger row of the type with the
// break's labels, and one state row.
func assertOneRaise(t *testing.T, pool *pgxpool.Pool, raises *chainRaises, stream, partition string, seq int64, reason string) {
	t.Helper()
	calls := raises.all()
	if len(calls) != 1 {
		t.Fatalf("%d platform.chain_broken raises, want 1: %+v", len(calls), calls)
	}
	if b := calls[0]; b.Stream != stream || b.Partition != partition || b.Sequence != seq || b.Reason != reason {
		t.Fatalf("raised %+v, want %s %s %d %s", b, stream, partition, seq, reason)
	}
	signals := signaltest.SignalsOf(t, pool, securitysignal.TypeChainBroken)
	if len(signals) != 1 {
		t.Fatalf("%d platform.chain_broken ledger rows, want 1", len(signals))
	}
	for prefix, want := range map[string]string{
		securitysignal.LabelStream: stream, securitysignal.LabelPartition: partition,
		securitysignal.LabelSequence: strconv.FormatInt(seq, 10), securitysignal.LabelReason: reason,
	} {
		if got, ok := signals[0].Label(prefix); !ok || got != want {
			t.Fatalf("label %s = %q %v, want %q", prefix, got, ok, want)
		}
	}
	if n := chainStateRows(t, pool, stream, "broken"); n != 1 {
		t.Fatalf("%d broken chain state rows for %s, want 1", n, stream)
	}
}

func chainStateRows(t *testing.T, pool *pgxpool.Pool, stream, status string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.audit_export_chain_state WHERE stream = $1 AND status = $2`, stream, status).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// asReplica runs sql with triggers off, the only way a test can write what
// the append-only triggers refuse (a planted break).
func asReplica(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), `SET LOCAL session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(context.Background(), sql, args...)
		return err
	}); err != nil {
		t.Fatalf("planting: %v", err)
	}
}

var wrongHash = bytes.Repeat([]byte{0x99}, 32)

// statuses maps each delivered event's chain sequence to its chain.status.
func (f *flakySink) statuses() map[int64]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[int64]string{}
	for _, c := range f.chains {
		if c != nil {
			out[c.Sequence] = c.Status
		}
	}
	return out
}

// assertMarkedFrom checks that every delivered event at or after from
// carries broken_since=from and none before it does.
func assertMarkedFrom(t *testing.T, sink *flakySink, from int64, prefix string) {
	t.Helper()
	statuses := sink.statuses()
	if len(statuses) == 0 {
		t.Fatalf("sink %s received no chained event", sink.Name())
	}
	for seq, status := range statuses {
		want := ""
		if seq >= from {
			want = prefix + strconv.FormatInt(from, 10)
		}
		if status != want {
			t.Fatalf("sink %s: sequence %d carries %q, want %q (all: %v)", sink.Name(), seq, status, want, statuses)
		}
	}
}

func assertUnmarked(t *testing.T, sink *flakySink) {
	t.Helper()
	for seq, status := range sink.statuses() {
		if status != "" {
			t.Fatalf("sink %s: sequence %d carries %q on an intact chain", sink.Name(), seq, status)
		}
	}
}

// drainIgnoring drains until the sink holds want events, ignoring the
// errors of a sink that is down.
func drainIgnoring(t *testing.T, relay *AuditEventsRelay, sink *flakySink, want int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for len(sink.refs()) < want {
		if time.Now().After(deadline) {
			t.Fatalf("sink %s holds %d events, want %d", sink.Name(), len(sink.refs()), want)
		}
		_, _ = relay.Drain(context.Background())
		time.Sleep(20 * time.Millisecond)
	}
}

func chainSeqOf(t *testing.T, pool *pgxpool.Pool, auditID int64) int64 {
	t.Helper()
	var seq int64
	if err := pool.QueryRow(context.Background(),
		`SELECT partition_seq FROM elitea_runtime.audit_events_chain WHERE audit_id = $1`, auditID).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	return seq
}

// twoInstances relays with instance A while sink two is down, then hands
// over to instance B with sink two back: both sinks and both instances check
// the planted break.
func twoInstances(t *testing.T, newRelayFn func() *AuditEventsRelay, one, two *flakySink, want int) {
	t.Helper()
	two.setDown(true)
	a := newRelayFn()
	drainIgnoring(t, a, one, want)
	a.Close()
	two.setDown(false)
	b := newRelayFn()
	drainIgnoring(t, b, two, want)
	b.Close() // the next relay of the test takes the stream lock
}

func TestChainBreakAdminAuditRaisesOnceAndMarksTheRest(t *testing.T) {
	pool := newPreSwitchExportPool(t)
	ids := insertAudit(t, pool, 6, 0)
	planted := chainSeqOf(t, pool, ids[3])
	asReplica(t, pool, `UPDATE elitea_runtime.audit_events_chain SET prev_hash = $1 WHERE audit_id = $2`, wrongHash, ids[3])

	raises := &chainRaises{}
	check := raises.check(t)
	one, two := &flakySink{name: "one"}, &flakySink{name: "two"}
	twoInstances(t, func() *AuditEventsRelay {
		return newRelay(t, pool, one, func(c *AuditEventsConfig) {
			c.Sinks, c.FromBeginning, c.BatchSize, c.Chain = []Sink{one, two}, true, 2, check
		})
	}, one, two, 6)

	assertOneRaise(t, pool, raises, StreamAdminAudit, "0", planted, securitysignal.ReasonChainLinkMismatch)
	assertMarkedFrom(t, one, planted, ChainStatusBrokenSince)
	assertMarkedFrom(t, two, planted, ChainStatusBrokenSince)

	// The cursor holds the last chain values the sink received.
	var seq int64
	var hash []byte
	if err := pool.QueryRow(context.Background(), `
SELECT c.last_chain_sequence, c.last_chain_hash FROM elitea_runtime.audit_export_cursors c
  JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
 WHERE c.stream = $1 AND k.name = 'one'`, StreamAdminAudit).Scan(&seq, &hash); err != nil {
		t.Fatal(err)
	}
	var headHash []byte
	if err := pool.QueryRow(context.Background(),
		`SELECT hash FROM elitea_runtime.audit_events_chain WHERE audit_id = $1`, ids[5]).Scan(&headHash); err != nil {
		t.Fatal(err)
	}
	if seq != chainSeqOf(t, pool, ids[5]) || !bytes.Equal(hash, headHash) {
		t.Fatalf("cursor chain values = %d %x, want the last row's", seq, hash)
	}

	// Rows appended after the break keep the mark: the partition stays
	// broken until a re-anchor (E4.15a).
	more := insertAudit(t, pool, 2, 0)
	b := newRelay(t, pool, one, func(c *AuditEventsConfig) { c.Sinks, c.Chain = []Sink{one, two}, check })
	drainIgnoring(t, b, one, 8)
	if got := one.statuses()[chainSeqOf(t, pool, more[1])]; got != ChainStatusBrokenSince+strconv.FormatInt(planted, 10) {
		t.Fatalf("a later row carries %q", got)
	}
	if len(raises.all()) != 1 {
		t.Fatalf("the next batch raised again: %+v", raises.all())
	}
}

func TestChainBreakSequenceGapIsABreak(t *testing.T) {
	pool := newPreSwitchExportPool(t)
	ids := insertAudit(t, pool, 5, 0)
	missing := chainSeqOf(t, pool, ids[2])
	asReplica(t, pool, `DELETE FROM elitea_runtime.audit_events_chain WHERE audit_id = $1`, ids[2])
	asReplica(t, pool, `DELETE FROM centry.audit_events WHERE id = $1`, ids[2])

	raises := &chainRaises{}
	one := &flakySink{name: "one"}
	relay := newRelay(t, pool, one, func(c *AuditEventsConfig) { c.FromBeginning, c.BatchSize, c.Chain = true, 10, raises.check(t) })
	drainIgnoring(t, relay, one, 4)
	// The row after the missing one is the first outside the chain, and it is
	// in the same batch as the row before the gap.
	assertOneRaise(t, pool, raises, StreamAdminAudit, "0", missing+1, securitysignal.ReasonChainRowMissing)
	assertMarkedFrom(t, one, missing+1, ChainStatusBrokenSince)
}

func TestChainBreakConcurrentWritersOutOfChainOrderAreNotABreak(t *testing.T) {
	pool := newPreSwitchExportPool(t)
	ctx := context.Background()
	insertAudit(t, pool, 1, 0)
	// T1 takes its transaction id first, so its row sorts first in the
	// export order; T2 inserts and commits first, so its row has the lower
	// chain sequence. The export then reads seq n+1 before seq n, one row
	// per batch: the check must not call that a break.
	t1, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = t1.Rollback(ctx) }()
	if _, err := t1.Exec(ctx, `SELECT pg_current_xact_id()`); err != nil {
		t.Fatal(err)
	}
	first := insertAuditRows(t, pool, 1, 0)[0] // T2, autocommit; T1 is open, so no wait
	var later int64
	if err := t1.QueryRow(ctx, insertAuditSQL, 0.0).Scan(&later); err != nil {
		t.Fatal(err)
	}
	if err := t1.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if chainSeqOf(t, pool, later) != chainSeqOf(t, pool, first)+1 {
		t.Fatal("the chain did not follow the commit order")
	}

	raises := &chainRaises{}
	one := &flakySink{name: "one"}
	relay := newRelay(t, pool, one, func(c *AuditEventsConfig) { c.FromBeginning, c.BatchSize, c.Chain = true, 1, raises.check(t) })
	drainIgnoring(t, relay, one, 3)
	refs := one.refs()
	if refs[1] != ref(later) || refs[2] != ref(first) {
		t.Fatalf("export order = %v; the test needs seq %d before seq %d", refs, chainSeqOf(t, pool, later), chainSeqOf(t, pool, first))
	}
	if len(raises.all()) != 0 || chainStateRows(t, pool, StreamAdminAudit, "broken") != 0 {
		t.Fatalf("a false chain break: %+v", raises.all())
	}
	assertUnmarked(t, one)
}

func TestChainBreakPreChainAdminAuditPrefixIsNotABreak(t *testing.T) {
	pool := newPreSwitchExportPool(t)
	// Rows written before 0206 have no chain row (the chain trigger off
	// stands for them), then chained rows follow.
	for range 3 {
		asReplica(t, pool, insertAuditSQL, 0.0)
	}
	insertAudit(t, pool, 3, 0)
	raises := &chainRaises{}
	one := &flakySink{name: "one"}
	relay := newRelay(t, pool, one, func(c *AuditEventsConfig) { c.FromBeginning, c.BatchSize, c.Chain = true, 2, raises.check(t) })
	drainIgnoring(t, relay, one, 6)
	if len(raises.all()) != 0 || chainStateRows(t, pool, StreamAdminAudit, "broken") != 0 {
		t.Fatalf("the pre-chain prefix read as a break: %+v", raises.all())
	}
	assertUnmarked(t, one)
}

// filteringSink forwards only the events keep accepts, as a filtered sink
// does: the check ran before it, so what it forwards keeps chain.status.
type filteringSink struct {
	*flakySink
	keep func(Event) bool
}

func (f filteringSink) Send(ctx context.Context, events []Event) error {
	var kept []Event
	for _, e := range events {
		if f.keep(e) {
			kept = append(kept, e)
		}
	}
	return f.flakySink.Send(ctx, kept)
}

func TestChainBreakFilteredSinkStillReceivesTheStatus(t *testing.T) {
	pool := newPreSwitchExportPool(t)
	ids := insertAudit(t, pool, 6, 0)
	planted := chainSeqOf(t, pool, ids[2])
	asReplica(t, pool, `UPDATE elitea_runtime.audit_events_chain SET prev_hash = $1 WHERE audit_id = $2`, wrongHash, ids[2])
	raises := &chainRaises{}
	inner := &flakySink{name: "filtered"}
	// The sink drops the broken row itself and every other row: the rows it
	// does receive after the break are still marked.
	filtered := filteringSink{flakySink: inner, keep: func(e Event) bool { return e.Chain != nil && e.Chain.Sequence%2 != planted%2 }}
	relay, err := NewAuditEventsRelay(pool, AuditEventsConfig{
		Sinks: []Sink{filtered}, FromBeginning: true, BatchSize: 4, Chain: raises.check(t),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	drainIgnoring(t, relay, inner, 3)
	assertOneRaise(t, pool, raises, StreamAdminAudit, "0", planted, securitysignal.ReasonChainLinkMismatch)
	assertMarkedFrom(t, inner, planted, ChainStatusBrokenSince)
}

const insertChainedRunStepSQL = `
INSERT INTO elitea_runtime.run_steps (run_id, seq, step_id, generation, project_id, kind, actor, started_at, ended_at,
                                      inputs_digest, inputs_size, inputs_original_size, inputs_media_type, inputs_object_key,
                                      prev_hash, hash)
VALUES ($1, $2, gen_random_uuid(), 1, 3, 'tool_call', 'user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007', clock_timestamp(), clock_timestamp(),
        decode(repeat('ab', 32), 'hex'), 4, 4, 'application/json', '3/runs/x/s/inputs', $3, $4)`

func stepHash(run string, seq int) []byte {
	if seq == 0 {
		return make([]byte, 32)
	}
	h := bytes.Repeat([]byte{byte(seq)}, 32)
	h[0] = byte(len(run))
	return h
}

func TestChainBreakRunStepsRaisesOnceAndMarksTheRun(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	// Two runs, interleaved, so one position spans two chains; run-b's third
	// step does not link.
	for seq := 1; seq <= 4; seq++ {
		for _, run := range []string{"run-a", "run-bb"} {
			prev := stepHash(run, seq-1)
			if run == "run-bb" && seq == 3 {
				prev = wrongHash
			}
			if _, err := pool.Exec(ctx, insertChainedRunStepSQL, run, seq, prev, stepHash(run, seq)); err != nil {
				t.Fatal(err)
			}
		}
	}
	awaitExportable(t, pool)
	raises := &chainRaises{}
	check := raises.check(t)
	one, two := &flakySink{name: "one"}, &flakySink{name: "two"}
	twoInstances(t, func() *AuditEventsRelay {
		relay, err := NewRunStepsRelay(pool, AuditEventsConfig{
			Sinks: []Sink{one, two}, FromBeginning: true, BatchSize: 3, Chain: check,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(relay.Close)
		return relay
	}, one, two, 8)
	assertOneRaise(t, pool, raises, StreamRunSteps, "run:run-bb", 3, securitysignal.ReasonChainLinkMismatch)
	for _, sink := range []*flakySink{one, two} {
		sink.mu.Lock()
		for _, c := range sink.chains {
			want := ""
			if c.Partition == "run:run-bb" && c.Sequence >= 3 {
				want = "broken_since=3"
			}
			if c.Status != want {
				t.Errorf("sink %s: %s/%d carries %q, want %q", sink.name, c.Partition, c.Sequence, c.Status, want)
			}
		}
		sink.mu.Unlock()
	}
}

func TestChainBreakSecurityAuditRaisesOnceAndMarksTheRest(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	appender, err := securityaudit.NewPostgresAppender("elitea-main/integration")
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return appender.Append(ctx, tx, securityaudit.SecurityEvent{
				Type: securityaudit.TypeGrantChanged, TenantProjectID: 42, Action: "grant.revoke", PrincipalRef: "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007",
			})
		}); err != nil {
			t.Fatal(err)
		}
	}
	asReplica(t, pool, `UPDATE elitea_runtime.security_audit_outbox SET prev_hash = $1 WHERE partition_key = '42' AND partition_seq = 3`, wrongHash)

	raises := &chainRaises{}
	check := raises.check(t)
	one, two := &flakySink{name: "one"}, &flakySink{name: "two"}
	exporter := func() SecurityExporter {
		return SecurityExporter{
			Sink: Fanout{one, two}, DeadLetters: DeadLetterRecorder{DB: pool},
			chain: &chainChecker{db: pool, stream: StreamSecurityAudit, src: securityAuditChainSource, check: check, logger: slog.New(slog.NewTextHandler(io.Discard, nil))},
		}
	}
	newRelay := func() *securityaudit.Relay {
		relay, err := securityaudit.NewRelay(pool, securityaudit.RelayConfig{
			BacklogAlertThreshold: 100, Exporter: exporter(), BatchSize: 2,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		return relay
	}
	// Instance A: sink two is down, so the batches are checked (and the break
	// recorded) but stay pending.
	two.setDown(true)
	if _, err := newRelay().Drain(ctx); err == nil {
		t.Fatal("a pass with a sink down reported success")
	}
	two.setDown(false)
	// Instance B checks the same rows again and delivers them.
	if stats, err := newRelay().Drain(ctx); err != nil || stats.Exported != 5 {
		t.Fatalf("drain: %+v %v", stats, err)
	}
	assertOneRaise(t, pool, raises, StreamSecurityAudit, "42", 3, securitysignal.ReasonChainLinkMismatch)
	assertMarkedFrom(t, two, 3, ChainStatusBrokenSince)
}

// signalLinkKey signs the epoch links of the signal tests.
type signalLinkKey struct{ priv ed25519.PrivateKey }

func newSignalLinkKey() signalLinkKey {
	return signalLinkKey{priv: ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))}
}

func (k signalLinkKey) SignEpochLink(message func(string) []byte) (securitysignal.LinkSignature, error) {
	return securitysignal.LinkSignature{KeyID: "chain-test-key", Bytes: ed25519.Sign(k.priv, message("chain-test-key"))}, nil
}

func (k signalLinkKey) EpochLinkPublicKeys() ([]securitysignal.LinkPublicKey, error) {
	pub, _ := k.priv.Public().(ed25519.PublicKey)
	return []securitysignal.LinkPublicKey{{ID: "chain-test-key", Key: pub}}, nil
}

// unsignedLinks is a signer whose key is missing: links are written
// unsigned.
type unsignedLinks struct{}

func (unsignedLinks) SignEpochLink(func(string) []byte) (securitysignal.LinkSignature, error) {
	return securitysignal.LinkSignature{}, fmt.Errorf("no signing key")
}

// appendEpochs appends three signals in epoch 1 of the project, then
// rotates (link at seq 1 of epoch 2) and appends two more.
func appendEpochs(t *testing.T, pool *pgxpool.Pool, signer securitysignal.LinkSigner, projectID int64) {
	t.Helper()
	ctx := context.Background()
	at := time.Now()
	appendAt := func(now time.Time) securitysignal.Row {
		appender := securitysignal.NewAppenderWith(securitysignal.AppenderConfig{Now: func() time.Time { return now }, Signer: signer})
		var row securitysignal.Row
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			row, err = appender.Append(ctx, tx, securitysignal.Entry{
				EventID: uuid.NewString(), Time: time.Now().UTC(), ProjectID: testProject(projectID),
				Actor: securitysignal.Actor{Type: "system", ID: "elitea-main", Role: "subject"},
				Signal: securitysignal.Signal{
					Type: "access.authz_denied", TaxonomyVersion: securitysignal.TaxonomyVersion, Category: "access",
					Severity: securitysignal.SeverityLow, Disposition: securitysignal.DispositionRejected,
				},
			})
			return err
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
		return row
	}
	first := appendAt(at)
	appendAt(at)
	appendAt(at)
	boundary := securitysignal.EpochBoundary(securitysignal.PartitionFor(testProject(projectID)), first.RecordedAt)
	if row := appendAt(boundary); row.Epoch != 2 || row.PartitionSeq != 2 {
		t.Fatalf("the rotation put the signal at %d/%d", row.Epoch, row.PartitionSeq)
	}
	appendAt(boundary)
}

func signalsRelay(t *testing.T, pool *pgxpool.Pool, check ChainCheck, sinks ...Sink) *AuditEventsRelay {
	t.Helper()
	on := true
	relay, err := NewSignalsRelay(pool, AuditEventsConfig{
		Sinks: sinks, FromBeginning: true, BatchSize: 2, Chain: check, SignalsVariable: &on,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	return relay
}

// signalStatuses lists "seq:status" of each delivered signal in delivery
// order (the envelope carries no epoch).
func signalStatuses(sink *flakySink) []string {
	sink.mu.Lock()
	defer sink.mu.Unlock()
	out := make([]string, 0, len(sink.chains))
	for _, c := range sink.chains {
		out = append(out, strconv.FormatInt(c.Sequence, 10)+":"+c.Status)
	}
	return out
}

func TestChainBreakSignalLedgerRaisesOnceAndMarksTheRest(t *testing.T) {
	pool := newExportPool(t)
	appendSignals(t, pool, 7, 5)
	partition := securitysignal.PartitionFor(testProject(7))
	asReplica(t, pool, `UPDATE elitea_runtime.security_signals SET prev_hash = $1 WHERE partition = $2 AND epoch = 1 AND partition_seq = 3`, wrongHash, partition)
	raises := &chainRaises{}
	check := raises.check(t)
	one, two := &flakySink{name: "one"}, &flakySink{name: "two"}
	twoInstances(t, func() *AuditEventsRelay { return signalsRelay(t, pool, check, one, two) }, one, two, 5)
	assertOneRaise(t, pool, raises, StreamSecuritySignals, partition, 3, securitysignal.ReasonChainLinkMismatch)
	assertMarkedFrom(t, one, 3, ChainStatusBrokenSince)
	assertMarkedFrom(t, two, 3, ChainStatusBrokenSince)
}

func TestChainBreakSignalEpochLinks(t *testing.T) {
	key := newSignalLinkKey()
	cases := []struct {
		name   string
		signer securitysignal.LinkSigner
		keys   securitysignal.LinkKeySource
		plant  func(t *testing.T, pool *pgxpool.Pool, partition string)
		// want is the delivered "seq:status" in order: epoch 1 seq 1..3,
		// then epoch 2 seq 2..3 (the link row is never exported).
		want   []string
		broken int
	}{
		{
			name: "signed link, key held: intact", signer: key, keys: key,
			want: []string{"1:", "2:", "3:", "2:", "3:"},
		},
		{
			name: "signed link, no key held: unverifiable", signer: key,
			want: []string{"1:", "2:", "3:", "2:unverifiable_since=2", "3:unverifiable_since=2"},
		},
		{
			name: "unsigned link: unverifiable", signer: unsignedLinks{}, keys: key,
			want: []string{"1:", "2:", "3:", "2:unverifiable_since=2", "3:unverifiable_since=2"},
		},
		{
			name: "unsigned link, previous epoch's head does not match: broken", signer: unsignedLinks{}, keys: key,
			plant: func(t *testing.T, pool *pgxpool.Pool, partition string) {
				asReplica(t, pool, `UPDATE elitea_runtime.security_signals SET hash = $1 WHERE partition = $2 AND epoch = 1 AND partition_seq = 3`, wrongHash, partition)
			},
			want:   []string{"1:", "2:", "3:", "2:broken_since=2", "3:broken_since=2"},
			broken: 1,
		},
		{
			name: "signed link with a forged signature: broken", signer: key, keys: newSignalLinkKeyOther(),
			want:   []string{"1:", "2:", "3:", "2:broken_since=2", "3:broken_since=2"},
			broken: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pool := newExportPool(t)
			appendEpochs(t, pool, tc.signer, 9)
			partition := securitysignal.PartitionFor(testProject(9))
			if tc.plant != nil {
				tc.plant(t, pool, partition)
			}
			raises := &chainRaises{}
			check := raises.check(t)
			check.Keys = tc.keys
			one := &flakySink{name: "one"}
			drainIgnoring(t, signalsRelay(t, pool, check, one), one, 5)
			if got := signalStatuses(one); strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("delivered %v, want %v", got, tc.want)
			}
			if len(raises.all()) != tc.broken {
				t.Fatalf("%d raises, want %d: %+v", len(raises.all()), tc.broken, raises.all())
			}
			if tc.broken == 1 && raises.all()[0].Reason != securitysignal.ReasonChainEpochLink {
				t.Fatalf("reason %q", raises.all()[0].Reason)
			}
		})
	}
}

// newSignalLinkKeyOther holds a public key under the signing key's id that
// does not match it: every signature fails.
type otherLinkKey struct{ signalLinkKey }

func newSignalLinkKeyOther() securitysignal.LinkKeySource {
	return otherLinkKey{signalLinkKey{priv: ed25519.NewKeyFromSeed(bytes.Repeat([]byte{8}, ed25519.SeedSize))}}
}

// Retention deletes the oldest admin_audit rows as a prefix and records the
// last deleted link's hash as the prune anchor: the first surviving row
// checks against that anchor, so a pruned prefix is neither a break nor
// unverifiable. A row whose predecessor is below the anchor cannot be
// checked: it is marked unverifiable, on its own, and raises nothing.
func TestChainBreakAdminAuditPruneAnchor(t *testing.T) {
	pool := newPreSwitchExportPool(t)
	ctx := context.Background()
	ids := insertAudit(t, pool, 6, 0)
	pruneThrough := func(auditID int64, anchorSeq int64) {
		t.Helper()
		var hash []byte
		if err := pool.QueryRow(ctx, `SELECT hash FROM elitea_runtime.audit_events_chain WHERE audit_id = $1`, auditID).Scan(&hash); err != nil {
			t.Fatal(err)
		}
		asReplica(t, pool, `DELETE FROM elitea_runtime.audit_events_chain WHERE partition_key = '0' AND partition_seq <= $1`, chainSeqOf(t, pool, auditID))
		asReplica(t, pool, `UPDATE elitea_runtime.audit_events_chain_heads SET pruned_seq = $1, pruned_hash = $2 WHERE partition_key = '0'`, anchorSeq, hash)
	}
	// The anchor at ids[1]: the row after it verifies against pruned_hash.
	firstKept := chainSeqOf(t, pool, ids[2])
	pruneThrough(ids[1], firstKept-1)
	raises := &chainRaises{}
	one := &flakySink{name: "one"}
	relay := newRelay(t, pool, one, func(c *AuditEventsConfig) { c.FromBeginning, c.BatchSize, c.Chain = true, 10, raises.check(t) })
	drainIgnoring(t, relay, one, 6)
	if len(raises.all()) != 0 {
		t.Fatalf("a pruned prefix read as a break: %+v", raises.all())
	}
	assertUnmarked(t, one)

	// An anchor past a row's predecessor (the predecessor is gone, below
	// the anchor): that row is unverifiable, the ones after it link to it.
	more := insertAudit(t, pool, 3, 0)
	gone := chainSeqOf(t, pool, more[0])
	asReplica(t, pool, `DELETE FROM elitea_runtime.audit_events_chain WHERE partition_key = '0' AND partition_seq = $1`, gone)
	asReplica(t, pool, `UPDATE elitea_runtime.audit_events_chain_heads SET pruned_seq = $1 WHERE partition_key = '0'`, gone+1)
	drainIgnoring(t, relay, one, 9)
	statuses := one.statuses()
	if got := statuses[gone+1]; got != ChainStatusUnverifiableSince+strconv.FormatInt(gone+1, 10) {
		t.Fatalf("the row above the anchor carries %q (all %v)", got, statuses)
	}
	if got := statuses[gone+2]; got != "" {
		t.Fatalf("the row after it carries %q", got)
	}
	if len(raises.all()) != 0 || chainStateRows(t, pool, StreamAdminAudit, "broken") != 0 {
		t.Fatalf("an unverifiable position raised: %+v", raises.all())
	}
}

// A break recorded while its signal could not be stored (no ingester, or
// the ingester refused it) is raised by a later batch, exactly once.
func TestChainBreakPendingSignalIsRaisedLater(t *testing.T) {
	for name, first := range map[string]ChainCheck{
		"no ingester": {},
		"ingester refuses": {Signal: func(context.Context, pgx.Tx, securitysignal.ChainBreak) error {
			return errors.New("signal key missing")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			pool := newPreSwitchExportPool(t)
			ids := insertAudit(t, pool, 4, 0)
			planted := chainSeqOf(t, pool, ids[2])
			asReplica(t, pool, `UPDATE elitea_runtime.audit_events_chain SET prev_hash = $1 WHERE audit_id = $2`, wrongHash, ids[2])

			one := &flakySink{name: "one"}
			a := newRelay(t, pool, one, func(c *AuditEventsConfig) { c.FromBeginning, c.BatchSize, c.Chain = true, 10, first })
			drainIgnoring(t, a, one, 4)
			a.Close()
			assertMarkedFrom(t, one, planted, ChainStatusBrokenSince)
			if n := len(signaltest.SignalsOf(t, pool, securitysignal.TypeChainBroken)); n != 0 {
				t.Fatalf("%d signals stored by a refusing ingester", n)
			}
			if raised := signalRaised(t, pool); raised {
				t.Fatal("the break reads raised with no signal stored")
			}

			// The next batch, with a working ingester, raises it once.
			raises := &chainRaises{}
			check := raises.check(t)
			insertAudit(t, pool, 1, 0)
			b := newRelay(t, pool, one, func(c *AuditEventsConfig) { c.Chain = check })
			drainIgnoring(t, b, one, 5)
			insertAudit(t, pool, 1, 0)
			drainIgnoring(t, b, one, 6)
			assertOneRaise(t, pool, raises, StreamAdminAudit, "0", planted, securitysignal.ReasonChainLinkMismatch)
			if !signalRaised(t, pool) {
				t.Fatal("the raised break still reads pending")
			}
		})
	}
}

func signalRaised(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	var raised bool
	if err := pool.QueryRow(context.Background(),
		`SELECT signal_raised FROM elitea_runtime.audit_export_chain_state WHERE status = 'broken'`).Scan(&raised); err != nil {
		t.Fatal(err)
	}
	return raised
}
