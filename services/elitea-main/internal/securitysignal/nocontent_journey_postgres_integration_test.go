package securitysignal_test

// The no-content proof (ADR-0058 section 6 and decision 7, story E0.12,
// issue 2339).
//
// A signal carries identifiers, enumerations, digests and counts, never a
// prompt, a tool result or a secret. The journey plants three markers (a
// prompt, a tool result and a fake provider key, random per run), runs
//
//   - every producer registered in signaltest (producers.go) with the
//     markers in every input it sees,
//   - every registry type through direct ingest with the markers in every
//     free string field of the input (TestNoContentInputFieldsAreClassified
//     forces a decision for each new field),
//   - the hostile-string leg: CEF and syslog metacharacters, NUL, ESC, line
//     breaks and an over-long value as a host name and an account
//     identifier,
//
// exports the ledger to the OTLP and the signed webhook receivers of E0.19
// through the real sinks and the signal relay, and searches, as bytes and in
// the raw, JSON-escaped, URL-escaped, core and prefix forms of each marker:
// every row of every security_signal* table (row_to_json), every message of
// the NATS streams the registered producers write, and every body both
// receivers recorded. Any hit fails with the place named. Each receiver must
// have recorded at least one event of every producer and every registry
// type, so an empty export never passes. A deliberately leaking producer,
// registered only in TestNoContentJourneyFindsALeak, shows the search names
// the places it leaked to.
//
// Runs in the Go shard job (Postgres and the secured NATS fixture); the
// producer paths outside elitea-main are in that job's filter
// (scripts/ci/check-signal-producer-paths.mjs).

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

// directLeg and hostileLeg name the two legs that are not producers.
const (
	directLeg  = "direct-ingest"
	hostileLeg = "hostile-strings"
	// directProject owns the project-scoped direct-ingest signals.
	directProject = 9
)

var journeyHookKey = exporttest.SigningKey{ID: "nc-1", Secret: []byte("no-content-journey-webhook-secret-01"), Created: time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)}

// journey is one run's database, NATS server, receivers and relay.
type journey struct {
	t     *testing.T
	ctx   context.Context
	pool  *pgxpool.Pool
	nats  *natstest.Server
	otlp  *exporttest.OTLPReceiver
	hook  *exporttest.WebhookReceiver
	relay *auditexport.AuditEventsRelay
	env   signaltest.Env
	// captured are the messages producers wrote to their streams, read
	// through Main's consumer before the drain took them (PeekStream).
	captured map[string]map[uint64][]byte
	// legOf names the producer or leg that stored each event id, so a hit
	// names its producer.
	legOf map[string]string
}

