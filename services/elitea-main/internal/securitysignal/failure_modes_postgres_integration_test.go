package securitysignal

// Gateway-to-ledger delivery under failure, the Main half (ADR-0058 section
// 4 and the Verification rows "Failure modes" and "Flood", story E1.21,
// issue 2654), against a nats-server started from the chart's own
// permission table after the real bootstrap.sh and a PostgreSQL built from
// the migration corpus.
//
// The messages are the shared signed fixture
// (testdata/gateway-signal-failure-modes.json): the gateway's own producers
// build them and its own signer signs them
// (services/elitea-llm-gateway/internal/llmproxy/signal_failure_modes_test.go
// fails when the file differs from what they produce).
//
//   - Main stopped: the gateway publishes 50 signals while no drain runs;
//     they wait in the streams. Main starts, both drains ingest each signal
//     once, and the lag gauge reports the age of what waited, then 0.
//   - The stream path cut: 20 signals reach the ledger through the stream,
//     30 only through the gateway's tables. Reconcile backfills each of the
//     30 once and the reconciled counter says 30; the late stream messages
//     are duplicates.
//   - Flood: the gateway's 100 000 rate-limit refusals reach Main folded to
//     about 10 messages (one per key and second, E1.20b #2653; the gateway
//     half is signal_failure_modes_test.go). Here a backlog of 4096 refusal
//     messages (floodMessages, the gateway's volume queue) is published and
//     drained while one blocked request's signal waits on the signal stream;
//     the detection is in the ledger within 30 seconds of its publish. The
//     folded flood itself, with a prompt injection, against a full volume
//     stream and both test sinks is the content exit journey's flood leg
//     (content_exit_journey_postgres_integration_test.go).
//
// Waiting is on counts, never on sleeps: a drain runs in the test's own
// goroutine until the ingester has seen the signals it waits for.
// Ingest-time crash loss (a replica killed without a shutdown) is outside
// the guarantee and is not tested.

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"sync/atomic"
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
)

// failureFixture is the shared fixture's form (the gateway test writes it).
type failureFixture struct {
	Messages []failureFixtureMessage `json:"messages"`
}

type failureFixtureMessage struct {
	Name      string `json:"name"`
	Subject   string `json:"subject"`
	EventID   string `json:"event_id"`
	KeyID     string `json:"key_id"`
	Signature string `json:"signature"`
	Body      string `json:"body"`
	Row       struct {
		Table        string           `json:"table"`
		OccurredAt   string           `json:"occurred_at"`
		ProjectID    int64            `json:"project_id"`
		UserID       objectids.UserID `json:"user_id"`
		ExecutionID  string           `json:"execution_id"`
		Route        string           `json:"route"`
		Stage        string           `json:"stage"`
		DetectorType string           `json:"detector_type"`
		Outcome      string           `json:"outcome"`
		Labels       []string         `json:"labels"`
		Status       int              `json:"status"`
		ErrorCode    string           `json:"error_code"`
	} `json:"row"`
}

// fixtureKey is the fixture's signing key: the Ed25519 key of the all-zero
// seed, as the gateway test's signer holds it.
var fixtureKey = ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))

