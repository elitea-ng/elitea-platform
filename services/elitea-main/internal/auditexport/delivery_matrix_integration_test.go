package auditexport

// Delivery proof for every sink type (ADR-0058 E4.18, issue 2667; the
// "Delivery" and "Operability" lines of the ADR's Verification section).
// One table of sinks, one row for each type, format, framing, auth mode and
// HEC ack mode of the registry (sink_types.go), each a real sink in front
// of a receiver of exporttest (or the in-process syslog receiver), run
// through the pipeline every sink runs through, with the four relays of
// production: the audit trail, run steps, the security audit outbox and the
// security signal ledger. Against a real PostgreSQL (ELITEA_TEST_DATABASE_URL).
//
//   - Kill and restore: events of all four sources, the receiver stopped in
//     the middle while the sources keep producing, then restored. The set
//     received equals the set produced (by event_id, duplicates allowed),
//     and delivery_seq has no gap.
//   - A malformed event (the receiver answers 400) at each webhook-family
//     sink: dead-lettered alone after the bound, its neighbours delivered,
//     and its delivery_seq the one value the receiver never sees.
//   - A refused credential at each sink: nothing is dead-lettered and
//     nothing is lost; the sink pauses (E4.16) and resumes on rotation.
//   - The registry: a type, format, framing, auth mode or ack mode with no
//     row fails.
//
// A new sink type is one more row. The syslog rows run against the
// in-process RFC 5425 receiver here; TestSyslogNGDeliveryMatrix runs the
// same kill-and-restore against the real syslog-ng of the
// audit-export-syslog job.

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
)

// matrixSink is the name of every row's sink (each row has its own
// database).
const matrixSink = "matrix"

// matrixRow is one sink of the matrix: what the registry calls it, and how
// to build it in front of its receiver.
type matrixRow struct {
	name     string
	typ      string
	format   string
	framing  string
	authMode string
	// ack is the splunk_hec ack mode; "" for the other formats.
	ack string
	// webhookFamily rows dead-letter a content refusal (HTTP 400).
	webhookFamily bool
	build         func(t *testing.T) *matrixTarget
}

// matrixTarget is a built row: the raw sink, its receiver's switches and
// what the receiver holds.
type matrixTarget struct {
	sink Sink
	// stop and restart kill and restore the receiver; the sink's
	// configured target does not change.
	stop, restart func()
	// refuse makes the receiver refuse the sink's credential (on) or the
	// sink present the one it accepts (off).
	refuse func(on bool)
	// refuseContent makes the receiver answer 400 to any batch holding the
	// event; nil on a row that is not of the webhook family.
	refuseContent func(eventID string)
	// received lists every event the receiver recorded, duplicates
	// included.
	received func() []matrixDelivery
	// external is a receiver in another process (the CI syslog-ng).
	external bool
}

// matrixDelivery is one event as the receiver recorded it.
type matrixDelivery struct {
	eventID string
	seq     int64
}