func newJourney(t *testing.T, markers signaltest.Markers) *journey {
	t.Helper()
	pool := securitysignal.LedgerPoolForTest(t)
	j := &journey{t: t, ctx: context.Background(), pool: pool}
	j.nats = natstest.Start(t)
	j.nats.Bootstrap(t, nil)

	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	j.otlp = exporttest.NewOTLPReceiver(t)
	j.hook = exporttest.NewWebhookReceiver(t, journeyHookKey)
	exporter, err := observability.NewLogsExporter(j.ctx, observability.LogsConfig{
		ServiceName: "elitea-main-nocontent", Endpoint: j.otlp.URL(), Protocol: observability.LogsProtocolHTTP,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = exporter.Shutdown(context.Background()) })
	otlpSink, err := auditexport.NewOTLPSink(exporter)
	if err != nil {
		t.Fatal(err)
	}
	hookSink, err := auditexport.NewWebhookSink(auditexport.WebhookConfig{
		URL: j.hook.URL(),
		Keys: func() ([]auditexport.SigningKey, error) {
			return []auditexport.SigningKey{{ID: journeyHookKey.ID, Secret: journeyHookKey.Secret, Created: journeyHookKey.Created}}, nil
		},
		Client: &http.Client{Timeout: 10 * time.Second}, BatchSize: 100, MaxAttempts: 3,
		Sleep: func(context.Context, time.Duration) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	pipeline := auditexport.PipelineConfig{Metrics: auditexport.NewMetrics(), Logger: discard}
	on := true
	j.relay, err = auditexport.NewSignalsRelay(pool, auditexport.AuditEventsConfig{
		Sinks:     []auditexport.Sink{auditexport.Wrap(otlpSink, pipeline), auditexport.Wrap(hookSink, pipeline)},
		BatchSize: 500, Logger: discard, SignalsVariable: &on,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(j.relay.Close)
	// The first pass gives each sink its start position; every partition
	// the journey writes afterwards is new and delivered from its first row.
	if _, err := j.relay.Drain(j.ctx); err != nil {
		t.Fatalf("first relay pass: %v", err)
	}
	// The journey proves every registry type, so both sinks receive every
	// severity and the opt-in types: a sink created after shared 0378 gets
	// the default filter (minimum low, no rate_limited or resource_kill,
	// ADR-0058 E4.1b), which would leave those types unchecked.
	if _, err := pool.Exec(j.ctx, `
UPDATE elitea_runtime.audit_export_sinks
   SET min_severity = 'info', filter_types = $1::text[]
 WHERE name IN ('otlp', 'webhook') AND origin = 'operator'`, auditexport.OptInSignalTypes); err != nil {
		t.Fatalf("open the journey sinks' filter: %v", err)
	}

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	j.env = signaltest.Env{
		DB:           pool,
		Ingester:     securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: securitysignal.KeysForTest(), Logger: discard}),
		Markers:      markers,
		Dial:         func(identity string) (*nats.Conn, error) { return j.dial(identity) },
		GatewayKey:   priv,
		GatewayKeyID: "gw-nc",
		Capture: func(stream string, messages map[uint64][]byte) {
			if j.captured == nil {
				j.captured = map[string]map[uint64][]byte{}
			}
			if j.captured[stream] == nil {
				j.captured[stream] = map[uint64][]byte{}
			}
			maps.Copy(j.captured[stream], messages)
		},
	}
	return j
}

func (j *journey) dial(identity string) (*nats.Conn, error) {
	m := j.nats.Material(identity)
	nc, err := nats.Connect(j.nats.URL(),
		nats.CustomInboxPrefix(natsconn.InboxPrefix(identity)),
		nats.Secure(natsconn.BaseTLSConfig()),
		nats.ClientTLSConfig(m.ClientCertificate, m.RootCAs),
		nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}),
	)
	if err != nil {
		return nil, fmt.Errorf("dial as %s: %w", identity, err)
	}
	j.t.Cleanup(nc.Close)
	return nc, nil
}

// trigger runs one producer and requires that it stored a signal.
func (j *journey) trigger(p signaltest.Producer) []string {
	j.t.Helper()
	ctx, cancel := context.WithTimeout(j.ctx, 2*time.Minute)
	defer cancel()
	ids, err := p.Trigger(ctx, j.env)
	if err != nil {
		j.t.Fatalf("producer %s: %v\nNATS log:\n%s", p.Name, err, j.nats.Log())
	}
	if len(ids) == 0 {
		j.t.Fatalf("producer %s stored no signal: the journey would prove nothing for it", p.Name)
	}
	return ids
}

