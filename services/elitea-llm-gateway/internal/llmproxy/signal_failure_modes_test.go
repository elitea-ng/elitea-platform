package llmproxy

// Gateway-to-ledger delivery under failure, the gateway half (ADR-0058
// section 4 and the Verification rows "Failure modes" and "Flood", story
// E1.21, issue 2654).
//
// With NATS unreachable, with the signal streams full (discard new) and
// with a publish that never returns, a blocked, a rate-limited and an
// admitted request return the status they return without any failure,
// inside a latency bound that does not depend on the signal; every lost
// publish is counted (dropped or failed, and the labelled failure family of
// /metrics); and the verdict row and the refused request-log row are still
// written with their event ids, the table backstop reconcile reads.
//
// The Main half (failure_modes_postgres_integration_test.go in
// elitea-main's internal/securitysignal) reads the signed messages this
// file pins in the shared fixture (gateway-signal-failure-modes.json):
// the gateway's own producers build them and its own signer signs them, so
// the bytes Main ingests are the bytes the gateway publishes.
//
// The crash window (a replica killed without a shutdown) is outside the
// guarantee (ADR-0058): nothing here expects it to be closed.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"expvar"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
	natspkg "github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/infra/nats"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/policy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

// failureLatencyBound is the most one request may take under any signal
// failure. It is half the publisher's own publish timeout
// (signalpub.PublishTimeout): a request that waited for even one publish
// that never returns would exceed it.
const failureLatencyBound = signalpub.PublishTimeout / 2

// The projects of the failure-mode handler: the rate limit holds project
// 42 only; project 43 is never rate limited.
const (
	limitedProject = "00000000-0000-0000-0000-000000000042"
	freeProject    = "00000000-0000-0000-0000-000000000043"
)

// atomicCounter is a rate-limit counter that is safe for the concurrent
// flood (the package's stubCounter is not).
type atomicCounter struct {
	mu     sync.Mutex
	totals map[string]int64
}

func (c *atomicCounter) IncrRateLimit(_ context.Context, subject string, delta int64) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.totals[subject] += delta
	return c.totals[subject], nil
}

func (c *atomicCounter) ReadRateLimit(_ context.Context, subject string) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.totals[subject], nil
}

// failureHandler refuses project 42 past one request a minute and blocks
// the test secret on input; project 43 with no secret is admitted.
func failureHandler(t *testing.T, pub *signalpub.Publisher) *Handler {
	t.Helper()
	rows := []policy.Row{
		govRow(policy.TypeRateLimit, "cap", map[string]any{
			"scope":      map[string]any{"project_ids": []any{"00000000-0000-0000-0000-000000000042"}},
			"rate_limit": map[string]any{"requests_per_min": 1.0},
		}),
		secretsRow("input", "block"),
	}
	limiter := policy.NewLimiter(policy.LimiterConfig{
		Counter: &atomicCounter{totals: map[string]int64{}},
		Subject: func(kind, key string, window int64) string { return kind + key },
	})
	router := &trackingRouter{}
	router.chatResp = &schemas.BifrostChatResponse{ID: "ok"}
	return newTestHandler(router, nil, nil,
		WithBudgetGate(allowingGate(), &fakeCostEstimator{}),
		WithEgressPolicy(fakeEgressPolicy{allow: true, privateNetwork: true}),
		WithGovernancePolicy(fixedPolicy{snapshotOf(t, rows...)}, limiter, nil),
		WithSignalPublisher(pub))
}

// failureRequest is one request of the three kinds.
func failureRequest(t *testing.T, kind string) *http.Request {
	t.Helper()
	switch kind {
	case "blocked":
		req := blockedSecretRequest()
		req.Header.Set(headerProjectID, freeProject)
		return req
	case "rate_limited", "warmup":
		req := memberChatRequest(t, limitedProject, "00000000-0000-0000-0000-000000000007")
		req.Header.Set(headerExecutionID, "exec-1")
		return req
	default: // admitted
		return memberChatRequest(t, freeProject, "00000000-0000-0000-0000-000000000008")
	}
}

