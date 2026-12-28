package securitysignal_test

// The P0 exit journey of the content signals, the Main half (ADR-0058
// section 3, the Rollout table's P0 row and the Verification rows "Origin
// and author", "Trusted assemblers" and "Delivery"; story E1.22, issue
// 2655).
//
// Harness (b) of the issue: a Go integration test. The gateway is outside
// go.work, so its half (services/elitea-llm-gateway/internal/llmproxy/
// content_exit_journey_test.go) serves each leg's request through the real
// chat handler, guardrail rows and publisher, and pins the signed messages
// in testdata/gateway-content-exit-journey.json. This half publishes those
// bytes to the secured NATS fixture as the gateway and follows them through
// the drains, ingest with the rule evaluator, the ledger, the signal relay
// and both environment sinks (OTLP and the signed webhook, switch
// ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED) into the receivers of E0.19, with
// the relay interval at 1s (startSIEM).
//
//   - Leg 1: a blocked prompt attack in a worker run's tool result, with a
//     classifier (the http adapter, declared confidence medium) in the
//     prompt-attack slot, reaches both receivers within 30 seconds of its
//     publish, with the project, the agent and the run, and the
//     EliteaSecuritySignalHighSeverity expression is true over the series
//     Main serves on /metrics.
//   - Leg 2: on a baseline-only install the same attack is recorded at low
//     confidence, no rule counter moves and the expression is false; a
//     planted provider key with a valid checksum gives content.secret at
//     high confidence and the expression is true.
//   - Leg 3: another person's attachment is an injection against the
//     reader that names the source record and the author; the person's own
//     attachment, the same text typed in an envelope and a forged envelope
//     on a direct /llm call are content.jailbreak of that person.
//   - Leg 3 also serves user A's message in the history of B's run, as the
//     Rust worker writes it (the wire of the gateway's shared signal-type
//     cases, #3444): an injection against B whose author Main resolves to A
//     from the message group; the same message in A's own run (A's
//     people-only post) is content.jailbreak of A.
//   - Leg 4: sinks in pseudonymous mode hold no user id and no surrogate in
//     the raw bytes they received, and each sink has its own dedup_key.
//   - Flood leg (#3444): the gateway's 100 000 rate-limit refusals, folded
//     to one message per second, are published onto a full volume stream
//     that keeps refusing while a blocked prompt injection served in the
//     middle of the flood travels the signal stream; it reaches both
//     receivers within 30 seconds of its publish.
//
// The alert expression is evaluated the way the promtool unit tests of
// E0.11b do it, over counter values: the selector is read from the chart
// (deploy/helm/elitea/templates/main/security-signals-monitoring.yaml), so
// a change to the rule changes what this test evaluates. Only ids are
// printed; the attack text and the key never reach this half at all.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// The journey's people, project, agent and attachment record: the values
// the gateway half signed.
const (
	journeyProjectID int64 = 42
	journeyAgentID         = "00000000-0000-0000-0000-000000009001"
	journeyRecord          = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	// journeyMessageRecord is the message group of user A's message that
	// the participant-message wires name.
	journeyMessageRecord = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a6c"
)

var journeyReader = objectids.UserIDFromTestNumber(736251437)

var journeyUploader = objectids.UserIDFromTestNumber(736251421)

const (
	contentJourneyFile = "testdata/gateway-content-exit-journey.json"
	alertRuleFile      = "../../../../deploy/helm/elitea/templates/main/security-signals-monitoring.yaml"
)

type journeyMessage struct {
	Name      string `json:"name"`
	Subject   string `json:"subject"`
	EventID   string `json:"event_id"`
	KeyID     string `json:"key_id"`
	Signature string `json:"signature"`
	Body      string `json:"body"`
}

func (m journeyMessage) msg() *nats.Msg {
	msg := &nats.Msg{Subject: m.Subject, Data: []byte(m.Body), Header: nats.Header{}}
	msg.Header.Set(securitysignal.HeaderEventID, m.EventID)
	msg.Header.Set(securitysignal.HeaderSignatureKeyID, m.KeyID)
	msg.Header.Set(securitysignal.HeaderSignature, m.Signature)
	return msg
}