// deliveryMatrix is every row. A new sink type, format, framing, auth
// mode or ack mode adds a row (TestDeliveryMatrixCoversTheSinkRegistry).
func deliveryMatrix() []matrixRow {
	hmacRow := func(framing string) matrixRow {
		return matrixRow{name: "webhook_elitea_" + framing, typ: SinkTypeWebhook, format: FormatElitea, framing: framing,
			authMode: AuthModeHMAC, webhookFamily: true, build: func(t *testing.T) *matrixTarget { return hmacWebhookTarget(t, FormatElitea, framing) }}
	}
	return []matrixRow{
		{name: "otlp", typ: SinkTypeOTLP, format: FormatElitea, framing: FramingEnvelope, authMode: AuthModeHeaders, build: otlpTarget},
		hmacRow(FramingEnvelope),
		hmacRow(FramingJSONArray),
		hmacRow(FramingNDJSON),
		{name: "webhook_ocsf", typ: SinkTypeWebhook, format: FormatOCSF, framing: FramingJSONArray, authMode: AuthModeHMAC,
			webhookFamily: true, build: func(t *testing.T) *matrixTarget { return hmacWebhookTarget(t, FormatOCSF, FramingJSONArray) }},
		{name: "webhook_splunk_hec_ack_required", typ: SinkTypeWebhook, format: FormatSplunkHEC, framing: FramingEnvelope,
			authMode: AuthModeHECToken, ack: AckRequired, webhookFamily: true,
			build: func(t *testing.T) *matrixTarget { return hecTarget(t, AckRequired) }},
		{name: "webhook_splunk_hec_ack_off", typ: SinkTypeWebhook, format: FormatSplunkHEC, framing: FramingEnvelope,
			authMode: AuthModeHECToken, ack: AckOff, webhookFamily: true,
			build: func(t *testing.T) *matrixTarget { return hecTarget(t, AckOff) }},
		{name: "webhook_static_header", typ: SinkTypeWebhook, format: FormatElitea, framing: FramingEnvelope,
			authMode: AuthModeStaticHeader, webhookFamily: true,
			build: func(t *testing.T) *matrixTarget { return staticHeaderTarget(t, false) }},
		{name: "webhook_static_header_hmac", typ: SinkTypeWebhook, format: FormatElitea, framing: FramingEnvelope,
			authMode: AuthModeStaticHeaderHMAC, webhookFamily: true,
			build: func(t *testing.T) *matrixTarget { return staticHeaderTarget(t, true) }},
		{name: "webhook_oauth2_client_credentials", typ: SinkTypeWebhook, format: FormatElitea, framing: FramingJSONArray,
			authMode: AuthModeOAuth2, webhookFamily: true, build: oauth2Target},
		{name: "syslog_cef", typ: SinkTypeSyslog, format: FormatCEF, framing: FramingOctetCounting, authMode: AuthModeTLS,
			build: func(t *testing.T) *matrixTarget { return syslogTarget(t, FormatCEF) }},
		{name: "syslog_json", typ: SinkTypeSyslog, format: FormatJSON, framing: FramingOctetCounting, authMode: AuthModeTLS,
			build: func(t *testing.T) *matrixTarget { return syslogTarget(t, FormatJSON) }},
	}
}

// matrixHarness is one row against its own database: the four relays of
// production over one sink, with the pause harness's clock, health and
// dead letters (E4.16).
type matrixHarness struct {
	*pauseHarness
	target   *matrixTarget
	relays   []*AuditEventsRelay
	security *securityaudit.Relay
	// steps is the last run step seq written.
	steps int
}