// export runs the relay until it has nothing left and every wanted event
// reached both receivers.
func (j *journey) export(want map[string][]string) {
	j.t.Helper()
	if j.legOf == nil {
		j.legOf = map[string]string{}
	}
	for leg, ids := range want {
		for _, id := range ids {
			j.legOf[id] = leg
		}
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		for range 50 {
			n, err := j.relay.Drain(j.ctx)
			if err != nil {
				j.t.Fatalf("relay pass: %v", err)
			}
			if n == 0 {
				break
			}
		}
		missing := j.missing(want)
		if len(missing) == 0 {
			return
		}
		if time.Now().After(deadline) {
			j.t.Fatalf("a receiver recorded no event of: %s", strings.Join(missing, "; "))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// missing names, per producer, the receiver that holds none of its events
// (and, for the direct-ingest leg, every event: one per registry type).
func (j *journey) missing(want map[string][]string) []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(want)) {
		for receiver, got := range map[string]map[string]int{"otlp": j.otlp.Received(), "webhook": j.hook.Received()} {
			n := 0
			for _, id := range want[name] {
				if got[id] > 0 {
					n++
				}
			}
			all := name == directLeg || name == hostileLeg
			if n == 0 || (all && n < len(want[name])) {
				out = append(out, fmt.Sprintf("%s on %s (%d of %d)", name, receiver, n, len(want[name])))
			}
		}
	}
	return out
}

// search looks for every needle in every place a signal can land.
func (j *journey) search(needles []signaltest.Needle, streams []string) []signaltest.Hit {
	j.t.Helper()
	var hits []signaltest.Hit

	tables := j.signalTables()
	for _, table := range tables {
		rows, err := j.pool.Query(j.ctx, j.dumpSQL(table))
		if err != nil {
			j.t.Fatalf("dump %s: %v", table, err)
		}
		dumps, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			j.t.Fatalf("dump %s: %v", table, err)
		}
		for n, row := range dumps {
			hits = append(hits, signaltest.Search(fmt.Sprintf("ledger table elitea_runtime.%s row %d%s", table, n+1, j.describeRow(row)), []byte(row), needles)...)
		}
	}

	for _, stream := range streams {
		for seq, data := range j.streamMessages(stream) {
			hits = append(hits, signaltest.Search(fmt.Sprintf("nats stream %s message %d", stream, seq), data, needles)...)
		}
	}

	for n, body := range j.otlp.AllBodies() {
		hits = append(hits, signaltest.Search(fmt.Sprintf("receiver otlp request %d", n+1), body, needles)...)
	}
	for n, e := range j.otlp.AllEvents(j.t) {
		attrs, _ := json.Marshal(e.Attributes)
		what := j.describeEnvelope(e.EventID, []byte(e.Body))
		hits = append(hits, signaltest.Search(fmt.Sprintf("receiver otlp record %d %s body", n+1, what), []byte(e.Body), needles)...)
		hits = append(hits, signaltest.Search(fmt.Sprintf("receiver otlp record %d %s attributes", n+1, what), attrs, needles)...)
	}
	for n, body := range j.hook.AllBodies() {
		hits = append(hits, signaltest.Search(fmt.Sprintf("receiver webhook request %d", n+1), body, needles)...)
		var batch struct {
			Events []json.RawMessage `json:"events"`
		}
		if err := json.Unmarshal(body, &batch); err != nil {
			continue // the request-level search above still covers it
		}
		for k, e := range batch.Events {
			hits = append(hits, signaltest.Search(fmt.Sprintf("receiver webhook request %d event %d %s", n+1, k+1, j.describeEnvelope("", e)), e, needles)...)
		}
	}
	return hits
}

// describeEnvelope names a received event for a failure message: its event
// id, source, signal type and the producer or leg that stored it.
func (j *journey) describeEnvelope(eventID string, body []byte) string {
	var e struct {
		EventID string `json:"event_id"`
		Source  string `json:"source"`
		Signal  struct {
			Type string `json:"type"`
		} `json:"signal"`
	}
	_ = json.Unmarshal(body, &e)
	if eventID == "" {
		eventID = e.EventID
	}
	leg := j.legOf[eventID]
	if leg == "" {
		leg = "unknown producer"
	}
	return fmt.Sprintf("(event %s, source %s, signal_type %s, from %s)", eventID, e.Source, e.Signal.Type, leg)
}

// describeRow names a ledger family row for a failure message: its signal
// type and the producer or leg, when the row has them.
func (j *journey) describeRow(row string) string {
	var r struct {
		EventID    string `json:"event_id"`
		SignalType string `json:"signal_type"`
	}
	// The row's JSON comes first; escaped bytea text may follow it.
	if err := json.NewDecoder(strings.NewReader(row)).Decode(&r); err != nil || (r.EventID == "" && r.SignalType == "") {
		return ""
	}
	leg := j.legOf[r.EventID]
	if leg == "" {
		leg = "unknown producer"
	}
	return fmt.Sprintf(" (event %s, signal_type %s, from %s)", r.EventID, r.SignalType, leg)
}