// loggedServer serves requests behind one request-log recorder, as the
// gateway does, and keeps every row it writes.
type loggedServer struct {
	sink *verdictSink
	rec  *requestlog.Recorder
	h    *Handler
}

func newLoggedServer(h *Handler) *loggedServer {
	sink := &verdictSink{}
	return &loggedServer{sink: sink, rec: requestlog.New(sink, nil), h: h}
}

func (s *loggedServer) serve(req *http.Request) (int, time.Duration) {
	resp := httptest.NewRecorder()
	start := time.Now()
	requestlog.Middleware(s.rec)(http.HandlerFunc(s.h.Chat)).ServeHTTP(resp, req)
	return resp.Code, time.Since(start)
}

// rows stops the recorder (it writes what it holds) and returns the rows.
func (s *loggedServer) rows(t *testing.T) []requestlog.Record {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.rec.Stop(ctx)
	s.sink.mu.Lock()
	defer s.sink.mu.Unlock()
	return append([]requestlog.Record(nil), s.sink.records...)
}

// failureRound is the requests of one round, in order: a warm-up that uses
// project 42's one admission, then a rate-limited, a blocked and an
// admitted request, each twice. Four of them give a signal.
var failureRound = []string{"warmup", "rate_limited", "blocked", "admitted", "rate_limited", "blocked", "admitted"}

// signalsOfRound is the number of signals failureRound gives;
// messagesOfRound the messages they are published as: the two rate-limited
// refusals of one user fold into one message of count 2 (E1.20b #2653).
const (
	signalsOfRound  = 4
	messagesOfRound = 3
)

// roundClock is the publisher's fold clock in a round: it never moves, so
// both refusals of the round fold into one bucket, flushed by Stop.
func roundClock() time.Time { return fixtureBase }

// signalWeight is the number of signals a published message stands for.
func signalWeight(s signalpub.Signal) int64 {
	if s.Count > 1 {
		return s.Count
	}
	return 1
}

// roundResult is what one round observed.
type roundResult struct {
	status map[string]int
	slow   []string
	rows   []requestlog.Record
}

func runRound(t *testing.T, pub *signalpub.Publisher) roundResult {
	t.Helper()
	srv := newLoggedServer(failureHandler(t, pub))
	res := roundResult{status: map[string]int{}}
	for n, kind := range failureRound {
		code, took := srv.serve(failureRequest(t, kind))
		if prev, ok := res.status[kind]; ok && prev != code {
			t.Fatalf("request %d (%s): status %d, the same kind answered %d before", n, kind, code, prev)
		}
		res.status[kind] = code
		if took > failureLatencyBound {
			res.slow = append(res.slow, fmt.Sprintf("%s took %v", kind, took))
		}
	}
	res.rows = srv.rows(t)
	return res
}

// stopPublisher drains the publisher: every signal it took is published or
// counted when this returns (its workers end each publish within the
// publish timeout).
func stopPublisher(t *testing.T, pub *signalpub.Publisher) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pub.Stop(ctx)
}

func sumCounts(cs []signalpub.Count) int64 {
	var n int64
	for _, c := range cs {
		n += c.N
	}
	return n
}

// requireBackstopRows checks the table backstop: one verdict row per
// blocked request and one refused request-log row per rate-limited one.
// Each row has its own event id, except the refused rows of one fold
// bucket, which share the bucket's (E1.20b #2653: reconcile rebuilds them as
// one signal with their count).
func requireBackstopRows(t *testing.T, rows []requestlog.Record) {
	t.Helper()
	seen := map[uuid.UUID]bool{}
	verdicts, refusals := 0, 0
	var refusedID uuid.UUID
	for _, r := range rows {
		if r.Status == http.StatusTooManyRequests {
			refusals++
			if refusedID == uuid.Nil {
				refusedID = r.EventID
			}
			if r.EventID == uuid.Nil || r.EventID != refusedID {
				t.Fatalf("a refused row outside its fold bucket's event id %s: %+v", refusedID, r)
			}
		} else {
			if r.EventID == uuid.Nil || seen[r.EventID] {
				t.Fatalf("a request-log row without its own event id: %+v", r)
			}
		}
		seen[r.EventID] = true
		for _, v := range r.Guardrails {
			if v.Outcome != guardrail.OutcomeBlocked {
				continue
			}
			if v.EventID == uuid.Nil || seen[v.EventID] {
				t.Fatalf("a verdict row without its own event id: %+v", v)
			}
			seen[v.EventID] = true
			verdicts++
		}
	}
	if verdicts != 2 || refusals != 2 {
		t.Fatalf("backstop rows: %d blocked verdicts and %d refused request-log rows, want 2 and 2", verdicts, refusals)
	}
}