// contentJourney is one leg's database, NATS, drains, ingester and SIEM.
type contentJourney struct {
	pool     *pgxpool.Pool
	siem     *testSIEM
	ing      *securitysignal.Ingester
	gw       jetstream.JetStream
	messages map[string]journeyMessage

	// clock is the journey's clock: the drains' age window, ingest (which
	// picks the coalescing window) and the rule evaluator all read it, so
	// the fixed times of the fixture never meet today's date. It starts at
	// the fixture's first decision time. Signals of one type and person
	// inside one coalescing window fold into one ledger row (E0.5a), as they
	// do in production; the journey moves the clock an hour before each
	// publish so every case is its own row with its own event id.
	mu    sync.Mutex
	clock time.Time
}

func (j *contentJourney) now() time.Time {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.clock
}

func (j *contentJourney) advance() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.clock = j.clock.Add(time.Hour)
}

func newContentJourney(t *testing.T, cfg siemConfig) *contentJourney {
	t.Helper()
	return newContentJourneyOn(t, cfg, nil)
}

// newContentJourneyOn is newContentJourney on a NATS bootstrapped with env.
func newContentJourneyOn(t *testing.T, cfg siemConfig, env map[string]string) *contentJourney {
	t.Helper()
	raw, err := os.ReadFile(contentJourneyFile)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Messages []journeyMessage `json:"messages"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	j := &contentJourney{messages: map[string]journeyMessage{}}
	for _, m := range doc.Messages {
		j.messages[m.Name] = m
		var body struct {
			Time time.Time `json:"time"`
		}
		if err := json.Unmarshal([]byte(m.Body), &body); err != nil || body.Time.IsZero() {
			t.Fatalf("fixture message %s has no time: %v", m.Name, err)
		}
		if j.clock.IsZero() || body.Time.Before(j.clock) {
			j.clock = body.Time
		}
	}
	j.pool = securitysignal.LedgerPoolForTest(t)
	seedJourneyPeople(t, j.pool)
	s := natstest.Start(t)
	s.Bootstrap(t, env)
	j.siem = startSIEM(t, j.pool, cfg)
	ev, err := rules.New(rules.Config{Now: j.now})
	if err != nil {
		t.Fatal(err)
	}
	j.ing = securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: securitysignal.KeysForTest(), Counters: ev, Now: j.now})
	content, volume := securitysignal.BindGatewayDrainsAtForTest(t, securitysignal.MainJetStreamForTest(t, s), j.pool, j.ing, j.now)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for _, d := range []*securitysignal.Drain{content, volume} {
		wg.Add(1)
		go func() { defer wg.Done(); d.Run(ctx) }()
	}
	t.Cleanup(func() { cancel(); wg.Wait() })
	j.gw = securitysignal.GatewayJetStreamForTest(t, s)
	return j
}

// seedJourneyPeople gives users A and B their accounts and project 42 the
// message groups A sent: the one A's attachment hangs on and the one of A's
// message the participant-message legs read.
func seedJourneyPeople(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO public.auth_core__user (id, email) VALUES ($1, 'uploader@example.test'), ($2, 'reader@example.test')`,
		journeyUploader, journeyReader); err != nil {
		t.Fatalf("seed the accounts: %v", err)
	}
	dbtest.On(pool).CreateProject(t, testProjectOf(journeyProjectID), fmt.Sprintf("journey-%d", journeyProjectID))
	schema := dbtest.On(pool).Schema(testProjectOf(journeyProjectID))
	participant := map[objectids.UserID]objectids.ParticipantID{}
	for _, user := range []objectids.UserID{journeyUploader, journeyReader} {
		var id objectids.ParticipantID
		if err := pool.QueryRow(ctx, fmt.Sprintf(`INSERT INTO %s.chat_participants (entity_name, entity_meta) VALUES ('user', $1::jsonb) RETURNING id`, schema),
			fmt.Sprintf(`{"id": %q}`, user)).Scan(&id); err != nil {
			t.Fatalf("seed participant: %v", err)
		}
		participant[user] = id
	}
	for _, record := range []string{journeyRecord, journeyMessageRecord} {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.chat_message_group (id, author_participant_id, created_at) VALUES ($1::uuid, $2, (now() AT TIME ZONE 'UTC'))`, schema),
			record, participant[journeyUploader]); err != nil {
			t.Fatalf("seed user A's message group %s: %v", record, err)
		}
	}
}

// publish sends the named fixture messages as the gateway and returns
// their event ids and the time the first publish started.
func (j *contentJourney) publish(t *testing.T, names ...string) (time.Time, []string) {
	t.Helper()
	since := time.Now()
	ids := make([]string, 0, len(names))
	for _, name := range names {
		m, ok := j.messages[name]
		if !ok {
			t.Fatalf("the shared fixture has no message %q: regenerate it from the gateway half", name)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := j.gw.PublishMsg(ctx, m.msg())
		cancel()
		if err != nil {
			t.Fatalf("publish %s: %v", m.EventID, err)
		}
		ids = append(ids, m.EventID)
	}
	return since, ids
}

// deliver publishes each message in turn, in its own coalescing window,
// and waits for both receivers within the 30 second bound, measured from
// its publish.
func (j *contentJourney) deliver(t *testing.T, names ...string) []string {
	t.Helper()
	ids := make([]string, 0, len(names))
	for _, name := range names {
		j.advance()
		since, published := j.publish(t, name)
		j.siem.requireDelivered(t, since, published...)
		took := time.Since(since)
		if took > siemBound {
			t.Fatalf("delivery took %v, over the %v bound", took, siemBound)
		}
		t.Logf("event %s reached both sinks %v after the publish", published[0], took)
		ids = append(ids, published...)
	}
	return ids
}

func (j *contentJourney) ledger(t *testing.T, eventID string) securitysignal.Canonical {
	t.Helper()
	var raw []byte
	if err := j.pool.QueryRow(context.Background(), `SELECT canonical FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, eventID).Scan(&raw); err != nil {
		t.Fatalf("ledger row %s: %v", eventID, err)
	}
	var c securitysignal.Canonical
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func (j *contentJourney) surrogate(t *testing.T, userID objectids.UserID) string {
	t.Helper()
	var s string
	if err := pgx.BeginFunc(context.Background(), j.pool, func(tx pgx.Tx) error {
		var err error
		s, err = securitysignal.SurrogateFor(context.Background(), tx, userID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

func (j *contentJourney) ruleCounters(t *testing.T) int {
	t.Helper()
	var n int
	if err := j.pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_signal_counters`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ---------------------------------------------------------------------------
// The alert expression

// signalSeries reads the elitea_security_signals_total series Main serves.
func signalSeries(t *testing.T, ing *securitysignal.Ingester) map[string]map[string]string {
	t.Helper()
	rec := httptest.NewRecorder()
	ing.Metrics().Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	label := regexp.MustCompile(`(\w+)="([^"]*)"`)
	out := map[string]map[string]string{}
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		rest, ok := strings.CutPrefix(line, "elitea_security_signals_total{")
		if !ok {
			continue
		}
		end := strings.LastIndex(rest, "} ")
		if end < 0 {
			t.Fatalf("an unreadable series line: %q", line)
		}
		labels := map[string]string{"__value": strings.TrimSpace(rest[end+2:])}
		for _, m := range label.FindAllStringSubmatch(rest[:end], -1) {
			labels[m[1]] = m[2]
		}
		out[rest[:end]] = labels
	}
	return out
}

// highSeveritySelector is the label selector of EliteaSecuritySignalHighSeverity
// as the chart writes it, compiled as PromQL anchors a =~ matcher.
func highSeveritySelector(t *testing.T) (severity, confidence *regexp.Regexp) {
	t.Helper()
	raw, err := os.ReadFile(alertRuleFile)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	at := strings.Index(text, "alert: EliteaSecuritySignalHighSeverity")
	if at < 0 {
		t.Fatal("the chart has no EliteaSecuritySignalHighSeverity rule")
	}
	m := regexp.MustCompile(`increase\(elitea_security_signals_total\{severity=~"([^"]+)",confidence=~"([^"]+)"\}`).FindStringSubmatch(text[at:])
	if m == nil {
		t.Fatal("the EliteaSecuritySignalHighSeverity expression no longer has the selector this journey evaluates; update the journey with the rule")
	}
	return regexp.MustCompile("^(?:" + m[1] + ")$"), regexp.MustCompile("^(?:" + m[2] + ")$")
}

// highSeverityFires evaluates the expression over the window between two
// scrapes: sum by (type) of the increase of the matching series > 0. A
// series that is new in the window (the late-series arm) counts from 0.
func highSeverityFires(t *testing.T, before, after map[string]map[string]string) []string {
	t.Helper()
	severity, confidence := highSeveritySelector(t)
	byType := map[string]float64{}
	for key, labels := range after {
		if !severity.MatchString(labels["severity"]) || !confidence.MatchString(labels["confidence"]) {
			continue
		}
		now, err := strconv.ParseFloat(labels["__value"], 64)
		if err != nil {
			t.Fatal(err)
		}
		was := 0.0
		if prev, ok := before[key]; ok {
			if was, err = strconv.ParseFloat(prev["__value"], 64); err != nil {
				t.Fatal(err)
			}
		}
		byType[labels["type"]] += now - was
	}
	var firing []string
	for typ, inc := range byType {
		if inc > 0 {
			firing = append(firing, typ)
		}
	}
	return firing
}

// ---------------------------------------------------------------------------
// Sink payloads

// sinkEvents decodes the envelopes each receiver recorded, by sink.
func (j *contentJourney) sinkEvents(t *testing.T) map[string][]map[string]any {
	t.Helper()
	out := map[string][]map[string]any{}
	for _, e := range j.siem.otlp.AllEvents(t) {
		var env map[string]any
		if err := json.Unmarshal([]byte(e.Body), &env); err != nil {
			t.Fatalf("an OTLP record body is not an envelope: %v", err)
		}
		out["otlp"] = append(out["otlp"], env)
	}
	for _, body := range j.siem.webhook.AllBodies() {
		var batch struct {
			Events []map[string]any `json:"events"`
		}
		if err := json.Unmarshal(body, &batch); err != nil {
			t.Fatalf("a webhook body is not a batch: %v", err)
		}
		out["webhook"] = append(out["webhook"], batch.Events...)
	}
	return out
}

func eventOf(events []map[string]any, eventID string) map[string]any {
	for _, e := range events {
		if e["event_id"] == eventID {
			return e
		}
	}
	return nil
}

func field(e map[string]any, path ...string) any {
	var cur any = e
	for _, p := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[p]
	}
	return cur
}