func loadFailureFixture(t *testing.T) (stopped []failureFixtureMessage, injection, refusal failureFixtureMessage) {
	t.Helper()
	raw, err := os.ReadFile("testdata/gateway-signal-failure-modes.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc failureFixture
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, m := range doc.Messages {
		switch m.Name {
		case "flood injection":
			injection = m
		case "flood refusal":
			refusal = m
		default:
			stopped = append(stopped, m)
		}
	}
	if len(stopped) != 50 || injection.Body == "" || refusal.Body == "" {
		t.Fatalf("the fixture holds %d stopped-Main messages and the flood pair %v/%v; want 50 and both",
			len(stopped), injection.Body != "", refusal.Body != "")
	}
	return stopped, injection, refusal
}

func (m failureFixtureMessage) msg() *nats.Msg {
	msg := &nats.Msg{Subject: m.Subject, Data: []byte(m.Body), Header: nats.Header{}}
	msg.Header.Set(HeaderEventID, m.EventID)
	msg.Header.Set(HeaderSignatureKeyID, m.KeyID)
	msg.Header.Set(HeaderSignature, m.Signature)
	return msg
}

// fixtureMaxAge is the drains' age window. The fixture's signed event times
// are fixed (2026-12-01), so the window is widened to reach them from
// today's clock; the drain still checks every age against it.
func fixtureMaxAge() time.Duration {
	return time.Since(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) + DefaultGatewaySignalMaxAge
}

// watchedIngester is the real ingester; it counts what the drains hand it,
// reports the lag gauge as each batch starts, and ends the run once want
// signals were ingested or folded.
type watchedIngester struct {
	*Ingester
	mu      sync.Mutex
	lags    map[string][]time.Duration
	settled atomic.Int64
	want    int64
	done    context.CancelFunc
}

func (w *watchedIngester) IngestBatch(ctx context.Context, tx pgx.Tx, inputs []Input) ([]BatchResult, error) {
	w.mu.Lock()
	for _, src := range []string{LagSourceGatewayStream, LagSourceGatewayVolumeStream} {
		if lag := w.Metrics().Lag(src); lag > 0 {
			w.lags[src] = append(w.lags[src], lag)
		}
	}
	w.mu.Unlock()
	results, err := w.Ingester.IngestBatch(ctx, tx, inputs)
	if err == nil {
		n := w.settled.Add(int64(len(results)))
		if w.want > 0 && n >= w.want && w.done != nil {
			w.done()
		}
	}
	return results, err
}

// bindBoth binds the content and the volume drain over ing.
func bindBoth(t *testing.T, js jetstream.JetStream, pool *pgxpool.Pool, ing DrainIngester) (content, volume *Drain) {
	t.Helper()
	verifier := NewSignatureVerifier(VerifierConfig{Keys: staticGatewayKeys{{ID: "sign-test", Key: fixtureKey.Public().(ed25519.PublicKey)}}})
	bind := func(stream GatewaySignalStream) *Drain {
		bctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		d, err := BindGatewaySignalDrain(bctx, js, DrainConfig{
			Stream: stream, DB: pool, Ingester: ing, Verifier: verifier, MaxAge: fixtureMaxAge(),
		})
		if err != nil {
			t.Fatalf("bind %s: %v", stream.Name, err)
		}
		return d
	}
	return bind(ContentSignalStream), bind(VolumeSignalStream)
}

// runBoth runs the drains until ctx ends and both stopped.
func runBoth(ctx context.Context, drains ...*Drain) {
	var wg sync.WaitGroup
	for _, d := range drains {
		wg.Add(1)
		go func() { defer wg.Done(); d.Run(ctx) }()
	}
	wg.Wait()
}

// drainBoth binds both drains and runs them until ctx ends.
func drainBoth(ctx context.Context, t *testing.T, js jetstream.JetStream, pool *pgxpool.Pool, ing DrainIngester) (content, volume *Drain) {
	t.Helper()
	content, volume = bindBoth(t, js, pool, ing)
	runBoth(ctx, content, volume)
	return content, volume
}

func requireCleanDrain(t *testing.T, d *Drain, ingested uint64) {
	t.Helper()
	c := d.Counts()
	for k, n := range c {
		switch k {
		case drainReceived + "/", drainIngested + "/":
		default:
			if n > 0 {
				t.Errorf("drain %s counted %s = %d: %v", d.stream.Label, k, n, c)
			}
		}
	}
	if c[drainIngested+"/"] != ingested || c[drainReceived+"/"] != ingested {
		t.Errorf("drain %s received %d and ingested %d, want %d: %v", d.stream.Label, c[drainReceived+"/"], c[drainIngested+"/"], ingested, c)
	}
}

func droppedSum(m *SignalMetrics) uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n uint64
	for _, v := range m.dropped {
		n += v
	}
	return n
}