// failedMetric is the labelled failure family's total for the two types the
// round produces.
func failedMetric() uint64 {
	return metrics.SignalPublishFailedValue(string(guardrailoutcome.SignalSecret)) +
		metrics.SignalPublishFailedValue(signalRateLimited)
}

func droppedMetric() int64 {
	v, _ := expvar.Get(signalpub.MetricDropped).(*expvar.Int)
	if v == nil {
		return 0
	}
	return v.Value()
}

// natsUnreachable is a transport that never answers within a deadline:
// what the gateway's JetStream publish does while its connection is down
// (the client buffers and waits for an acknowledgement that cannot come).
type deadlineTransport struct{ entered atomic.Int64 }

func (d *deadlineTransport) PublishSignal(ctx context.Context, _ *nats.Msg) error {
	d.entered.Add(1)
	<-ctx.Done()
	return ctx.Err()
}

func gatewayClient(t *testing.T, s *natstest.Server) *natspkg.Client {
	t.Helper()
	m := s.Material(natsconn.IdentityGateway)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := natspkg.Connect(ctx, natspkg.Config{URL: s.URL(), TLSCAFile: m.CAFile, TLSCertFile: m.CertFile, TLSKeyFile: m.KeyFile})
	if err != nil {
		t.Fatalf("connect as the gateway: %v\nserver log:\n%s", err, s.Log())
	}
	t.Cleanup(c.Close)
	return c
}

// fillStream publishes 1 KiB messages on subject as the gateway until the
// stream refuses, and returns how many it accepted.
func fillStream(t *testing.T, js jetstream.JetStream, subject string) int {
	t.Helper()
	body := []byte(strings.Repeat("x", 1024))
	for i := 0; i < 4096; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := js.Publish(ctx, subject, body, jetstream.WithMsgID(uuid.NewString()))
		cancel()
		if err != nil {
			if i == 0 {
				t.Fatalf("the first filler on %s was refused: %v", subject, err)
			}
			return i
		}
	}
	t.Fatalf("%s never refused a publish; the stream's byte limit is not in effect", subject)
	return 0
}