// dumpSQL dumps every row of a signal family table as JSON, with each
// bytea column (the chained canonical form among them) appended as escaped
// text: row_to_json writes bytea as hex, which would hide a marker from a
// byte search.
func (j *journey) dumpSQL(table string) string {
	j.t.Helper()
	rows, err := j.pool.Query(j.ctx, `
SELECT column_name::text FROM information_schema.columns
 WHERE table_schema = 'elitea_runtime' AND table_name = $1 AND data_type = 'bytea'
 ORDER BY ordinal_position`, table)
	if err != nil {
		j.t.Fatalf("columns of %s: %v", table, err)
	}
	cols, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		j.t.Fatalf("columns of %s: %v", table, err)
	}
	sel := `row_to_json(t)::text`
	for _, c := range cols {
		sel += ` || ' ' || COALESCE(encode(t.` + pgx.Identifier{c}.Sanitize() + `, 'escape'), '')`
	}
	return `SELECT ` + sel + ` FROM elitea_runtime.` + pgx.Identifier{table}.Sanitize() + ` AS t`
}

// signalTables are every table of the signal family: the ledger, its
// heads, subjects, windows, references, rule counters, reviews and any
// later security_signal* table.
func (j *journey) signalTables() []string {
	j.t.Helper()
	rows, err := j.pool.Query(j.ctx, `
SELECT table_name::text FROM information_schema.tables
 WHERE table_schema = 'elitea_runtime' AND table_type = 'BASE TABLE' AND table_name LIKE 'security\_signal%'
 ORDER BY 1`)
	if err != nil {
		j.t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		j.t.Fatal(err)
	}
	for _, need := range []string{"security_signals", "security_signal_windows", "security_signal_references"} {
		if !slices.Contains(tables, need) {
			j.t.Fatalf("the signal family has no table %s (found %v): the search would miss it", need, tables)
		}
	}
	return tables
}

// streamMessages are the messages of a stream that the producers wrote,
// as captured through Main's consumer before anything consumed them: the
// secured fixture grants no identity a read of a gateway stream by
// sequence. A registered producer that writes the stream but captured
// nothing fails here.
func (j *journey) streamMessages(stream string) map[uint64][]byte {
	j.t.Helper()
	out := j.captured[stream]
	if len(out) == 0 {
		j.t.Fatalf("stream %s: no message captured; a producer that writes it must PeekStream what it wrote", stream)
	}
	return out
}

func failOnHits(t *testing.T, hits []signaltest.Hit) {
	t.Helper()
	for _, h := range hits {
		t.Errorf("content leaked: %s", h)
	}
}

// TestNoContentJourney is the proof: no marker in the ledger family, the
// producers' NATS streams or either receiver, for every registered
// producer and every registry type; hostile strings dropped or escaped,
// and no forged field.
func TestNoContentJourney(t *testing.T) {
	markers := signaltest.NewMarkers()
	j := newJourney(t, markers)

	want := map[string][]string{}
	var streams []string
	for _, p := range signaltest.Producers() {
		want[p.Name] = j.trigger(p)
		streams = append(streams, p.Streams...)
	}
	want[directLeg] = directIngest(t, j, markers)
	hostile := hostileIngest(t, j)
	want[hostileLeg] = hostile.ids()
	j.export(want)

	failOnHits(t, j.search(markers.Needles(), slices.Compact(slices.Sorted(slices.Values(streams)))))
	hostile.check(t, j)
}