func newMatrixHarness(t *testing.T, row matrixRow) *matrixHarness {
	t.Helper()
	h := &matrixHarness{pauseHarness: newPauseHarness(t)}
	h.target = row.build(t)
	sink := h.wrap(namedSink{Sink: h.target.sink, name: matrixSink}, DefaultSinkMaxBackoff)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	on := true
	cfg := AuditEventsConfig{Sinks: []Sink{sink}, BatchSize: 50, FromBeginning: true, Logger: logger,
		CheckpointInterval: -1, SignalsVariable: &on}
	for _, build := range []func(DB, AuditEventsConfig) (*AuditEventsRelay, error){NewAuditEventsRelay, NewRunStepsRelay, NewSignalsRelay} {
		relay, err := build(h.pool, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(relay.Close)
		h.relays = append(h.relays, relay)
	}
	security, err := securityaudit.NewRelay(h.pool, securityaudit.RelayConfig{
		BacklogAlertThreshold: 1000, BatchSize: 50, Logger: logger,
		Exporter: SecurityExporter{Sink: sink, DeadLetters: h.dead, Logger: logger,
			delivery: &securityDelivery{db: h.pool, timeout: 5 * time.Second, logger: logger}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.security = security
	h.pass() // the sink record and the positions
	return h
}

// pass runs one pass of every relay; a failing receiver makes them report
// errors, which the assertions read from the receiver and the tables.
func (h *matrixHarness) pass() {
	ctx := context.Background()
	for _, relay := range h.relays {
		_, _ = relay.Drain(ctx)
	}
	_, _ = h.security.Drain(ctx)
}

// produce writes n events of each of the four sources, each committed and
// readable by the relays when it returns.
func (h *matrixHarness) produce(t *testing.T, n int) {
	t.Helper()
	insertAudit(t, h.pool, n, 0)
	for range n {
		h.steps++
		if _, err := h.pool.Exec(context.Background(), insertChainedRunStepSQL, "run-matrix", h.steps,
			stepHash("run-matrix", h.steps-1), stepHash("run-matrix", h.steps)); err != nil {
			t.Fatal(err)
		}
	}
	awaitExportable(t, h.pool)
	appendSecurityEvents(t, h.pool, 42, n)
	appendSignals(t, h.pool, 7, n)
}

// produced is every event the four sources hold, by event_id: what the
// sink must receive (the pause signal of E4.16 is a ledger row too).
func (h *matrixHarness) produced(t *testing.T) []string {
	t.Helper()
	ctx := context.Background()
	var out []string
	collect := func(sql string, scan func(pgx.CollectableRow) (string, error)) {
		rows, err := h.pool.Query(ctx, sql)
		if err != nil {
			t.Fatal(err)
		}
		ids, err := pgx.CollectRows(rows, scan)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, ids...)
	}
	collect(`SELECT id FROM centry.audit_events`, func(r pgx.CollectableRow) (string, error) {
		var id int64
		if err := r.Scan(&id); err != nil {
			return "", err
		}
		return AuditEventID(id), nil
	})
	collect(`SELECT run_id, step_id::text FROM elitea_runtime.run_steps`, func(r pgx.CollectableRow) (string, error) {
		var run, step string
		if err := r.Scan(&run, &step); err != nil {
			return "", err
		}
		return RunStepEventID(run, step), nil
	})
	collect(`SELECT event->>'id' FROM elitea_runtime.security_audit_outbox`, pgx.RowTo[string])
	collect(`SELECT event_id::text FROM elitea_runtime.security_signals WHERE signal_type <> '`+epochLinkType+`'`, pgx.RowTo[string])
	return out
}

// passUntil runs passes, moving the injected clock to the back-off's cap
// between them, until done holds; it fails after maxMatrixPasses.
func (h *matrixHarness) passUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	start := time.Now()
	deadline := start.Add(externalSettle)
	passes := 0
	for i := 0; i < maxMatrixPasses || (h.target.external && time.Now().Before(deadline)); i++ {
		passes++
		h.pass()
		if done() {
			return
		}
		h.clock.Add(DefaultSinkMaxBackoff)
		if h.target.external {
			// A receiver in another process records what it read later
			// than the write returns.
			time.Sleep(100 * time.Millisecond)
		}
	}
	received := h.target.received()
	got := map[string]bool{}
	for _, d := range received {
		got[d.eventID] = true
	}
	var missing []string
	for _, id := range h.produced(t) {
		if !got[id] {
			missing = append(missing, id)
		}
	}
	t.Fatalf("%s: not reached after %d passes in %s; the receiver has %d distinct events (%d with duplicates), %d produced are missing (%v)",
		what, passes, time.Since(start).Round(time.Millisecond), len(got), len(received), len(missing), missing)
}

// maxMatrixPasses bounds a wait: a pass is synchronous, and the back-off
// is on the injected clock, so a healthy row needs two or three.
const maxMatrixPasses = 12

// externalSettle bounds the wait for a receiver in another process
// (syslog-ng) to record what it was sent.
const externalSettle = 30 * time.Second

// deliveredAll reports whether the receiver holds every produced event
// but the skipped ones.
func (h *matrixHarness) deliveredAll(t *testing.T, skip map[string]bool) func() bool {
	return func() bool {
		got := map[string]bool{}
		for _, d := range h.target.received() {
			got[d.eventID] = true
		}
		for _, id := range h.produced(t) {
			if !skip[id] && !got[id] {
				return false
			}
		}
		return true
	}
}

// deadLetterSeqs are the dead letters of the sink: event_id -> the
// delivery_seq of the envelope stored with it.
func (h *matrixHarness) deadLetterSeqs(t *testing.T) map[string]int64 {
	t.Helper()
	rows, err := h.pool.Query(context.Background(), `
SELECT event_id, (event->>'delivery_seq')::bigint FROM elitea_runtime.audit_export_dead_letters WHERE sink = $1`, matrixSink)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var seq *int64
		if err := rows.Scan(&id, &seq); err != nil {
			t.Fatal(err)
		}
		if seq == nil {
			t.Fatalf("the dead letter of %s holds no delivery_seq", id)
		}
		out[id] = *seq
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// counter is the sink's delivery_seq counter: the highest value handed out.
func (h *matrixHarness) counter(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := h.pool.QueryRow(context.Background(),
		`SELECT delivery_seq_next FROM elitea_runtime.audit_export_sinks WHERE name = $1`, matrixSink).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// assertMatrixDelivery checks the receiver against the sources: every
// produced event arrived but the dead letters, nothing else arrived, each
// event carries one delivery_seq whatever its duplicates, and the values
// received with the dead letters' are 1..N without a gap, N the counter.
func assertMatrixDelivery(t *testing.T, h *matrixHarness, dead map[string]int64) {
	t.Helper()
	produced := h.produced(t)
	want := map[string]bool{}
	for _, id := range produced {
		want[id] = true
	}
	seqOf := map[string]int64{}
	dups := 0
	for _, d := range h.target.received() {
		if !want[d.eventID] {
			t.Errorf("the receiver holds %q, which no source produced", d.eventID)
			continue
		}
		if d.seq <= 0 {
			t.Errorf("event %s arrived without a delivery_seq", d.eventID)
			continue
		}
		if prev, seen := seqOf[d.eventID]; seen {
			dups++
			if prev != d.seq {
				t.Errorf("event %s arrived with delivery_seq %d and %d", d.eventID, prev, d.seq)
			}
		}
		seqOf[d.eventID] = d.seq
	}
	for _, id := range produced {
		_, got := seqOf[id]
		if _, isDead := dead[id]; isDead {
			if got {
				t.Errorf("the dead-lettered event %s reached the receiver", id)
			}
			continue
		}
		if !got {
			t.Errorf("event %s was produced and never arrived", id)
		}
	}
	var seqs []int64
	for _, s := range seqOf {
		seqs = append(seqs, s)
	}
	for _, s := range dead {
		seqs = append(seqs, s)
	}
	slices.Sort(seqs)
	for i, s := range seqs {
		if s != int64(i+1) {
			t.Fatalf("delivery_seq values (received and dead-lettered) %v are not 1..%d without a gap", seqs, len(seqs))
		}
	}
	if n := h.counter(t); n != int64(len(seqs)) || len(seqs) != len(produced) {
		t.Fatalf("the counter is %d, %d values were seen, %d events produced; want all equal", n, len(seqs), len(produced))
	}
	t.Logf("%d events, %d duplicates, %d dead letters", len(produced), dups, len(dead))
}

// The syslog rows against the real syslog-ng of the audit-export-syslog
// job: the container is stopped in the middle of the stream and started
// again, and the records it parsed hold every event, with the documented
// duplicates of the replay window. The receiver is shared by every test of
// the run (and its records file by every run of the job), and each test
// database numbers its rows from 1, so the sink writes an APP-NAME of its
// own and only its records are counted.
func TestSyslogNGDeliveryMatrix(t *testing.T) {
	r := requireSyslogNG(t)
	if r.container == "" {
		if os.Getenv("ELITEA_REQUIRE_SYSLOG_TEST") == "1" {
			t.Fatal("ELITEA_TEST_SYSLOG_CONTAINER is not set")
		}
		t.Skip("no syslog-ng container to stop and start")
	}
	if os.Getenv("ELITEA_REQUIRE_SYSLOG_TEST") == "1" && testpg.DSN(os.Getenv(databaseURLEnv)) == "" {
		// The rows drive the real relays: without a database they would
		// skip, and the job's required flag must not read that as a pass.
		t.Fatalf("ELITEA_REQUIRE_SYSLOG_TEST is set and %s is not: the syslog-ng delivery matrix needs PostgreSQL", databaseURLEnv)
	}
	for _, format := range []string{FormatCEF, FormatJSON} {
		t.Run(format, func(t *testing.T) {
			row := matrixRow{name: "syslog_ng_" + format, typ: SinkTypeSyslog, format: format,
				framing: FramingOctetCounting, authMode: AuthModeTLS,
				build: func(t *testing.T) *matrixTarget { return syslogNGTarget(t, r, format) }}
			h := newMatrixHarness(t, row)
			h.produce(t, 2)
			h.passUntil(t, "the first events", h.deliveredAll(t, nil))
			killAndRestore(t, h)
		})
	}
}

// For each sink type and format, a receiver killed in the middle of a
// stream from the four sources and restored loses no event, and
// delivery_seq has no gap. A failure while the receiver is down is an
// outage: nothing is dead-lettered and the sink does not pause.
func TestDeliveryMatrixKillAndRestoreLosesNothing(t *testing.T) {
	for _, row := range deliveryMatrix() {
		t.Run(row.name, func(t *testing.T) {
			h := newMatrixHarness(t, row)
			h.produce(t, 2)
			h.passUntil(t, "the first events", h.deliveredAll(t, nil))

			killAndRestore(t, h)
		})
	}
}

// killAndRestore stops the row's receiver in the middle of the stream,
// keeps producing, restores it, and checks that nothing is lost.
func killAndRestore(t *testing.T, h *matrixHarness) {
	t.Helper()
	// The stream is in flight: these events are written and not yet sent
	// when the receiver goes down.
	h.produce(t, 1)
	before := len(h.target.received())
	h.target.stop()
	h.produce(t, 2)
	for range 3 {
		h.pass()
		h.clock.Add(DefaultSinkMaxBackoff)
	}
	if n := len(h.target.received()); n != before {
		t.Fatalf("the stopped receiver recorded %d more events: it was not down", n-before)
	}
	if got := h.healthOf(t, matrixSink); got.health != SinkHealthOK || h.signalCount(matrixSink) != 0 {
		t.Fatalf("a receiver that is down paused the sink: %+v, %d signals", got, h.signalCount(matrixSink))
	}
	h.target.restart()
	h.produce(t, 2)
	h.passUntil(t, "every event after the restore", h.deliveredAll(t, nil))
	if n := h.deadLetters(t, matrixSink); n != 0 {
		t.Fatalf("%d dead letters after an outage, want 0", n)
	}
	assertMatrixDelivery(t, h, nil)
}

// At each webhook-family sink, an event the receiver refuses as malformed
// (HTTP 400) is dead-lettered alone after the bound; its neighbours, in
// the same batch, are delivered; its delivery_seq is the one value the
// receiver never sees, and the sink does not pause.
func TestDeliveryMatrixMalformedEventIsDeadLetteredAlone(t *testing.T) {
	for _, row := range deliveryMatrix() {
		if !row.webhookFamily {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			h := newMatrixHarness(t, row)
			ids := insertAudit(t, h.pool, 3, 0)
			bad := AuditEventID(ids[1])
			h.target.refuseContent(bad)
			h.produce(t, 1)
			for range DefaultMaxPermanentAttempts + 1 {
				h.pass()
				h.clock.Add(DefaultSinkMaxBackoff)
			}
			h.passUntil(t, "the neighbours", h.deliveredAll(t, map[string]bool{bad: true}))
			dead := h.deadLetterSeqs(t)
			if len(dead) != 1 {
				t.Fatalf("dead letters %v, want only %s", dead, bad)
			}
			if _, ok := dead[bad]; !ok {
				t.Fatalf("dead letters %v, want %s", dead, bad)
			}
			if got := h.healthOf(t, matrixSink); got.health != SinkHealthOK || h.signalCount(matrixSink) != 0 {
				t.Fatalf("a content refusal paused the sink: %+v", got)
			}
			assertMatrixDelivery(t, h, dead)
		})
	}
}

// At each sink, a refused credential (HTTP 401; for syslog, a receiver
// that refuses the client certificate) loses nothing and dead-letters
// nothing, as E4.16 has it: the sink pauses with one signal, its events
// wait, and once the credential is rotated every event arrives and the
// sink is ok again.
func TestDeliveryMatrixRefusedCredentialLosesNothing(t *testing.T) {
	for _, row := range deliveryMatrix() {
		t.Run(row.name, func(t *testing.T) {
			h := newMatrixHarness(t, row)
			h.produce(t, 1)
			h.passUntil(t, "the first events", h.deliveredAll(t, nil))

			h.target.refuse(true)
			h.produce(t, 2)
			for range 4 {
				h.pass()
				h.clock.Add(DefaultSinkMaxBackoff)
			}
			got := h.healthOf(t, matrixSink)
			if got.health != SinkHealthPaused || got.reason == nil || *got.reason != "credential_refused" {
				t.Fatalf("health = %+v, want paused for credential_refused", got)
			}
			if n := h.signalCount(matrixSink); n != 1 {
				t.Fatalf("%d pause signals, want 1", n)
			}
			if n := h.deadLetters(t, matrixSink); n != 0 {
				t.Fatalf("%d dead letters for a refused credential, want 0", n)
			}

			h.target.refuse(false)
			h.produce(t, 1)
			h.passUntil(t, "every event after the rotation", h.deliveredAll(t, nil))
			if got := h.healthOf(t, matrixSink); got.health != SinkHealthOK {
				t.Fatalf("health after the rotation = %+v, want ok", got)
			}
			if n := h.deadLetters(t, matrixSink); n != 0 {
				t.Fatalf("%d dead letters, want 0", n)
			}
			assertMatrixDelivery(t, h, nil)
		})
	}
}

// matrixDefinition is the registry definition a row claims, with the
// options and secret file names an operator sink of it needs.
func (r matrixRow) definition() SinkDefinition {
	def := SinkDefinition{Name: matrixSink, Type: r.typ, Format: r.format, Framing: r.framing, AuthMode: r.authMode,
		Options: map[string]any{}}
	switch r.typ {
	case SinkTypeOTLP:
		def.Target = "https://collector.siem.example"
	case SinkTypeSyslog:
		def.Target = "syslog+tls://syslog.siem.example:6514"
	default:
		def.Target = "https://siem.example/in"
	}
	if r.ack != "" {
		def.Target = "https://splunk.siem.example:8088/services/collector/event"
		def.Options[OptionAck] = r.ack
		def.Options[OptionHECTokenFile] = "splunk-hec.token"
	}
	switch r.authMode {
	case AuthModeHMAC:
		def.Options[OptionKeysFile] = "keys.json"
	case AuthModeStaticHeader:
		def.Options[OptionHeadersFile] = "headers.json"
	case AuthModeStaticHeaderHMAC:
		def.Options[OptionHeadersFile], def.Options[OptionKeysFile] = "headers.json", "keys.json"
	case AuthModeOAuth2:
		def.Options[OptionOAuth2TokenURL] = "https://login.siem.example/token"
		def.Options[OptionOAuth2ClientID] = testOAuthClientID
		def.Options[OptionOAuth2ClientAuth] = OAuth2ClientSecret
		def.Options[OptionOAuth2SecretFile] = "client.secret"
	}
	return def
}

// Every row is a definition the registry accepts, with the format,
// framing and auth mode it claims; and every sink type, format, framing,
// auth mode and HEC ack mode of the registry (sinkTypes, sinkFormats) has a
// row. A type or a mode added to sink_types.go without a row fails here.
func TestDeliveryMatrixCoversTheSinkRegistry(t *testing.T) {
	rows := deliveryMatrix()
	names := map[string]bool{}
	for _, row := range rows {
		if names[row.name] {
			t.Errorf("row %s is in the matrix twice", row.name)
		}
		names[row.name] = true
		def := row.definition()
		if err := checkDefinition(&def); err != nil {
			t.Errorf("row %s is not a definition the registry accepts: %v", row.name, err)
			continue
		}
		if def.Format != row.format || def.Framing != row.framing || def.AuthMode != row.authMode {
			t.Errorf("row %s claims %s/%s/%s, the registry reads %s/%s/%s", row.name,
				row.format, row.framing, row.authMode, def.Format, def.Framing, def.AuthMode)
		}
		if row.webhookFamily != (row.typ == SinkTypeWebhook) {
			t.Errorf("row %s: webhookFamily %v for type %s", row.name, row.webhookFamily, row.typ)
		}
	}
	if len(sinkTypes) == 0 || len(sinkFormats) == 0 {
		t.Fatal("the registry lists no sink type or format: the coverage check would see nothing")
	}
	if gaps := matrixGaps(rows, sinkTypes, sinkFormats); len(gaps) > 0 {
		t.Fatalf("the delivery matrix has no row for %s: add one to deliveryMatrix", strings.Join(gaps, ", "))
	}
}

// The HEC ack modes the matrix covers are exactly the ones the validator
// accepts: required and off. A third mode added to hecOptions is accepted
// by it and fails here until the matrix and hecAckCandidates name it.
func TestDeliveryMatrixHECAckModesAreTheValidators(t *testing.T) {
	if got := hecAckModes(); !slices.Equal(got, []string{AckRequired, AckOff}) {
		t.Fatalf("the HEC validator accepts ack modes %v; the matrix covers required and off: add a row for each new one", got)
	}
	// Every constant of options.ack is a candidate.
	for _, v := range []string{AckRequired, AckOff} {
		if !slices.Contains(hecAckCandidates, v) {
			t.Fatalf("ack mode %s is not a candidate", v)
		}
	}
}

// The check names what a registry holds and the matrix does not: a new
// type, a new format, a new framing or auth mode of a type.
func TestDeliveryMatrixGapsNameWhatHasNoRow(t *testing.T) {
	rows := deliveryMatrix()
	registry := maps.Clone(sinkTypes)
	registry["probe"] = sinkTypeSpec{formats: []string{FormatJSON}, framings: []string{FramingNDJSON}, authModes: []string{AuthModeTLS}}
	webhook := registry[SinkTypeWebhook]
	webhook.authModes = append(slices.Clone(webhook.authModes), "probe_mode")
	registry[SinkTypeWebhook] = webhook
	got := matrixGaps(rows, registry, append(slices.Clone(sinkFormats), "probe_format"))
	for _, want := range []string{"type:probe", "type-format:probe/json", "type-auth:webhook/probe_mode", "format:probe_format"} {
		if !slices.Contains(got, want) {
			t.Errorf("gaps %v do not name %s", got, want)
		}
	}
	if gaps := matrixGaps(rows[1:], sinkTypes, sinkFormats); !slices.Contains(gaps, "type:"+SinkTypeOTLP) {
		t.Errorf("a matrix without its otlp row reports gaps %v", gaps)
	}
}

// matrixGaps lists every entry of the registry with no row: types, each
// type's formats, framings and auth modes, the formats, and the HEC ack
// modes.
func matrixGaps(rows []matrixRow, registry map[string]sinkTypeSpec, formats []string) []string {
	seen := map[string]bool{}
	for _, row := range rows {
		for _, key := range []string{"type:" + row.typ, "format:" + row.format, "type-format:" + row.typ + "/" + row.format,
			"type-framing:" + row.typ + "/" + row.framing, "type-auth:" + row.typ + "/" + row.authMode} {
			seen[key] = true
		}
		if row.ack != "" {
			seen["ack:"+row.ack] = true
		}
	}
	var missing []string
	need := func(key string) {
		if !seen[key] {
			missing = append(missing, key)
		}
	}
	types := slices.Sorted(maps.Keys(registry))
	for _, typ := range types {
		spec := registry[typ]
		need("type:" + typ)
		for _, format := range spec.formats {
			need("type-format:" + typ + "/" + format)
		}
		for _, framing := range spec.framings {
			need("type-framing:" + typ + "/" + framing)
		}
		for _, mode := range spec.authModes {
			need("type-auth:" + typ + "/" + mode)
		}
	}
	for _, format := range formats {
		need("format:" + format)
	}
	for _, ack := range hecAckModes() {
		need("ack:" + ack)
	}
	return missing
}

// hecAckModes are the ack values the HEC option validator (hecOptions)
// accepts, out of every value a later mode could plausibly take: the
// constants, and the candidates below. A new mode that the validator
// accepts is therefore a mode the matrix must cover (TestDeliveryMatrixHECAckModesAreTheValidators
// fails when one is accepted and is not listed here).
func hecAckModes() []string {
	var out []string
	for _, v := range hecAckCandidates {
		if _, err := hecOptions(map[string]any{OptionAck: v}); err == nil {
			out = append(out, v)
		}
	}
	return out
}

// hecAckCandidates are the values hecAckModes tries.
var hecAckCandidates = []string{AckRequired, AckOff, "on", "optional", "poll", "polling", "auto", "best_effort",
	"indexer", "none", "true", "false", "enabled", "disabled", "async", "sync"}