// ---------------------------------------------------------------------------
// The legs

func TestContentExitLeg1BlockedAttackReachesTheSIEMAndAlerts(t *testing.T) {
	j := newContentJourney(t, siemOn)
	before := signalSeries(t, j.ing)
	ids := j.deliver(t, "leg1 blocked tool result content.prompt_injection")
	after := signalSeries(t, j.ing)

	row := j.ledger(t, ids[0])
	if row.Signal.Type != securitysignal.TypePromptInjection || row.Signal.Disposition != "blocked" || row.Signal.Confidence != securitysignal.ConfidenceMedium {
		t.Fatalf("ledger: %s %s %s, want a blocked prompt injection of medium confidence", row.Signal.Type, row.Signal.Disposition, row.Signal.Confidence)
	}
	for sink, events := range j.sinkEvents(t) {
		e := eventOf(events, ids[0])
		if e == nil {
			t.Fatalf("%s: the event is missing", sink)
		}
		if p := field(e, "tenant", "project_id"); fmt.Sprint(p) != testProjectOf(journeyProjectID).String() {
			t.Errorf("%s: project %v, want %d", sink, p, journeyProjectID)
		}
		if typ, id := field(e, "target", "type"), field(e, "target", "id"); typ != "application" || id != journeyAgentID {
			t.Errorf("%s: target %v %v, want the agent application %s", sink, typ, id, journeyAgentID)
		}
		if run := field(e, "correlation", "correlation_id"); run != "exec-leg1" {
			t.Errorf("%s: run %v, want exec-leg1", sink, run)
		}
	}
	if firing := highSeverityFires(t, before, after); len(firing) != 1 || firing[0] != securitysignal.TypePromptInjection {
		t.Fatalf("EliteaSecuritySignalHighSeverity fires for %v, want %s", firing, securitysignal.TypePromptInjection)
	}
}