// TestNoContentJourneyFindsALeak is the negative control: a producer that
// copies the prompt into a field the ledger keeps verbatim and publishes
// the secret on the gateway stream is found, with each place named. It is
// registered only here, never in signaltest.
func TestNoContentJourneyFindsALeak(t *testing.T) {
	markers := signaltest.NewMarkers()
	j := newJourney(t, markers)
	leaky := signaltest.Producer{
		Name:    "leaking-fake",
		Streams: []string{natsconn.SecuritySignalStream},
		Trigger: func(ctx context.Context, env signaltest.Env) ([]string, error) {
			in := securitysignal.Input{
				EventID: uuid.NewString(), Time: time.Now().UTC(),
				Actor:       securitysignal.InputActor{Type: "system", ID: "elitea-main", Role: "subject"},
				Type:        "platform.sink_changed",
				Disposition: securitysignal.DispositionObserved,
				// A run id field holds the prompt: the leak to find.
				ExecutionID: env.Markers.Prompt,
			}
			var ids []string
			if err := pgx.BeginFunc(ctx, env.DB, func(tx pgx.Tx) error {
				row, err := env.Ingester.Ingest(ctx, tx, in)
				ids = append(ids, row.EventID)
				return err
			}); err != nil {
				return nil, err
			}
			nc, err := env.Dial(natsconn.IdentityGateway)
			if err != nil {
				return nil, err
			}
			js, err := jetstream.New(nc)
			if err != nil {
				return nil, err
			}
			if _, err := js.Publish(ctx, natsconn.SecuritySignalSubjectPrefix+"content_secret",
				[]byte(`{"note":"`+env.Markers.Secret+`"}`)); err != nil {
				return nil, err
			}
			written, err := signaltest.PeekStream(ctx, env, natsconn.SecuritySignalStream)
			if err != nil {
				return nil, err
			}
			env.Capture(natsconn.SecuritySignalStream, written)
			return ids, nil
		},
	}
	j.export(map[string][]string{leaky.Name: j.trigger(leaky)})

	hits := j.search(markers.Needles(), leaky.Streams)
	for _, place := range []string{
		"ledger table elitea_runtime.security_signals row",
		"nats stream " + natsconn.SecuritySignalStream,
		"receiver otlp",
		"receiver webhook",
	} {
		if !slices.ContainsFunc(hits, func(h signaltest.Hit) bool { return strings.HasPrefix(h.Place, place) }) {
			t.Errorf("the search did not name %q; hits: %v", place, hits)
		}
	}
	// The envelope's JSON escapes the marker's <, & and >: only the
	// escaped and core forms find it in a receiver body.
	if !slices.ContainsFunc(hits, func(h signaltest.Hit) bool {
		return strings.HasPrefix(h.Place, "receiver webhook") && h.Marker == "prompt" && h.Form == "json"
	}) {
		t.Errorf("the JSON-escaped form of the prompt was not found in a webhook body; hits: %v", hits)
	}
}

// inputFields classifies every exported field of the ingest input and the
// structs it holds: planted (the direct-ingest leg puts marker text in it),
// exempt (a closed set, a shape-checked identifier, or a value only Main's
// own code sets; the reason is the value) or not a string. A new field
// fails TestNoContentInputFieldsAreClassified until it is classified here
// and, when it can hold caller text, planted in directInput.
var inputFields = map[string]map[string]string{
	"Input": {
		"EventID": "exempt: a uuid, shape-checked", "Time": "not a string", "ProjectID": "not a string",
		"SpansProjects": "not a string", "Actor": "struct", "Target": "struct", "TargetUserID": "not a string",
		"ExecutionID":    "exempt: the run id from Main's run records; dropped when it holds a credential (the negative control proves a copy of content into it is found)",
		"ConversationID": "exempt: a uuid, shape-checked", "TraceID": "planted", "Attribution": "exempt: closed set",
		"Type": "exempt: the registry", "Disposition": "exempt: closed set", "AttributeValue": "planted (open sets; never stored)",
		"Severity": "exempt: closed set", "Detector": "exempt: the registered detectors; any other refuses the signal",
		"Provenance": "struct", "Locator": "struct", "Labels": "planted", "Origin": "exempt: closed set",
		"Evidence": "struct", "AccountIdentifier": "planted", "AccountIsTarget": "not a string",
		"ClientKey": "exempt: the trusted-proxy client address (plain text, at most 64 bytes); dropped when it holds a credential",
		"Summary":   "exempt: set by the window sweeper from stored rows", "API": "planted", "SourceService": "planted",
		"NoticeReference": "exempt: 32 hex characters, shape-checked",
	},
	"InputActor": {"Type": "exempt: closed set", "UserID": "not a string", "ID": "exempt: a system or agent reference, validated; dropped when it holds a credential", "Role": "exempt: closed set"},
	"Target":     {"Type": "planted", "ID": "planted", "ReleaseID": "planted"},
	"InputProvenance": {
		"Kind": "exempt: closed set", "Toolkit": "planted", "MCPServer": "planted", "DocumentID": "planted", "URLHost": "planted",
		"SourceRecordID": "planted", "AuthorUserID": "not a string", "SelfSupplied": "not a string", "Digest": "exempt: a keyed digest, shape-checked",
		"Content": "planted (digested, never stored)", "Claimed": "not a string",
	},
	"InputEvidence": {"Digest": "exempt: a keyed digest, shape-checked", "Content": "planted (digested, never stored)", "Ref": "planted"},
	"SignalLocator": {"StepRef": "planted", "PartIndex": "not a string", "ByteStart": "not a string", "ByteEnd": "not a string"},
}