func publishAll(t *testing.T, gw jetstream.JetStream, msgs []failureFixtureMessage) {
	t.Helper()
	for _, m := range msgs {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := gw.PublishMsg(ctx, m.msg())
		cancel()
		if err != nil {
			t.Fatalf("publish %s as the gateway: %v", m.Name, err)
		}
	}
}

func mainJetStream(t *testing.T, s *natstest.Server) jetstream.JetStream {
	t.Helper()
	js, err := jetstream.NewWithAPIPrefix(dialAs(t, s, natsconn.IdentityMain), natsconn.MainGatewayJSAPIPrefix)
	if err != nil {
		t.Fatal(err)
	}
	return js
}

func gatewayJetStream(t *testing.T, s *natstest.Server) jetstream.JetStream {
	t.Helper()
	gw, err := jetstream.New(dialAs(t, s, natsconn.IdentityGateway))
	if err != nil {
		t.Fatal(err)
	}
	return gw
}

// TestMainStoppedWhileTheGatewayPublishesIngestsEachSignalOnceOnStart is
// the "Main down" row.
func TestMainStoppedWhileTheGatewayPublishesIngestsEachSignalOnceOnStart(t *testing.T) {
	stopped, _, _ := loadFailureFixture(t)
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	pool := newLedgerPool(t, 8)

	// Main is down: no drain runs and no lag is reported, because no
	// process is there to report it. The gateway publishes; the streams
	// keep every message.
	ing := &watchedIngester{Ingester: NewIngester(IngesterConfig{Keys: testKeys()}), lags: map[string][]time.Duration{}, want: int64(len(stopped))}
	if lag := ing.Metrics().Lag(LagSourceGatewayStream); lag != 0 {
		t.Fatalf("a lag of %v before any drain", lag)
	}
	firstPublish := time.Now()
	publishAll(t, gatewayJetStream(t, s), stopped)
	lastAck := time.Now()

	// Main starts: both drains run until the 50 signals are settled.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ing.done = cancel
	started := time.Now()
	content, volume := drainBoth(ctx, t, mainJetStream(t, s), pool, ing)
	if ing.settled.Load() != int64(len(stopped)) {
		t.Fatalf("the drains settled %d signals before the deadline, want %d; content %v volume %v",
			ing.settled.Load(), len(stopped), content.Counts(), volume.Counts())
	}
	for _, m := range stopped {
		if n := countSignals(t, pool, `event_id = $1::uuid`, m.EventID); n != 1 {
			t.Errorf("%s: %d ledger rows, want one", m.Name, n)
		}
	}
	requireCleanDrain(t, content, 25)
	requireCleanDrain(t, volume, 25)

	// The lag the gauge reported while each stream's first batch was
	// ingested is the age of what waited there: at least the time since
	// the last publish was acknowledged (every message is older), at most
	// the time since the first was sent.
	ing.mu.Lock()
	lags := ing.lags
	ing.mu.Unlock()
	for _, src := range []string{LagSourceGatewayStream, LagSourceGatewayVolumeStream} {
		if len(lags[src]) == 0 {
			t.Fatalf("no %s lag was reported while its batch was ingested", src)
		}
		first := lags[src][0]
		if low, high := started.Sub(lastAck), time.Since(firstPublish); first < low || first > high {
			t.Errorf("%s lag %v at its first batch, want between %v and %v", src, first, low, high)
		}
	}
	// Nothing waits any more, and nothing was dropped.
	for _, src := range []string{LagSourceGatewayStream, LagSourceGatewayVolumeStream} {
		if lag := ing.Metrics().Lag(src); lag != 0 {
			t.Errorf("%s lag %v after the drain, want 0", src, lag)
		}
	}
	if n := droppedSum(ing.Metrics()); n != 0 {
		t.Errorf("dropped counter %d, want 0", n)
	}

	// Main restarts: the consumer acknowledged every message, so a new
	// drain finds nothing (bounded by one fetch wait of the drain) and the
	// ledger keeps one row each.
	ctx2, cancel2 := context.WithTimeout(context.Background(), drainFetchWait+2*time.Second)
	defer cancel2()
	content, volume = drainBoth(ctx2, t, mainJetStream(t, s), pool, ing.Ingester)
	if c := content.Counts()[drainReceived+"/"] + volume.Counts()[drainReceived+"/"]; c != 0 {
		t.Fatalf("a restart received %d messages again", c)
	}
	if n := countSignals(t, pool, `signal_type <> 'chain.epoch_link'`); n != len(stopped) {
		t.Fatalf("%d ledger rows after the restart, want %d", n, len(stopped))
	}
	s.RequireNoViolations(t, natsconn.IdentityMain)
	s.RequireNoViolations(t, natsconn.IdentityGateway)
}