// TestSignalFailureModesKeepStatusLatencyAndCountEveryLostPublish is the
// gateway half of the "Failure modes" verification row.
func TestSignalFailureModesKeepStatusLatencyAndCountEveryLostPublish(t *testing.T) {
	// The reference: with a stream that accepts everything.
	healthy := &signalCapture{}
	pub := signalpub.NewPublisher(signalpub.Config{Signer: testSigner(), Transport: func() signalpub.Transport { return healthy }, Clock: roundClock})
	want := runRound(t, pub)
	stopPublisher(t, pub)
	if want.status["blocked"] != http.StatusBadRequest || want.status["rate_limited"] != http.StatusTooManyRequests ||
		want.status["admitted"] != http.StatusOK {
		t.Fatalf("reference statuses %v", want.status)
	}
	var weight int64
	for _, s := range healthy.signals(t) {
		weight += signalWeight(s)
	}
	if got := len(healthy.signals(t)); got != messagesOfRound || pub.Published() != messagesOfRound || weight != signalsOfRound {
		t.Fatalf("reference published %d messages (counted %d) standing for %d signals, want %d for %d",
			got, pub.Published(), weight, messagesOfRound, signalsOfRound)
	}
	requireBackstopRows(t, want.rows)
	// Each published signal carries the event id of its row.
	ids := map[string]bool{}
	for _, r := range want.rows {
		ids[r.EventID.String()] = true
		for _, v := range r.Guardrails {
			ids[v.EventID.String()] = true
		}
	}
	for _, s := range healthy.signals(t) {
		if !ids[string(s.EventID)] {
			t.Fatalf("signal %s has no row with its event id", s.EventID)
		}
	}

	type mode struct {
		name string
		// transport builds the failure; the publisher's other settings are
		// the production defaults.
		transport func(t *testing.T) func() signalpub.Transport
		// reason is the failure reason every lost publish is counted with.
		reason string
	}
	modes := []mode{
		{
			name: "NATS never dialled",
			transport: func(*testing.T) func() signalpub.Transport {
				return func() signalpub.Transport { return nil }
			},
			reason: signalpub.ReasonNoNATS,
		},
		{
			name: "NATS unreachable",
			transport: func(t *testing.T) func() signalpub.Transport {
				s := natstest.Start(t)
				s.Bootstrap(t, nil)
				c := gatewayClient(t, s)
				// The server goes away after the gateway connected: the
				// client keeps reconnecting and every publish meets its
				// deadline.
				s.Stop()
				return func() signalpub.Transport { return c }
			},
			reason: signalpub.ReasonError,
		},
		{
			name: "publish never returns",
			transport: func(*testing.T) func() signalpub.Transport {
				d := &deadlineTransport{}
				return func() signalpub.Transport { return d }
			},
			reason: signalpub.ReasonError,
		},
		{
			name: "streams full (discard new)",
			transport: func(t *testing.T) func() signalpub.Transport {
				s := natstest.Start(t)
				s.Bootstrap(t, map[string]string{
					"NATS_SIGNALS_MAX_BYTES":        fmt.Sprint(16 * 1024),
					"NATS_SIGNALS_VOLUME_MAX_BYTES": fmt.Sprint(16 * 1024),
				})
				c := gatewayClient(t, s)
				js, err := jetstream.New(dialAs(t, s, natsconn.IdentityGateway))
				if err != nil {
					t.Fatal(err)
				}
				secret, _ := signalpub.ParseType(string(guardrailoutcome.SignalSecret))
				limited, _ := signalpub.ParseType(signalRateLimited)
				fillStream(t, js, secret.Subject())
				fillStream(t, js, limited.Subject())
				t.Cleanup(func() { s.RequireNoViolations(t, natsconn.IdentityGateway) })
				return func() signalpub.Transport { return c }
			},
			reason: signalpub.ReasonRefused,
		},
	}
	for _, m := range modes {
		t.Run(m.name, func(t *testing.T) {
			failedBefore, droppedBefore := failedMetric(), droppedMetric()
			pub := signalpub.NewPublisher(signalpub.Config{Signer: testSigner(), Transport: m.transport(t), Clock: roundClock})
			got := runRound(t, pub)
			// The requests are answered before any publish ends: the
			// statuses and the latencies above are the request path's own.
			for kind, code := range want.status {
				if got.status[kind] != code {
					t.Errorf("%s: status %d, %d without the failure", kind, got.status[kind], code)
				}
			}
			if len(got.slow) > 0 {
				t.Errorf("requests waited for the signal (bound %v): %v", failureLatencyBound, got.slow)
			}
			requireBackstopRows(t, got.rows)
			stopPublisher(t, pub)
			lost := int64(signalsOfRound)
			failed, dropped := pub.Failed(), pub.Dropped()
			if pub.Published() != 0 || sumCounts(failed)+sumCounts(dropped) != lost {
				t.Fatalf("published %d, failed %+v, dropped %+v; want every one of the %d signals counted lost",
					pub.Published(), failed, dropped, lost)
			}
			for _, c := range failed {
				if c.Reason != m.reason {
					t.Errorf("a failure counted as %s, want %s: %+v", c.Reason, m.reason, failed)
				}
			}
			// /metrics says the same: the labelled failure family and the
			// dropped counter moved by exactly the lost publishes.
			if df, dd := failedMetric()-failedBefore, droppedMetric()-droppedBefore; int64(df) != sumCounts(failed) || dd != sumCounts(dropped) {
				t.Fatalf("/metrics moved failed %d dropped %d, the publisher counted %d and %d", df, dd, sumCounts(failed), sumCounts(dropped))
			}
		})
	}
}

