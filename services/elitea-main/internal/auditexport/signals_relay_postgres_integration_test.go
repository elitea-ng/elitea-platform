package auditexport

// The security signal stream against a real PostgreSQL and the test SIEM
// receivers of E0.19 (ADR-0058 E0.8a, issue 2335): the OTLP and the signed
// webhook receivers get each signal with the ledger row's chain fields and a
// gap-free delivery_seq, from two chain partitions; a killed and restored
// receiver loses nothing; with the gate off nothing leaves and no signal
// cursor is made; a malformed event is dead-lettered after the bound while
// its neighbours are delivered; partitions are served round robin.

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

var signalTestKey = SigningKey{ID: "sig-1", Secret: []byte("signal-export-secret-signal-export-0"), Created: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}

// ledgerSignal is one appended ledger row as the receivers must see it.
type ledgerSignal struct {
	id      int64
	eventID string
	part    string
	seq     int64
	hash    string
}

// appendSignals appends n signals of the project (0: the platform
// partition) in one transaction, through the ledger's own appender.
func appendSignals(t *testing.T, pool *pgxpool.Pool, projectID int64, n int) []ledgerSignal {
	t.Helper()
	ctx := context.Background()
	appender := securitysignal.NewAppender(nil)
	var out []ledgerSignal
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for range n {
			e := securitysignal.Entry{
				EventID: uuid.NewString(), Time: time.Now().UTC(), ProjectID: testProject(projectID),
				Actor: securitysignal.Actor{Type: "system", ID: "elitea-main", Role: "subject"},
				Signal: securitysignal.Signal{
					Type: "access.authz_denied", TaxonomyVersion: securitysignal.TaxonomyVersion, Category: "access",
					Severity: securitysignal.SeverityLow, Disposition: securitysignal.DispositionRejected,
				},
			}
			if projectID == 0 {
				e.Signal.Type, e.Signal.Category, e.Signal.Disposition = "platform.sink_changed", "platform", securitysignal.DispositionObserved
			}
			row, err := appender.Append(ctx, tx, e)
			if err != nil {
				return err
			}
			out = append(out, ledgerSignal{id: row.ID, eventID: row.EventID, part: row.Partition, seq: row.PartitionSeq, hash: hex.EncodeToString(row.Hash[:])})
		}
		return nil
	}); err != nil {
		t.Fatalf("append signals: %v", err)
	}
	return out
}

// proxy is a stable URL in front of a receiver whose own URL changes on a
// restart: the sinks keep their configured endpoint, as in production.
func proxy(t *testing.T, target func() string) string {
	t.Helper()
	rp := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			u, _ := url.Parse(target())
			r.SetURL(u)
		},
		ErrorLog: nil,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			w.WriteHeader(http.StatusBadGateway)
		},
	}
	srv := httptest.NewServer(rp)
	t.Cleanup(srv.Close)
	return srv.URL
}

type signalHarness struct {
	pool    *pgxpool.Pool
	otlp    *exporttest.OTLPReceiver
	webhook *exporttest.WebhookReceiver
	otlpURL string
	hookURL string
	metrics *Metrics
	sinks   []Sink
	discard *slog.Logger
}

func newSignalHarness(t *testing.T) *signalHarness {
	t.Helper()
	h := &signalHarness{pool: newExportPool(t), discard: slog.New(slog.NewTextHandler(io.Discard, nil)), metrics: NewMetrics()}
	h.otlp = exporttest.NewOTLPReceiver(t)
	h.webhook = exporttest.NewWebhookReceiver(t, exporttest.SigningKey{ID: signalTestKey.ID, Secret: signalTestKey.Secret, Created: signalTestKey.Created})
	h.otlpURL = proxy(t, h.otlp.URL)
	h.hookURL = proxy(t, h.webhook.URL)
	exporter, err := observability.NewLogsExporter(context.Background(), observability.LogsConfig{
		ServiceName: "elitea-main-test", Endpoint: h.otlpURL, Protocol: observability.LogsProtocolHTTP,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = exporter.Shutdown(context.Background()) })
	otlpSink, err := NewOTLPSink(exporter)
	if err != nil {
		t.Fatal(err)
	}
	pipeline := PipelineConfig{Metrics: h.metrics, DeadLetters: DeadLetterRecorder{DB: h.pool}, Logger: h.discard}
	h.sinks = []Sink{
		Wrap(otlpSink, pipeline),
		Wrap(newTestWebhook(t, h.hookURL, fixedKeys(signalTestKey), nil), pipeline),
	}
	return h
}