// insertFixtureRow writes the backstop row the gateway wrote for m.
func insertFixtureRow(t *testing.T, pool *pgxpool.Pool, m failureFixtureMessage) {
	t.Helper()
	r := m.Row
	at, err := time.Parse(time.RFC3339Nano, r.OccurredAt)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	switch r.Table {
	case "gateway.guardrail_verdicts":
		_, err = pool.Exec(ctx, `INSERT INTO gateway.guardrail_verdicts
			(occurred_at, project_id, user_id, execution_id, route, stage, row_name, detector, detector_type, action, outcome, fail_mode, labels, event_id)
			VALUES ($1, $2, $3, $4, $5, $6, 'row', 'det', $7, 'block', $8, 'open', $9, $10::uuid)`,
			at, testProjectOf(r.ProjectID), r.UserID, r.ExecutionID, r.Route, r.Stage, r.DetectorType, r.Outcome, r.Labels, m.EventID)
	case "gateway.llm_request_logs":
		_, err = pool.Exec(ctx, `INSERT INTO gateway.llm_request_logs
			(occurred_at, project_id, user_id, execution_id, route, method, status, error_code, event_id)
			VALUES ($1, $2, $3, $4, $5, 'POST', $6, $7, $8::uuid)`,
			at, testProjectOf(r.ProjectID), r.UserID, r.ExecutionID, r.Route, r.Status, r.ErrorCode, m.EventID)
	default:
		t.Fatalf("%s: unknown backstop table %q", m.Name, r.Table)
	}
	if err != nil {
		t.Fatalf("%s: %v", m.Name, err)
	}
}