// ackRecorder passes each publish to the real client and records, per
// event id, when the stream acknowledged it and on which subject.
type ackRecorder struct {
	next  signalpub.Transport
	mu    sync.Mutex
	acked map[string]ackedPublish
	// refusals is the acknowledged rate-limit messages and the signals
	// they stand for (their counts).
	refusalMsgs, refusalSignals int64
}

type ackedPublish struct {
	at      time.Time
	subject string
}

func (a *ackRecorder) PublishSignal(ctx context.Context, msg *nats.Msg) error {
	err := a.next.PublishSignal(ctx, msg)
	if err == nil {
		var s signalpub.Signal
		_ = json.Unmarshal(msg.Data, &s)
		a.mu.Lock()
		a.acked[msg.Header.Get(signalpub.HeaderEventID)] = ackedPublish{at: time.Now(), subject: msg.Subject}
		if s.Type == signalRateLimited {
			a.refusalMsgs++
			a.refusalSignals += signalWeight(s)
		}
		a.mu.Unlock()
	}
	return err
}

func (a *ackRecorder) ackedAt(eventID string) (time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, ok := a.acked[eventID]
	return p.at, ok
}

func (a *ackRecorder) subject(eventID string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.acked[eventID].subject
}

// floodRefusals is the size of the flood (the ADR's Flood row).
const floodRefusals = 100_000