func TestNoContentInputFieldsAreClassified(t *testing.T) {
	for _, v := range []any{securitysignal.Input{}, securitysignal.InputActor{}, securitysignal.Target{},
		securitysignal.InputProvenance{}, securitysignal.InputEvidence{}, securitysignal.SignalLocator{}} {
		typ := reflect.TypeOf(v)
		known := inputFields[typ.Name()]
		if known == nil {
			t.Fatalf("no classification for %s", typ.Name())
		}
		for i := range typ.NumField() {
			f := typ.Field(i)
			if !f.IsExported() {
				continue
			}
			if _, ok := known[f.Name]; !ok {
				t.Errorf("%s.%s is new: classify it in inputFields and, if it can hold caller text, plant the markers in it (directInput)", typ.Name(), f.Name)
			}
		}
	}
}

// directInput is one signal of the type with the markers in every planted
// field. Each type gets its own client key, so no two direct signals share
// a coalescing window.
func directInput(t securitysignal.Type, n int, m signaltest.Markers) securitysignal.Input {
	attr := ""
	if a := t.Attribute; a != nil {
		attr = m.PromptText()
		if len(a.Values) > 0 {
			attr = a.Values[0]
		}
	}
	content := []byte(strings.Join(m.Texts(), "\n") + "\n" + m.Secret)
	return securitysignal.Input{
		EventID: uuid.NewString(), Time: time.Now().UTC(), ProjectID: objectids.ProjectIDFromTestNumber(uint64(directProject)),
		Actor:       securitysignal.InputActor{Type: "unknown", Role: "subject"},
		Target:      &securitysignal.Target{Type: m.PromptText(), ID: m.ToolResultText(), ReleaseID: m.SecretText()},
		ExecutionID: fmt.Sprintf("exec-nocontent-%d", n),
		TraceID:     m.PromptText(),
		Type:        t.Name, Disposition: t.Dispositions[0], AttributeValue: attr,
		Provenance: &securitysignal.InputProvenance{
			Kind: "tool_result", Toolkit: m.PromptText(), MCPServer: m.ToolResultText(), DocumentID: m.SecretText(),
			URLHost: m.PromptText(), SourceRecordID: m.ToolResultText(), Content: content,
		},
		Locator:  &securitysignal.SignalLocator{StepRef: m.PromptText()},
		Labels:   m.Texts(),
		Evidence: &securitysignal.InputEvidence{Content: content, Ref: m.ToolResultText()},
		// A pasted key in a sign-in form: ingest resolves it to no account
		// and drops it.
		AccountIdentifier: m.Secret,
		API:               m.PromptText(),
		SourceService:     m.ToolResultText(),
		ClientKey:         fmt.Sprintf("10.%d.%d.%d", 20+n/65536, (n/256)%256, n%256),
	}
}

// directIngest stores one signal of every registry type and returns their
// event ids; a type the ingester refused or folded fails the test.
func directIngest(t *testing.T, j *journey, m signaltest.Markers) []string {
	t.Helper()
	var ids []string
	types := securitysignal.Builtin().Types()
	slices.SortFunc(types, func(a, b securitysignal.Type) int { return strings.Compare(a.Name, b.Name) })
	for n, typ := range types {
		if typ.Name == "platform.sink_test" {
			// Never stored: it is the event of "Send test event", sent to
			// one sink and never written to the ledger. Its refusal is
			// asserted instead.
			in := directInput(typ, n, m)
			err := pgx.BeginFunc(j.ctx, j.pool, func(tx pgx.Tx) error {
				_, err := j.env.Ingester.Ingest(j.ctx, tx, in)
				return err
			})
			if err == nil {
				t.Errorf("direct ingest of %s stored it; the type is never stored", typ.Name)
			}
			continue
		}
		in := directInput(typ, n, m)
		err := pgx.BeginFunc(j.ctx, j.pool, func(tx pgx.Tx) error {
			_, out, err := j.env.Ingester.IngestWithOutcome(j.ctx, tx, in)
			if err == nil && out.Coalesced {
				err = errors.New("folded into another signal's window")
			}
			return err
		})
		if err != nil {
			t.Errorf("direct ingest of %s: %v", typ.Name, err)
			continue
		}
		ids = append(ids, in.EventID)
	}
	if len(ids) == 0 {
		t.Fatal("no registry type was stored through direct ingest")
	}
	return ids
}