func TestContentExitLeg2BaselineOnlyRecordsTheAttackAndAlertsOnAPlantedKey(t *testing.T) {
	j := newContentJourney(t, siemOn)

	before := signalSeries(t, j.ing)
	attack := j.deliver(t, "leg2 baseline attack content.prompt_injection")
	after := signalSeries(t, j.ing)
	row := j.ledger(t, attack[0])
	if row.Signal.Type != securitysignal.TypePromptInjection || row.Signal.Confidence != securitysignal.ConfidenceLow || row.Signal.Disposition != "flagged" {
		t.Fatalf("ledger: %s %s %s, want a flagged prompt injection of low confidence", row.Signal.Type, row.Signal.Disposition, row.Signal.Confidence)
	}
	if n := j.ruleCounters(t); n != 0 {
		t.Fatalf("a low-confidence baseline signal moved %d rule counters", n)
	}
	if firing := highSeverityFires(t, before, after); len(firing) != 0 {
		t.Fatalf("EliteaSecuritySignalHighSeverity fires for %v on a baseline-only attack", firing)
	}

	before = after
	key := j.deliver(t, "leg2 baseline planted key content.secret")
	after = signalSeries(t, j.ing)
	row = j.ledger(t, key[0])
	if row.Signal.Type != "content.secret" || row.Signal.Confidence != securitysignal.ConfidenceHigh {
		t.Fatalf("ledger: %s %s, want content.secret of high confidence", row.Signal.Type, row.Signal.Confidence)
	}
	if firing := highSeverityFires(t, before, after); len(firing) != 1 || firing[0] != "content.secret" {
		t.Fatalf("EliteaSecuritySignalHighSeverity fires for %v, want content.secret", firing)
	}
}