// TestRateLimitFloodDoesNotBuryABlockedInjection is the gateway half of the
// "Flood" verification row: 100 000 rate-limit refusals of one user, and,
// while they run, one blocked request of another user. The blocked request
// keeps its status and latency, and its signal is published (the stream
// acknowledged it); the Main half asserts its ledger row. The refusals go
// to the volume stream, the detection to the signal stream (E1.20a #2569),
// on a nats-server started from the chart's own configuration.
//
// The gateway folds the refusals per key and second (E1.20b, #2653, AC 1
// through the real handler): the fold clock moves one second per 10 000
// refusals, so the 100 000 of one user are published as at most 10
// messages whose counts add up to 100 000. The SIEM half of the Flood row
// is elitea-main's flood_postgres_integration_test.go.
func TestRateLimitFloodDoesNotBuryABlockedInjection(t *testing.T) {
	s := natstest.Start(t)
	s.Bootstrap(t, nil)
	rec := &ackRecorder{next: gatewayClient(t, s), acked: map[string]ackedPublish{}}
	var clockNS atomic.Int64
	clockNS.Store(fixtureBase.UnixNano())
	foldClock := func() time.Time { return time.Unix(0, clockNS.Load()) }
	pub := signalpub.NewPublisher(signalpub.Config{Signer: testSigner(), Transport: func() signalpub.Transport { return rec }, Clock: foldClock})
	srv := newLoggedServer(failureHandler(t, pub))
	if code, _ := srv.serve(failureRequest(t, "warmup")); code != http.StatusOK {
		t.Fatalf("warm-up status %d", code)
	}

	const workers = 8
	var (
		served  atomic.Int64
		wrong   atomic.Int64
		wg      sync.WaitGroup
		halfway = make(chan struct{})
		once    sync.Once
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				n := served.Add(1)
				if n > floodRefusals {
					return
				}
				if code, _ := srv.serve(failureRequest(t, "rate_limited")); code != http.StatusTooManyRequests {
					wrong.Add(1)
				}
				if n == floodRefusals/2 {
					once.Do(func() { close(halfway) })
				}
				if n%(floodRefusals/10) == 0 && n < floodRefusals {
					clockNS.Add(int64(time.Second))
				}
			}
		}()
	}
	<-halfway
	injectedAt := time.Now()
	code, took := srv.serve(failureRequest(t, "blocked"))
	wg.Wait()
	rows := srv.rows(t)
	stopPublisher(t, pub)

	if code != http.StatusBadRequest || took > failureLatencyBound {
		t.Fatalf("the blocked request under the flood: status %d in %v (bound %v)", code, took, failureLatencyBound)
	}
	if wrong.Load() != 0 {
		t.Fatalf("%d flood requests were not refused with 429", wrong.Load())
	}
	var injection uuid.UUID
	for _, r := range rows {
		for _, v := range r.Guardrails {
			if v.Outcome == guardrail.OutcomeBlocked {
				injection = v.EventID
			}
		}
	}
	if injection == uuid.Nil {
		t.Fatal("the blocked request wrote no verdict row with an event id")
	}
	secret := string(guardrailoutcome.SignalSecret)
	for _, set := range [][]signalpub.Count{pub.Dropped(), pub.Failed()} {
		for _, n := range set {
			if n.Type == secret {
				t.Fatalf("the blocked request's signal was lost under the flood (%s: %d); counts dropped %+v failed %+v",
					n.Reason, n.N, pub.Dropped(), pub.Failed())
			}
		}
	}
	// The detection was acknowledged by the signal stream, inside 30
	// seconds of its request, while the flood's signals waited for (or were
	// refused room on) the volume stream.
	acked, ok := rec.ackedAt(injection.String())
	if !ok {
		t.Fatalf("the stream never acknowledged the blocked request's signal %s", injection)
	}
	if acked.Sub(injectedAt) > 30*time.Second {
		t.Fatalf("the blocked request's signal was acknowledged %v after its request, want within 30 s", acked.Sub(injectedAt))
	}
	if rec.subject(injection.String()) != natsconn.SecuritySignalSubjectFor(secret) {
		t.Fatalf("the detection went to %s", rec.subject(injection.String()))
	}
	// Folded: at most one message per second of the fold clock (10), and
	// every refusal is in a count, published or counted lost.
	rec.mu.Lock()
	msgs, folded := rec.refusalMsgs, rec.refusalSignals
	rec.mu.Unlock()
	var lost int64
	for _, set := range [][]signalpub.Count{pub.Dropped(), pub.Failed()} {
		for _, n := range set {
			if n.Type == signalRateLimited {
				lost += n.N
			}
		}
	}
	if msgs > 10 || folded+lost != floodRefusals {
		t.Fatalf("the flood was published as %d messages standing for %d refusals (%d lost); want at most 10 adding up to %d",
			msgs, folded, lost, floodRefusals)
	}
	t.Logf("flood: %d refusals as %d messages; published %d, dropped %+v, failed %+v", floodRefusals, msgs, pub.Published(), pub.Dropped(), pub.Failed())
}

// dialAs is a plain connection as identity.
func dialAs(t *testing.T, s *natstest.Server, identity string) *nats.Conn {
	t.Helper()
	m := s.Material(identity)
	nc, err := nats.Connect(s.URL(),
		nats.CustomInboxPrefix(natsconn.InboxPrefix(identity)),
		nats.Secure(natsconn.BaseTLSConfig()),
		nats.ClientTLSConfig(m.ClientCertificate, m.RootCAs),
		nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}),
	)
	if err != nil {
		t.Fatalf("dial as %s: %v", identity, err)
	}
	t.Cleanup(nc.Close)
	return nc
}

// The shared signed fixture elitea-main's failure-mode test reads.
const failureModesFixture = "../../../elitea-main/internal/securitysignal/testdata/gateway-signal-failure-modes.json"

// envUpdateFixture rewrites the shared fixture from the producers.
const envUpdateFixture = "ELITEA_UPDATE_SIGNAL_FIXTURE"