func (h *signalHarness) relay(t *testing.T, batch int) *AuditEventsRelay {
	t.Helper()
	relay, err := NewSignalsRelay(h.pool, AuditEventsConfig{Sinks: h.sinks, BatchSize: batch, Logger: h.discard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	return relay
}

// receivedEnvelope is what a receiver got for one event.
type receivedEnvelope struct {
	EventID     string `json:"event_id"`
	Source      string `json:"source"`
	DeliverySeq *int64 `json:"delivery_seq"`
	Chain       *Chain `json:"chain"`
	Signal      *struct {
		Type string `json:"type"`
	} `json:"signal"`
}

func decodeEnvelopes(t *testing.T, bodies []string) []receivedEnvelope {
	t.Helper()
	out := make([]receivedEnvelope, 0, len(bodies))
	for _, body := range bodies {
		var e receivedEnvelope
		if err := json.Unmarshal([]byte(body), &e); err != nil {
			t.Fatalf("decode a received envelope: %v", err)
		}
		out = append(out, e)
	}
	return out
}

func (h *signalHarness) otlpEnvelopes(t *testing.T) []receivedEnvelope {
	t.Helper()
	var bodies []string
	for _, e := range h.otlp.AllEvents(t) {
		bodies = append(bodies, e.Body)
	}
	return decodeEnvelopes(t, bodies)
}

func (h *signalHarness) webhookEnvelopes(t *testing.T) []receivedEnvelope {
	t.Helper()
	var bodies []string
	for _, raw := range h.webhook.AllBodies() {
		var batch struct {
			Events []json.RawMessage `json:"events"`
		}
		if err := json.Unmarshal(raw, &batch); err != nil {
			t.Fatalf("decode a webhook batch: %v", err)
		}
		for _, e := range batch.Events {
			bodies = append(bodies, string(e))
		}
	}
	return decodeEnvelopes(t, bodies)
}

// assertReceived checks that the envelopes are exactly the ledger rows,
// each with the row's chain sequence and hash, at least once, and returns
// the delivery_seq values of their first delivery.
func assertReceived(t *testing.T, sink string, got []receivedEnvelope, want []ledgerSignal) []int64 {
	t.Helper()
	byID := map[string]ledgerSignal{}
	for _, w := range want {
		byID[w.eventID] = w
	}
	seen := map[string]bool{}
	var seqs []int64
	for _, e := range got {
		w, ok := byID[e.EventID]
		if !ok {
			t.Errorf("%s received %s, which is not a ledger signal", sink, e.EventID)
			continue
		}
		if e.Source != string(SourceSecuritySignal) || e.Chain == nil || e.Chain.Partition != w.part ||
			e.Chain.Sequence != w.seq || e.Chain.Hash != w.hash {
			t.Errorf("%s: %s chain %+v, ledger %+v", sink, e.EventID, e.Chain, w)
		}
		if e.DeliverySeq == nil {
			t.Errorf("%s: %s has no delivery_seq", sink, e.EventID)
		} else if !seen[e.EventID] {
			seqs = append(seqs, *e.DeliverySeq)
		}
		seen[e.EventID] = true
	}
	for id := range byID {
		if !seen[id] {
			t.Errorf("%s never received ledger signal %s", sink, id)
		}
	}
	return seqs
}

func assertGapFree(t *testing.T, sink string, seqs []int64) {
	t.Helper()
	slices.Sort(seqs)
	for i, v := range seqs {
		if v != int64(i+1) {
			t.Fatalf("%s delivery_seq %v is not 1..%d without a gap", sink, seqs, len(seqs))
		}
	}
}

func TestSignalStreamDeliversTwoPartitionsToBothReceivers(t *testing.T) {
	h := newSignalHarness(t)
	ctx := context.Background()
	relay := h.relay(t, 2)
	// The first pass makes the sink records and the stream's start (0, 0):
	// every partition that appears afterwards is delivered from its start.
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	var want []ledgerSignal
	for i := range 3 {
		want = append(want, appendSignals(t, h.pool, 7, 1)...)
		if i < 2 {
			want = append(want, appendSignals(t, h.pool, 0, 1)...)
		}
	}
	n, err := relay.Drain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2*len(want) {
		t.Fatalf("settled %d events, want %d (two sinks)", n, 2*len(want))
	}
	assertGapFree(t, "otlp", assertReceived(t, "otlp", h.otlpEnvelopes(t), want))
	assertGapFree(t, "webhook", assertReceived(t, "webhook", h.webhookEnvelopes(t), want))
	// The OTLP records carry the signal attributes and severity.
	for _, e := range h.otlp.AllEvents(t) {
		if e.Attributes["elitea.signal.partition"] == "" || e.Attributes["elitea.signal.severity"] == "" {
			t.Fatalf("OTLP record without signal attributes: %v", e.Attributes)
		}
	}
}

func TestSignalStreamLosesNothingWhenTheReceiversAreKilledAndRestored(t *testing.T) {
	h := newSignalHarness(t)
	ctx := context.Background()
	relay := h.relay(t, 3)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	want := append(appendSignals(t, h.pool, 7, 2), appendSignals(t, h.pool, 0, 1)...)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	// Stop reports the listener already closed by the server's Close; the
	// receivers are down either way.
	_ = h.otlp.Stop(t)
	_ = h.webhook.Stop(t)
	want = append(want, appendSignals(t, h.pool, 7, 4)...)
	want = append(want, appendSignals(t, h.pool, 0, 2)...)
	if _, err := relay.Drain(ctx); err == nil {
		t.Fatal("a pass with both receivers down reported no failure")
	}
	h.otlp.Restart(t)
	h.webhook.Restart(t)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	// The receiver set equals the ledger set, on both receivers.
	assertGapFree(t, "otlp", assertReceived(t, "otlp", h.otlpEnvelopes(t), want))
	assertGapFree(t, "webhook", assertReceived(t, "webhook", h.webhookEnvelopes(t), want))
}

// The gate: with ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED false (the
// default) the service starts no signal relay, so no signal leaves on
// either sink and no signal cursor exists; with it true the same service
// exports them.
func TestSignalStreamIsBehindTheExportGate(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(strconv.FormatBool(enabled), func(t *testing.T) {
			h := newSignalHarness(t)
			ctx := context.Background()
			keys := filepath.Join(t.TempDir(), "keys.json")
			raw := fmt.Sprintf(`{"keys":[{"id":%q,"secret":%q,"created":%q}]}`,
				signalTestKey.ID, signalTestKey.Secret, signalTestKey.Created.Format(time.RFC3339))
			if err := os.WriteFile(keys, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			env := map[string]string{
				EnvOTLPEndpoint: h.otlpURL, EnvWebhookURL: h.hookURL, EnvWebhookKeysFile: keys,
				EnvEgressAllowlist: "127.0.0.1",
			}
			env[EnvSecuritySignals] = strconv.FormatBool(enabled)
			cfg, err := ConfigFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
			if err != nil {
				t.Fatal(err)
			}
			if cfg.SecuritySignals != enabled {
				t.Fatalf("gate read as %v", cfg.SecuritySignals)
			}
			svc, err := Build(ctx, cfg, Deps{DB: h.pool, Logger: h.discard})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = svc.Close(context.Background()) })
			relays, err := svc.relays()
			if err != nil {
				t.Fatal(err)
			}
			drain := func() {
				for _, r := range relays {
					if _, err := r.Drain(ctx); err != nil {
						t.Fatal(err)
					}
				}
			}
			drain()
			want := append(appendSignals(t, h.pool, 7, 2), appendSignals(t, h.pool, 0, 1)...)
			drain()
			var cursors int
			if err := h.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_export_cursors WHERE stream = $1`,
				StreamSecuritySignals).Scan(&cursors); err != nil {
				t.Fatal(err)
			}
			signalsOn := func(got []receivedEnvelope) int {
				n := 0
				for _, e := range got {
					if e.Source == string(SourceSecuritySignal) {
						n++
					}
				}
				return n
			}
			if !enabled {
				if cursors != 0 {
					t.Fatalf("%d signal cursor rows with the gate off", cursors)
				}
				if n := signalsOn(h.otlpEnvelopes(t)) + signalsOn(h.webhookEnvelopes(t)); n != 0 {
					t.Fatalf("%d signals left with the gate off", n)
				}
				return
			}
			if cursors == 0 {
				t.Fatal("no signal cursor with the gate on")
			}
			assertReceived(t, "otlp", h.otlpEnvelopes(t), want)
			assertReceived(t, "webhook", h.webhookEnvelopes(t), want)
		})
	}
}

// A malformed event (the receiver answers 400 for it) is dead-lettered
// after DefaultMaxPermanentAttempts, under the security_signal stream, and
// its neighbours are delivered.
func TestSignalStreamDeadLettersAMalformedEventAndDeliversItsNeighbours(t *testing.T) {
	h := newSignalHarness(t)
	ctx := context.Background()
	relay := h.relay(t, 10)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	rows := appendSignals(t, h.pool, 7, 3)
	bad := rows[1]
	h.webhook.Refusals()[bad.eventID] = http.StatusBadRequest
	for range DefaultMaxPermanentAttempts {
		_, _ = relay.Drain(ctx)
	}
	var (
		stream, sink string
		project      *objectids.ProjectID
	)
	if err := h.pool.QueryRow(ctx, `SELECT stream, sink, project_id FROM elitea_runtime.audit_export_dead_letters WHERE source_ref = $1`,
		"security_signal:"+strconv.FormatInt(bad.id, 10)).Scan(&stream, &sink, &project); err != nil {
		t.Fatalf("no dead letter for the refused signal: %v", err)
	}
	if stream != StreamSecuritySignals || sink != "webhook" || project == nil || *project != testProject(7) {
		t.Fatalf("dead letter stream %q sink %q project %v", stream, sink, project)
	}
	if got := h.metrics.DeadLettered("webhook", SourceSecuritySignal); got != 1 {
		t.Fatalf("dead-lettered counter %d", got)
	}
	for _, r := range []ledgerSignal{rows[0], rows[2]} {
		if h.webhook.Delivered(r.eventID) == 0 {
			t.Errorf("neighbour %s not delivered", r.eventID)
		}
	}
	if h.webhook.Delivered(bad.eventID) != 0 {
		t.Error("the refused signal was recorded as delivered")
	}
	// The stream moved past it: a further pass sends nothing new.
	if n, err := relay.Drain(ctx); err != nil || n != 0 {
		t.Fatalf("pass after the dead letter settled %d (%v)", n, err)
	}
}

// orderSink records which partition each send carried, in order.
type orderSink struct {
	mu    sync.Mutex
	sends [][]string
}

func (*orderSink) Name() string { return "otlp" }

func (o *orderSink) Send(_ context.Context, events []Event) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	var parts []string
	for _, e := range events {
		parts = append(parts, e.Chain.Partition)
	}
	o.sends = append(o.sends, parts)
	return nil
}

// A partition with 10 000 unexported rows does not delay a partition with
// one: the relay serves partitions round robin, one batch each per round.
// The partitions are GUID texts of the test numbers 9 and 10: the text of 9
// sorts before that of 10, so without round robin the second would wait for
// all of the first.
func TestSignalPartitionsAreServedRoundRobin(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	sink := &orderSink{}
	relay, err := NewSignalsRelay(pool, AuditEventsConfig{Sinks: []Sink{sink}, BatchSize: 200, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	appendSignals(t, pool, 9, 10000)
	small := appendSignals(t, pool, 10, 1)
	n, err := relay.Drain(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 10001 {
		t.Fatalf("settled %d", n)
	}
	if len(sink.sends) < 2 || len(sink.sends[1]) != 1 || sink.sends[1][0] != small[0].part {
		first := len(sink.sends)
		for i, s := range sink.sends {
			if slices.Contains(s, small[0].part) {
				first = i
				break
			}
		}
		t.Fatalf("the one-row partition went out in send %d of %d, want the second (round robin)", first+1, len(sink.sends))
	}
}

// The positions of a deleted project's partition go with its head, so a
// project id that comes back is exported from its new chain's first row.
func TestSignalPositionsOfADeletedPartitionAreDropped(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	sink := &orderSink{}
	relay, err := NewSignalsRelay(pool, AuditEventsConfig{Sinks: []Sink{sink}, BatchSize: 50, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	appendSignals(t, pool, 9005, 3)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_export_cursors WHERE stream = $1 AND partition_key = $2`,
			StreamSecuritySignals, testPartition(9005)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count() != 1 {
		t.Fatal("no position for partition 9005")
	}
	// The project deletion pass removes the rows and then the head; the
	// guards admit it for a recorded deletion of a project with no row.
	for _, step := range []struct {
		sql string
		arg any
	}{
		{`INSERT INTO centry.project_deletions (project_id, cleanup) VALUES ($1, '{}')`, testProject(9005)},
		{`DELETE FROM elitea_runtime.security_signals WHERE partition = $1`, testPartition(9005)},
		{`DELETE FROM elitea_runtime.security_signal_heads WHERE partition = $1`, testPartition(9005)},
	} {
		if _, err := pool.Exec(ctx, step.sql, step.arg); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if count() != 0 {
		t.Fatal("the deleted partition kept its position")
	}
	again := appendSignals(t, pool, 9005, 2)
	before := len(sink.sends)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sink.sends) != before+1 || len(sink.sends[before]) != len(again) {
		t.Fatalf("the new chain of partition 9005 was not exported from its start: %v", sink.sends[before:])
	}
}