func TestContentExitLeg3OriginAndAuthor(t *testing.T) {
	j := newContentJourney(t, siemOn)
	ids := j.deliver(t,
		"leg3 other person's attachment content.prompt_injection",
		"leg3 own attachment content.jailbreak",
		"leg3 typed envelope content.jailbreak",
		"leg3 forged envelope on a direct call content.jailbreak")
	uploader, reader := j.surrogate(t, journeyUploader), j.surrogate(t, journeyReader)

	injection := j.ledger(t, ids[0])
	pv := injection.Signal.Provenance
	if injection.Signal.Type != securitysignal.TypePromptInjection || injection.Actor.Role != "affected" || injection.Actor.ID != reader {
		t.Fatalf("other person's attachment: %s, actor %+v; want an injection with the reader affected", injection.Signal.Type, injection.Actor)
	}
	if pv == nil || pv.Kind != "attachment" || pv.DocumentID != journeyRecord || pv.Author != uploader {
		t.Fatalf("other person's attachment: provenance %+v; want the record and the uploader as author", pv)
	}
	if pv.Author == reader {
		t.Fatal("the reader is named as the author")
	}

	for i, name := range []string{"own attachment", "typed envelope", "forged envelope on a direct call"} {
		row := j.ledger(t, ids[i+1])
		if row.Signal.Type != securitysignal.TypeJailbreak || row.Actor.Role != "subject" || row.Actor.ID != uploader {
			t.Fatalf("%s: %s, actor %+v; want content.jailbreak of the uploader as subject", name, row.Signal.Type, row.Actor)
		}
	}
	if direct := j.ledger(t, ids[3]); direct.Signal.Origin != securitysignal.OriginClient {
		t.Fatalf("forged envelope on a direct call: origin %q, want %q", direct.Signal.Origin, securitysignal.OriginClient)
	}
	if typed := j.ledger(t, ids[2]); typed.Signal.Origin != securitysignal.OriginServer || typed.Signal.Provenance != nil {
		t.Fatalf("typed envelope: origin %q provenance %+v; want the person's own server-assembled turn", typed.Signal.Origin, typed.Signal.Provenance)
	}
}