// fixtureMessage is one signed message as the publisher sends it, and the
// backstop row the gateway writes for the same decision.
type fixtureMessage struct {
	Name      string `json:"name"`
	Subject   string `json:"subject"`
	EventID   string `json:"event_id"`
	KeyID     string `json:"key_id"`
	Signature string `json:"signature"`
	Body      string `json:"body"`
	// Row is the backstop row (gateway.guardrail_verdicts for a verdict,
	// gateway.llm_request_logs for a refusal).
	Row fixtureRow `json:"row"`
}

type fixtureRow struct {
	Table        string           `json:"table"`
	OccurredAt   string           `json:"occurred_at"`
	ProjectID    int64            `json:"project_id"`
	UserID       objectids.UserID `json:"user_id,omitzero"`
	ExecutionID  string           `json:"execution_id"`
	Route        string           `json:"route"`
	Stage        string           `json:"stage,omitempty"`
	DetectorType string           `json:"detector_type,omitempty"`
	Outcome      string           `json:"outcome,omitempty"`
	Labels       []string         `json:"labels,omitempty"`
	Status       int              `json:"status,omitempty"`
	ErrorCode    string           `json:"error_code,omitempty"`
}

type fixtureDoc struct {
	Comment string `json:"comment"`
	// SignerSeed names the test signing key: the Ed25519 key of the
	// all-zero seed, key id KeyID (testSigner).
	SignerSeed string           `json:"signer_seed"`
	Messages   []fixtureMessage `json:"messages"`
}

// fixtureBase is the decision time of the first message.
var fixtureBase = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// signFixture encodes and signs s exactly as the publisher does
// (signalpub.Publisher.publish).
func signFixture(t *testing.T, name string, s signalpub.Signal, row fixtureRow) fixtureMessage {
	t.Helper()
	body, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	msg := &nats.Msg{Subject: s.Type.Subject(), Data: body, Header: nats.Header{}}
	msg.Header.Set(signalpub.HeaderEventID, string(s.EventID))
	if err := testSigner().Sign(msg); err != nil {
		t.Fatal(err)
	}
	return fixtureMessage{
		Name: name, Subject: msg.Subject, EventID: string(s.EventID),
		KeyID: msg.Header.Get(signalpub.HeaderSignatureKeyID), Signature: msg.Header.Get(signalpub.HeaderSignature),
		Body: string(body), Row: row,
	}
}

func fixtureVerdict(t *testing.T, name string, n int, project, user int64) fixtureMessage {
	t.Helper()
	at := fixtureBase.Add(time.Duration(n) * time.Second)
	labels := []string{"confidence:high", "github-token"}
	v := guardrail.Verdict{
		Stage: guardrail.StageInput, Row: "secrets row", Detector: "keys", DetectorType: guardrail.TypeSecrets,
		Action: guardrail.ActionBlock, Outcome: guardrail.OutcomeBlocked, Labels: labels, Confidence: "high",
		EventID: uuid.MustParse(fmt.Sprintf("0193a1b2-c3d4-7e5f-8a9b-%012x", 0xf000+n)), DecidedAt: at,
	}
	exec := fmt.Sprintf("exec-fm-%03d", n)
	src := verdictSignalSource{
		identity: identity{projectID: objectids.ProjectIDFromTestNumber(uint64(project)).String(), userID: userText(user), executionID: exec},
		route:    "/llm/v1/chat/completions", at: at,
	}
	s, ok := verdictSignal(v, src)
	if !ok {
		t.Fatal("the verdict gave no signal")
	}
	return signFixture(t, name, s, fixtureRow{
		Table: "gateway.guardrail_verdicts", OccurredAt: at.Format(time.RFC3339Nano), ProjectID: project, UserID: objectids.UserIDFromTestNumber(uint64(user)),
		ExecutionID: exec, Route: src.route, Stage: string(v.Stage), DetectorType: string(v.DetectorType),
		Outcome: string(v.Outcome), Labels: labels,
	})
}