// hostileValues hold CEF and syslog metacharacters, NUL, ESC, line breaks
// and an over-long value. Each carries a token of its own so a copy is
// found whatever escaping it went through.
func hostileValues() map[string]string {
	token := func() string { return "hostile" + hex.EncodeToString([]byte(uuid.NewString()[:8])) }
	return map[string]string{
		"pipe":      "evil.example.com|cs1=forged " + token(),
		"equals":    "a=b\\c=d " + token(),
		"backslash": `host\name\` + token(),
		"newline":   "host.example.com\r\nCEF:0|Elitea|forged|1|x|x|10|" + token(),
		"nul":       "host\x00" + token() + ".example.com",
		"esc":       "\x1b[31m" + token() + ".example.com",
		"syslog":    "<14>1 2026-12-06T00:00:00Z forged app - - - " + token(),
		"over_long": strings.Repeat("a", 300) + "." + token() + ".com",
	}
}

type hostileRun struct {
	control string
	values  map[string]string // name -> value
	events  map[string]string // name -> event id
}

func (h hostileRun) ids() []string {
	return append([]string{h.control}, slices.Collect(maps.Values(h.events))...)
}

func hostileInput(n int, host, account string) securitysignal.Input {
	return securitysignal.Input{
		EventID: uuid.NewString(), Time: time.Now().UTC(),
		Actor:             securitysignal.InputActor{Type: "unknown", Role: "subject"},
		Type:              "access.authn_failed",
		Disposition:       securitysignal.DispositionRejected,
		Labels:            []string{securitysignal.LabelReason + "bad_credentials"},
		Provenance:        &securitysignal.InputProvenance{Kind: "retrieval", URLHost: host},
		AccountIdentifier: account,
		ClientKey:         fmt.Sprintf("192.0.2.%d", 10+n),
	}
}

// hostileIngest stores a control signal (an ordinary host and login) and,
// for each hostile value, the same signal with the value as the host name
// and the account identifier.
func hostileIngest(t *testing.T, j *journey) hostileRun {
	t.Helper()
	run := hostileRun{values: hostileValues(), events: map[string]string{}}
	store := func(in securitysignal.Input) {
		if err := pgx.BeginFunc(j.ctx, j.pool, func(tx pgx.Tx) error {
			_, err := j.env.Ingester.Ingest(j.ctx, tx, in)
			return err
		}); err != nil {
			t.Fatalf("hostile leg: ingest: %v", err)
		}
	}
	control := hostileInput(0, "docs.example.com", "nobody@example.com")
	store(control)
	run.control = control.EventID
	for n, name := range slices.Sorted(maps.Keys(run.values)) {
		in := hostileInput(n+1, run.values[name], run.values[name])
		store(in)
		run.events[name] = in.EventID
	}
	return run
}

// received is one event as both receivers got it: the webhook envelope and
// the OTLP record.
type received struct {
	envelope map[string]json.RawMessage
	signal   map[string]json.RawMessage
	attrs    map[string]string
}

func (j *journey) receivedEvents(t *testing.T) map[string]received {
	t.Helper()
	out := map[string]received{}
	for _, raw := range j.hook.AllBodies() {
		var batch struct {
			Events []json.RawMessage `json:"events"`
		}
		if err := json.Unmarshal(raw, &batch); err != nil {
			t.Fatalf("a webhook body does not parse: %v", err)
		}
		for _, e := range batch.Events {
			var r received
			if err := json.Unmarshal(e, &r.envelope); err != nil {
				t.Fatalf("a webhook event does not parse: %v", err)
			}
			_ = json.Unmarshal(r.envelope["signal"], &r.signal)
			var id string
			_ = json.Unmarshal(r.envelope["event_id"], &id)
			out[id] = r
		}
	}
	for _, e := range j.otlp.AllEvents(t) {
		r := out[e.EventID]
		r.attrs = e.Attributes
		var body map[string]json.RawMessage
		if err := json.Unmarshal([]byte(e.Body), &body); err != nil {
			t.Fatalf("an OTLP record body of %s does not parse: %v", e.EventID, err)
		}
		out[e.EventID] = r
	}
	return out
}

// check: every hostile event has the control's structure (no extra or
// missing top-level key, the same signal keys apart from the dropped value,
// the same type and severity, the same OTLP attribute names), and no body
// or attribute holds a hostile value or its token.
func (h hostileRun) check(t *testing.T, j *journey) {
	t.Helper()
	got := j.receivedEvents(t)
	control, ok := got[h.control]
	if !ok || control.envelope == nil || control.attrs == nil {
		t.Fatalf("the hostile leg's control event %s did not reach both receivers", h.control)
	}
	var needles []signaltest.Needle
	for name, v := range h.values {
		needles = append(needles, signaltest.Needle{Marker: "hostile " + name, Form: "raw", Bytes: []byte(v)})
		needles = append(needles, signaltest.Needle{Marker: "hostile " + name, Form: "core", Bytes: []byte(v[strings.Index(v, "hostile"):][:23])})
	}
	failOnHits(t, j.search(needles, nil))

	for _, name := range slices.Sorted(maps.Keys(h.events)) {
		e, ok := got[h.events[name]]
		if !ok || e.envelope == nil || e.attrs == nil {
			t.Errorf("hostile %s: the event did not reach both receivers", name)
			continue
		}
		if a, b := slices.Sorted(maps.Keys(e.envelope)), slices.Sorted(maps.Keys(control.envelope)); !slices.Equal(a, b) {
			t.Errorf("hostile %s: top-level keys %v, control %v", name, a, b)
		}
		for _, k := range slices.Sorted(maps.Keys(e.signal)) {
			if _, ok := control.signal[k]; !ok {
				t.Errorf("hostile %s: signal key %q that the control does not have", name, k)
			}
		}
		for _, k := range []string{"type", "severity", "category", "disposition"} {
			if string(e.signal[k]) != string(control.signal[k]) {
				t.Errorf("hostile %s: signal.%s %s, control %s", name, k, e.signal[k], control.signal[k])
			}
		}
		if a, b := slices.Sorted(maps.Keys(e.attrs)), slices.Sorted(maps.Keys(control.attrs)); !slices.Equal(a, b) {
			t.Errorf("hostile %s: OTLP attribute names %v, control %v", name, a, b)
		}
		for _, k := range []string{"elitea.signal.type", "elitea.signal.severity", "elitea.audit.event_type", "elitea.audit.outcome"} {
			if e.attrs[k] != control.attrs[k] {
				t.Errorf("hostile %s: attribute %s %q, control %q", name, k, e.attrs[k], control.attrs[k])
			}
		}
	}
}

func TestMarkerNeedlesCoverEveryForm(t *testing.T) {
	m := signaltest.NewMarkers()
	forms := map[string]bool{}
	for _, n := range m.Needles() {
		forms[n.Marker+"/"+n.Form] = true
	}
	for _, want := range []string{"prompt/raw", "prompt/json", "prompt/url_query", "prompt/core",
		"tool_result/raw", "tool_result/json", "secret/raw", "secret/prefix", "secret/core"} {
		if !forms[want] {
			t.Errorf("no %s needle; got %v", want, forms)
		}
	}
	body, _ := json.Marshal(map[string]string{"x": m.Prompt})
	hits := signaltest.Search("a JSON body", body, m.Needles())
	if !slices.ContainsFunc(hits, func(h signaltest.Hit) bool { return h.Form == "json" }) {
		t.Errorf("the escaped prompt in a JSON body was not found: %v", hits)
	}
	if hits := signaltest.Search("clean", []byte(`{"signal":{"type":"content.secret"}}`), m.Needles()); len(hits) != 0 {
		t.Errorf("hits in a clean body: %v", hits)
	}
}