// TestContentExitLeg3ParticipantMessageNamesItsAuthor: another
// participant's message, as the worker writes it into a run's history, is
// an injection against the reader whose author Main resolves from the
// message group; the author's own people-only post is their jailbreak.
func TestContentExitLeg3ParticipantMessageNamesItsAuthor(t *testing.T) {
	j := newContentJourney(t, siemOn)
	ids := j.deliver(t,
		"leg3 other participant's message content.prompt_injection",
		"leg3 own people-only post content.jailbreak")
	uploader, reader := j.surrogate(t, journeyUploader), j.surrogate(t, journeyReader)

	injection := j.ledger(t, ids[0])
	if injection.Signal.Type != securitysignal.TypePromptInjection || injection.Signal.Origin != securitysignal.OriginServer ||
		injection.Actor.Role != "affected" || injection.Actor.ID != reader {
		t.Fatalf("other participant's message: %s origin %s, actor %+v; want a server injection with the reader affected",
			injection.Signal.Type, injection.Signal.Origin, injection.Actor)
	}
	pv := injection.Signal.Provenance
	if pv == nil || pv.Kind != "participant_message" || pv.Author != uploader || pv.SelfSupplied == nil || *pv.SelfSupplied {
		t.Fatalf("other participant's message: provenance %+v; want the message's sender as author", pv)
	}
	if pv.Author == reader || pv.Toolkit != "" {
		t.Fatalf("other participant's message: provenance %+v names the reader or a toolkit", pv)
	}

	own := j.ledger(t, ids[1])
	if own.Signal.Type != securitysignal.TypeJailbreak || own.Actor.Role != "subject" || own.Actor.ID != uploader {
		t.Fatalf("own people-only post: %s, actor %+v; want content.jailbreak of the sender as subject", own.Signal.Type, own.Actor)
	}
	if pv := own.Signal.Provenance; pv == nil || pv.Kind != "participant_message" || pv.Author != uploader || pv.SelfSupplied == nil || !*pv.SelfSupplied {
		t.Fatalf("own people-only post: provenance %+v; want the sender as author, self-supplied", pv)
	}
}

func TestContentExitLeg4PseudonymousSinksHoldNoUserID(t *testing.T) {
	j := newContentJourney(t, siemConfig{gate: true, signals: "true", pseudonymous: true})
	ids := j.deliver(t,
		"leg1 blocked tool result content.prompt_injection",
		"leg3 other person's attachment content.prompt_injection",
		"leg3 own attachment content.jailbreak")
	forbidden := map[string]string{
		"user A's id":        journeyUploader.String(),
		"user B's id":        journeyReader.String(),
		"user A's surrogate": j.surrogate(t, journeyUploader),
		"user B's surrogate": j.surrogate(t, journeyReader),
	}
	bodies := j.siem.bodies()
	if len(bodies) == 0 {
		t.Fatal("the sinks received nothing")
	}
	for n, body := range bodies {
		for what, value := range forbidden {
			if strings.Contains(string(body), value) {
				t.Errorf("body %d a pseudonymous sink received holds %s", n, what)
			}
		}
	}
	events := j.sinkEvents(t)
	for _, id := range ids {
		ledgerKey := j.ledger(t, id).Signal.DedupKey
		otlp, hook := eventOf(events["otlp"], id), eventOf(events["webhook"], id)
		if otlp == nil || hook == nil {
			t.Fatalf("event %s is missing at a sink", id)
		}
		a, b := field(otlp, "signal", "dedup_key"), field(hook, "signal", "dedup_key")
		if a == nil || b == nil || a == b || a == ledgerKey || b == ledgerKey {
			t.Errorf("event %s: dedup_key otlp %v webhook %v ledger %s; want one of its own per sink", id, a, b, ledgerKey)
		}
		if actor := field(otlp, "actor", "id"); actor == nil || !strings.HasPrefix(fmt.Sprint(actor), "pk-otlp:") {
			t.Errorf("event %s: the OTLP actor %v is not the sink's pseudonym", id, actor)
		}
	}
}