func fixtureRefusal(t *testing.T, name string, n int, project, user int64) fixtureMessage {
	t.Helper()
	at := fixtureBase.Add(time.Duration(n) * time.Second)
	v := budgetVerdict{status: http.StatusTooManyRequests, errType: "rate_limit_error", code: "rate_limit_exceeded",
		limit: limitRatePolicy, rateClass: "project", rateBucket: "requests"}
	exec := fmt.Sprintf("exec-fm-%03d", n)
	src := refusalSignalSource{
		eventID:   uuid.MustParse(fmt.Sprintf("0193a1b2-c3d4-7e5f-8a9b-%012x", 0xf000+n)),
		projectID: objectids.ProjectIDFromTestNumber(uint64(project)).String(), userID: userText(user), executionID: exec,
		route: "/llm/v1/chat/completions", at: at,
	}
	s, ok := refusalSignal(v, src)
	if !ok {
		t.Fatal("the refusal gave no signal")
	}
	return signFixture(t, name, s, fixtureRow{
		Table: "gateway.llm_request_logs", OccurredAt: at.Format(time.RFC3339Nano), ProjectID: project, UserID: objectids.UserIDFromTestNumber(uint64(user)),
		ExecutionID: exec, Route: src.route, Status: v.status, ErrorCode: v.errType,
	})
}

// buildFailureFixture is the shared fixture: 50 signed messages from the
// two producers (25 blocked verdicts and 25 rate-limit refusals, each of
// its own project so that no two fold into one coalescing window), the
// flood's blocked injection of user 9, and one refusal of the flooding user
// 8 that Main's flood case repeats under fresh event ids.
func buildFailureFixture(t *testing.T) fixtureDoc {
	t.Helper()
	doc := fixtureDoc{
		Comment: "Signed gateway signals for the failure-mode tests of ADR-0058 E1.21 (#2654). Produced by the gateway's own producers and signer " +
			"(services/elitea-llm-gateway/internal/llmproxy/signal_failure_modes_test.go, which fails when this file differs; " +
			"ELITEA_UPDATE_SIGNAL_FIXTURE=1 rewrites it) and read by elitea-main's failure_modes_postgres_integration_test.go. " +
			"Each message carries the backstop row the gateway writes for the same decision.",
		SignerSeed: "ed25519 seed of 32 zero bytes",
	}
	for n := 0; n < 50; n++ {
		project := int64(2001 + n)
		if n%2 == 0 {
			doc.Messages = append(doc.Messages, fixtureVerdict(t, fmt.Sprintf("stopped-main %02d verdict", n), n, project, 7))
		} else {
			doc.Messages = append(doc.Messages, fixtureRefusal(t, fmt.Sprintf("stopped-main %02d refusal", n), n, project, 7))
		}
	}
	doc.Messages = append(doc.Messages,
		fixtureVerdict(t, "flood injection", 100, 43, 9),
		fixtureRefusal(t, "flood refusal", 101, 42, 8))
	return doc
}

// TestFailureModesFixtureIsWhatTheProducersSign pins the shared fixture to
// the gateway's producers and signer.
func TestFailureModesFixtureIsWhatTheProducersSign(t *testing.T) {
	doc := buildFailureFixture(t)
	for _, m := range doc.Messages {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(m.Signature, signalpub.SignatureScheme+":"))
		if err != nil || len(raw) == 0 || m.KeyID != "sign-test" {
			t.Fatalf("%s: signature %q key %q", m.Name, m.Signature, m.KeyID)
		}
	}
	want, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if os.Getenv(envUpdateFixture) == "1" {
		if err := os.WriteFile(failureModesFixture, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(failureModesFixture)
	if err != nil {
		t.Fatalf("the shared fixture is required (%s=1 writes it): %v", envUpdateFixture, err)
	}
	if string(got) != string(want) {
		t.Fatalf("%s differs from what the producers sign; run with %s=1 and commit both sides", failureModesFixture, envUpdateFixture)
	}
}

// userText is the header text of fixture user n: its GUID, or empty for none.
func userText(n int64) string {
	if n == 0 {
		return ""
	}
	return objectids.UserIDFromTestNumber(uint64(n)).String()
}