// TestStreamPathCutReconcileBackfillsEachMissingSignalOnce is the "NATS
// down" and "stream full" rows on Main's side: what the stream did not
// carry, the tables did.
func TestStreamPathCutReconcileBackfillsEachMissingSignalOnce(t *testing.T) {
	stopped, _, _ := loadFailureFixture(t)
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	pool := newLedgerPool(t, 8)
	for _, m := range stopped {
		insertFixtureRow(t, pool, m)
	}
	carried, cut := stopped[:20], stopped[20:]

	// The stream carries the first 20; then the path is cut (NATS away, the
	// stream full): the other 30 exist only as rows.
	ing := &watchedIngester{Ingester: NewIngester(IngesterConfig{Keys: testKeys()}), lags: map[string][]time.Duration{}, want: int64(len(carried))}
	publishAll(t, gatewayJetStream(t, s), carried)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	ing.done = cancel
	drainBoth(ctx, t, mainJetStream(t, s), pool, ing)
	cancel()
	if ing.settled.Load() != int64(len(carried)) {
		t.Fatalf("the stream carried %d signals, want %d", ing.settled.Load(), len(carried))
	}

	// Reconcile, on a clock 10 minutes after the fixture's decisions (past
	// the grace, inside the window).
	clock := &reconcileClock{now: time.Date(2026, 12, 1, 9, 10, 0, 0, time.UTC)}
	r, err := NewReconciler(ReconcileConfig{DB: pool, Ingester: ing.Ingester, Window: 24 * time.Hour, Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	round, err := r.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !round.Ran || round.Backfilled != len(cut) || round.Read != len(cut) {
		t.Fatalf("reconcile round %+v, want %d read and backfilled (the 20 the stream carried are not candidates)", round, len(cut))
	}
	for _, m := range cut {
		if n := countSignals(t, pool, `event_id = $1::uuid AND `+reconciledSQL, m.EventID); n != 1 {
			t.Errorf("%s: %d reconciled rows, want one", m.Name, n)
		}
	}
	for _, m := range carried {
		if n := countSignals(t, pool, `event_id = $1::uuid AND NOT (`+reconciledSQL+`)`, m.EventID); n != 1 {
			t.Errorf("%s: %d rows from the stream, want one", m.Name, n)
		}
	}
	if got := ing.Metrics().reconciled.Load(); got != uint64(len(cut)) {
		t.Fatalf("reconciled counter %d, want %d", got, len(cut))
	}
	// A second round backfills nothing and the counter stays.
	clock.add(time.Minute)
	if round, err = r.RunOnce(context.Background()); err != nil || round.Backfilled != 0 {
		t.Fatalf("second round %+v err %v, want nothing backfilled", round, err)
	}
	if got := ing.Metrics().reconciled.Load(); got != uint64(len(cut)) {
		t.Fatalf("reconciled counter %d after the second round, want %d", got, len(cut))
	}

	// The path comes back and the 30 arrive late: each is a duplicate at
	// ingest, so the ledger keeps one row per signal.
	late := &watchedIngester{Ingester: ing.Ingester, lags: map[string][]time.Duration{}, want: int64(len(cut))}
	publishAll(t, gatewayJetStream(t, s), cut)
	ctx, cancel = context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	late.done = cancel
	content, volume := drainBoth(ctx, t, mainJetStream(t, s), pool, late)
	dups := content.Counts()[drainDuplicate+"/"] + volume.Counts()[drainDuplicate+"/"]
	if dups != uint64(len(cut)) {
		t.Fatalf("late stream messages: %d duplicates, want %d (content %v volume %v)", dups, len(cut), content.Counts(), volume.Counts())
	}
	// The reconciler's 24-hour window is below the 7-day floor, so it also
	// records exactly one platform.control_disabled of the change kind
	// reconcile_window_shortened (#3256); every other row is one gateway
	// signal.
	windowShortened := `signal_type = 'platform.control_disabled' AND convert_from(canonical, 'UTF8')::jsonb #> '{signal,labels}' ? $1`
	if n := countSignals(t, pool, windowShortened, "change:"+ChangeReconcileWindowShortened); n != 1 {
		t.Fatalf("%d reconcile_window_shortened signals, want 1", n)
	}
	if n := countSignals(t, pool, `signal_type <> 'chain.epoch_link' AND NOT (`+windowShortened+`)`, "change:"+ChangeReconcileWindowShortened); n != len(stopped) {
		t.Fatalf("%d gateway ledger rows, want %d", n, len(stopped))
	}
	for _, m := range stopped {
		if n := countSignals(t, pool, `event_id = $1::uuid`, m.EventID); n != 1 {
			t.Errorf("%s: %d ledger rows, want one", m.Name, n)
		}
	}
	if n := droppedSum(ing.Metrics()); n != 0 {
		t.Errorf("dropped counter %d, want 0", n)
	}
	for _, src := range []string{LagSourceGatewayStream, LagSourceGatewayVolumeStream} {
		if lag := ing.Metrics().Lag(src); lag != 0 {
			t.Errorf("%s lag %v after the drains, want 0", src, lag)
		}
	}
}

// floodMessages is the backlog the volume stream holds here: the fixture's
// refusal of user 8, repeated under fresh event ids and signed with the
// fixture's key, 4096 messages. The gateway's 100 000 refusals reach Main
// folded to about 10 messages (E1.20b #2653); 4096 is the gateway's volume
// queue (signalpub.BufferSize), the most that can wait to be published at
// once whatever the fold does, so it bounds the backlog from above. It is
// published while the drains run.
const floodMessages = 4096

// TestAFloodOnTheVolumeStreamDoesNotDelayABlockedInjection is the Main half
// of the "Flood" row: while the volume stream's backlog of refusals is
// published and drained, the blocked request's signal, published in the
// middle of it, is in the ledger within 30 seconds. The same row against
// a FULL volume stream and the test SIEM (E1.20b, #2653, AC 2) is
// flood_postgres_integration_test.go.
func TestAFloodOnTheVolumeStreamDoesNotDelayABlockedInjection(t *testing.T) {
	_, injection, refusal := loadFailureFixture(t)
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	pool := newLedgerPool(t, 8)
	gw := gatewayJetStream(t, s)

	var body map[string]any
	if err := json.Unmarshal([]byte(refusal.Body), &body); err != nil {
		t.Fatal(err)
	}
	floodMsg := func() *nats.Msg {
		id := uuid.NewString()
		body["event_id"] = id
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		msg := &nats.Msg{Subject: refusal.Subject, Data: data, Header: nats.Header{}}
		msg.Header.Set(HeaderEventID, id)
		msg.Header.Set(HeaderSignatureKeyID, refusal.KeyID)
		msg.Header.Set(HeaderSignature, SignatureScheme+":"+base64.StdEncoding.EncodeToString(
			ed25519.Sign(fixtureKey, FrameSignedBytes(refusal.KeyID, refusal.Subject, id, data))))
		return msg
	}
	publishFlood := func(n int) {
		t.Helper()
		for range n {
			msg := floodMsg()
			if _, err := gw.PublishMsgAsync(msg); err != nil {
				if !errors.Is(err, jetstream.ErrTooManyStalledMsgs) {
					t.Fatalf("flood message: %v", err)
				}
				// Too many unacknowledged: wait for the acknowledgements,
				// then send it again.
				<-gw.PublishAsyncComplete()
				if _, err := gw.PublishMsgAsync(msg); err != nil {
					t.Fatalf("flood message: %v", err)
				}
			}
		}
		<-gw.PublishAsyncComplete()
	}

	// Main drains both streams while the flood arrives.
	stored := &injectionWatch{Ingester: NewIngester(IngesterConfig{Keys: testKeys()}), eventID: injection.EventID}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	stored.done = cancel
	content, volume := bindBoth(t, mainJetStream(t, s), pool, stored)
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		runBoth(ctx, content, volume)
	}()
	publishFlood(floodMessages / 2)
	injectedAt := time.Now()
	publishAll(t, gw, []failureFixtureMessage{injection})
	stored.release(publishFlood, floodMessages-floodMessages/2)
	<-drained

	at, ok := stored.storedAt()
	if !ok || countSignals(t, pool, `event_id = $1::uuid AND signal_type = 'content.secret'`, injection.EventID) != 1 {
		t.Fatalf("the blocked injection is not in the ledger (content %v volume %v)", content.Counts(), volume.Counts())
	}
	if took := at.Sub(injectedAt); took > 30*time.Second {
		t.Fatalf("the blocked injection reached the ledger %v after its publish, want within 30 s", took)
	}
	t.Logf("flood: injection stored %v after its publish; volume drain meanwhile %v", at.Sub(injectedAt), volume.Counts())
}

// injectionWatch records when the batch holding eventID was ingested and
// ends the run once that happened and the rest of the flood was sent.
type injectionWatch struct {
	*Ingester
	eventID string
	done    context.CancelFunc

	mu   sync.Mutex
	at   time.Time
	sent bool
}

func (w *injectionWatch) IngestBatch(ctx context.Context, tx pgx.Tx, inputs []Input) ([]BatchResult, error) {
	results, err := w.Ingester.IngestBatch(ctx, tx, inputs)
	if err != nil {
		return results, err
	}
	for _, in := range inputs {
		if in.EventID == w.eventID {
			// The drain commits right after this returns; a cancelled
			// context does not undo a batch that has started (Drain.Run).
			w.mu.Lock()
			w.at = time.Now()
			if w.sent {
				defer w.done()
			}
			w.mu.Unlock()
		}
	}
	return results, nil
}

// release sends the rest of the flood, then ends the run if the injection
// is already stored (else its batch ends it).
func (w *injectionWatch) release(publish func(int), n int) {
	publish(n)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sent = true
	if !w.at.IsZero() {
		w.done()
	}
}

func (w *injectionWatch) storedAt() (time.Time, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.at, !w.at.IsZero()
}
