package auditexport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
)

var (
	oldKey = SigningKey{ID: "k1", Secret: []byte("old-secret-old-secret-old-secret-00"), Created: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	newKey = SigningKey{ID: "k2", Secret: []byte("new-secret-new-secret-new-secret-11"), Created: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}
)

// receiver adapts the shared exporttest.WebhookReceiver to the handler shape the
// webhook tests use: ServeHTTP, script, delivered, refuse and requests.
type receiver struct {
	*exporttest.WebhookReceiver
}

func newReceiver(t *testing.T, keys ...SigningKey) *receiver {
	local := make([]exporttest.SigningKey, len(keys))
	for i, k := range keys {
		local[i] = exporttest.SigningKey{ID: k.ID, Secret: k.Secret, Created: k.Created}
	}
	return &receiver{exporttest.NewWebhookReceiver(t, local...)}
}

func (r *receiver) script(codes ...int) { r.SetStatus(codes...) }

func (r *receiver) delivered(id string) int { return r.Delivered(id) }

func (r *receiver) refuse(id string, code int) { r.Refusals()[id] = code }

func (r *receiver) keyIDs() []string { return r.KeyIDs() }

func (r *receiver) requestCount() int { return r.Requests() }

func testEvents(n int, from int) []Event {
	at := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	events := make([]Event, n)
	for i := range events {
		events[i] = FromAuditRow(AuditRow{ID: int64(from + i), Timestamp: at, UserGUID: ptr(objectids.UserIDFromTestNumber(1)), EventType: "api", Action: "GET /x"})
	}
	return events
}

func allowLoopback(t *testing.T) *http.Client {
	t.Helper()
	allowlist, err := egress.ParseAllowlist([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Transport: egress.New(allowlist).RoundTripper(), Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func fixedKeys(keys ...SigningKey) KeySource {
	return func() ([]SigningKey, error) { return keys, nil }
}

func newTestWebhook(t *testing.T, url string, keys KeySource, tweak func(*WebhookConfig)) *WebhookSink {
	t.Helper()
	cfg := WebhookConfig{
		URL: url, Keys: keys, Client: allowLoopback(t), BatchSize: 100, MaxAttempts: 3,
		Sleep: func(context.Context, time.Duration) error { return nil },
	}
	if tweak != nil {
		tweak(&cfg)
	}
	sink, err := NewWebhookSink(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return sink
}

func TestWebhookSignsWithNewestKeyAndReceiverVerifiesBoth(t *testing.T) {
	rcv := newReceiver(t, oldKey, newKey)
	srv := httptest.NewServer(rcv)
	defer srv.Close()

	// The key file lists the retiring key first; the newest still signs.
	sink := newTestWebhook(t, srv.URL, fixedKeys(oldKey, newKey), nil)
	events := testEvents(3, 1)
	if err := sink.Send(context.Background(), events); err != nil {
		t.Fatalf("send: %v", err)
	}
	for _, e := range events {
		if rcv.delivered(e.EventID) != 1 {
			t.Fatalf("event %s delivered %d times", e.EventID, rcv.delivered(e.EventID))
		}
	}
	if rcv.keyIDs()[0] != "k2" {
		t.Fatalf("signed with key %q, want the newest (k2)", rcv.keyIDs()[0])
	}

	// A receiver that has only the retired key rejects the new signature, and
	// one that has only the new key accepts it: rotation order is receiver
	// first, then Elitea.
	onlyOld := httptest.NewServer(newReceiver(t, oldKey))
	defer onlyOld.Close()
	if err := newTestWebhook(t, onlyOld.URL, fixedKeys(newKey), nil).Send(context.Background(), events); err == nil {
		t.Fatal("a receiver without the new key accepted it")
	}
	// Rolling back is one edit: with only the old key, the old key signs.
	if err := newTestWebhook(t, onlyOld.URL, fixedKeys(oldKey), nil).Send(context.Background(), events); err != nil {
		t.Fatalf("rollback to the old key: %v", err)
	}
}

func TestWebhookSignatureCoversTimestampAndBody(t *testing.T) {
	body := []byte(`{"a":1}`)
	at := time.Unix(1_800_000_000, 0)
	sig := Sign(newKey.Secret, at, body)
	if SignatureHeader(newKey.Secret, at, body) != fmt.Sprintf("t=1800000000,v1=%s", sig) {
		t.Fatal("header format")
	}
	if sig == Sign(newKey.Secret, at.Add(time.Second), body) {
		t.Fatal("timestamp is not covered")
	}
	if sig == Sign(newKey.Secret, at, []byte(`{"a":2}`)) {
		t.Fatal("body is not covered")
	}
	if sig == Sign(oldKey.Secret, at, body) {
		t.Fatal("key is not covered")
	}
}

func TestWebhookRetriesTransientFailuresWithinASend(t *testing.T) {
	rcv := newReceiver(t, newKey)
	rcv.script(http.StatusServiceUnavailable, http.StatusTooManyRequests)
	srv := httptest.NewServer(rcv)
	defer srv.Close()
	var slept []time.Duration
	sink := newTestWebhook(t, srv.URL, fixedKeys(newKey), func(c *WebhookConfig) {
		c.Sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	})
	events := testEvents(2, 1)
	if err := sink.Send(context.Background(), events); err != nil {
		t.Fatalf("send after two transient failures: %v", err)
	}
	if rcv.requestCount() != 3 || len(slept) != 2 {
		t.Fatalf("requests = %d, sleeps = %d; want 3 and 2", rcv.requestCount(), len(slept))
	}
	if slept[0] > 250*time.Millisecond || slept[1] > 500*time.Millisecond || slept[0] <= 0 {
		t.Fatalf("backoff out of the jittered exponential bounds: %v", slept)
	}
}

func TestWebhookGivesUpAfterMaxAttemptsAndKeepsEventPending(t *testing.T) {
	rcv := newReceiver(t, newKey)
	rcv.script(500, 500, 500, 500)
	srv := httptest.NewServer(rcv)
	defer srv.Close()
	sink := newTestWebhook(t, srv.URL, fixedKeys(newKey), nil)
	err := sink.Send(context.Background(), testEvents(1, 1))
	if err == nil {
		t.Fatal("exhausted retries must return an error so the relay does not acknowledge")
	}
	var permanent *PermanentError
	if errors.As(err, &permanent) {
		t.Fatal("a 500 is transient")
	}
	if rcv.requestCount() != 3 {
		t.Fatalf("requests = %d, want MaxAttempts", rcv.requestCount())
	}
}

func TestWebhookTreatsAuthAndRedirectFailuresAsTransient(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusFound} {
		rcv := newReceiver(t, newKey)
		rcv.script(code, code, code)
		srv := httptest.NewServer(rcv)
		err := newTestWebhook(t, srv.URL, fixedKeys(newKey), nil).Send(context.Background(), testEvents(1, 1))
		srv.Close()
		var permanent *PermanentError
		if err == nil || errors.As(err, &permanent) {
			t.Fatalf("status %d: err = %v; a wrong key or URL must wait and alert, not dead-letter evidence", code, err)
		}
	}
}

func TestWebhookDefaultGuardRefusesLoopbackAndPrivateReceivers(t *testing.T) {
	rcv := newReceiver(t, newKey)
	srv := httptest.NewServer(rcv)
	defer srv.Close()
	client := &http.Client{Transport: egress.New(nil).RoundTripper(), Timeout: 2 * time.Second}
	sink := newTestWebhook(t, srv.URL, fixedKeys(newKey), func(c *WebhookConfig) { c.Client = client })
	if err := sink.Send(context.Background(), testEvents(1, 1)); err == nil {
		t.Fatal("a loopback receiver was reached without an allowlist entry")
	}
	if rcv.requestCount() != 0 {
		t.Fatal("the request left the process")
	}
}

func TestWebhookRefusesRedirects(t *testing.T) {
	target := newReceiver(t, newKey)
	dest := httptest.NewServer(target)
	defer dest.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dest.URL, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	if err := newTestWebhook(t, redirector.URL, fixedKeys(newKey), nil).Send(context.Background(), testEvents(1, 1)); err == nil {
		t.Fatal("a redirect was treated as delivery")
	}
	if target.Requests() != 0 {
		t.Fatal("the signed body followed a redirect")
	}
}

func TestWebhookSplitsLargeBatches(t *testing.T) {
	rcv := newReceiver(t, newKey)
	srv := httptest.NewServer(rcv)
	defer srv.Close()
	sink := newTestWebhook(t, srv.URL, fixedKeys(newKey), func(c *WebhookConfig) { c.BatchSize = 2 })
	if err := sink.Send(context.Background(), testEvents(5, 1)); err != nil {
		t.Fatal(err)
	}
	if rcv.requestCount() != 3 {
		t.Fatalf("requests = %d, want 3 POSTs for 5 events at 2 per batch", rcv.requestCount())
	}
}

type memoryDeadLetters struct {
	mu      sync.Mutex
	records []string
	fail    bool
}

func (m *memoryDeadLetters) RecordDeadLetters(_ context.Context, sink string, events []Event, _ string, attempts int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("store down")
	}
	for _, e := range events {
		m.records = append(m.records, fmt.Sprintf("%s/%s/%d", sink, e.Ref(), attempts))
	}
	return nil
}

func TestWebhookSplitsARefusedBatchAndDeliversTheNeighbours(t *testing.T) {
	for _, code := range []int{http.StatusRequestEntityTooLarge, http.StatusBadRequest, http.StatusUnprocessableEntity} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			rcv := newReceiver(t, newKey)
			events := testEvents(10, 1)
			bad := events[6]
			rcv.refuse(bad.EventID, code)
			srv := httptest.NewServer(rcv)
			defer srv.Close()
			sink := newTestWebhook(t, srv.URL, fixedKeys(newKey), nil)

			err := sink.Send(context.Background(), events)
			var permanent *PermanentError
			if !errors.As(err, &permanent) || len(permanent.Events) != 1 || permanent.Events[0].EventID != bad.EventID {
				t.Fatalf("err = %v; want a permanent rejection naming only the bad event", err)
			}
			if got := settledCount(err, len(events)); got != 6 {
				t.Fatalf("settled = %d, want the 6 events before the bad one", got)
			}
			for i, e := range events {
				want := 0
				if i < 6 {
					want = 1
				}
				if rcv.delivered(e.EventID) != want {
					t.Fatalf("event %d delivered %d times, want %d", i, rcv.delivered(e.EventID), want)
				}
			}
		})
	}
}

// offerLikeTheRelay offers the events from a position that advances by the
// settled count, the way the audit_events relay does, for a number of passes.
func offerLikeTheRelay(sink Sink, events []Event, passes int) (next int) {
	for pass := 0; pass < passes && next < len(events); pass++ {
		err := sink.Send(context.Background(), events[next:])
		next += settledCount(err, len(events)-next)
	}
	return next
}

func TestPipelineDeadLettersOnlyTheRefusedEventAndDeliversItsNeighbours(t *testing.T) {
	rcv := newReceiver(t, newKey)
	events := testEvents(10, 10)
	bad := events[4]
	rcv.refuse(bad.EventID, http.StatusRequestEntityTooLarge)
	srv := httptest.NewServer(rcv)
	defer srv.Close()
	metrics := NewMetrics()
	store := &memoryDeadLetters{}
	sink := Wrap(newTestWebhook(t, srv.URL, fixedKeys(newKey), nil), PipelineConfig{
		Metrics: metrics, DeadLetters: store, MaxPermanentAttempts: 3, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	if next := offerLikeTheRelay(sink, events, 2); next != 4 {
		t.Fatalf("after 2 passes position = %d; the refused event must hold the position before the limit", next)
	}
	if len(store.records) != 0 {
		t.Fatalf("dead-lettered before the limit: %v", store.records)
	}
	if next := offerLikeTheRelay(sink, events[4:], 1); next != 6 {
		t.Fatalf("third pass settled %d of the remaining 6; want all (the refused one dead-lettered)", next)
	}
	if len(store.records) != 1 || store.records[0] != "webhook/admin_audit:14/3" {
		t.Fatalf("dead letters = %v; only the refused event", store.records)
	}
	for _, e := range events {
		want := 1
		if e.EventID == bad.EventID {
			want = 0
		}
		if rcv.delivered(e.EventID) != want {
			t.Fatalf("event %s delivered %d times, want %d", e.Ref(), rcv.delivered(e.EventID), want)
		}
	}
	if got := metrics.DeadLettered("webhook", SourceAdminAudit); got != 1 {
		t.Fatalf("dead_lettered metric = %d, want 1", got)
	}
	if got := metrics.Delivered("webhook", SourceAdminAudit); got != 9 {
		t.Fatalf("delivered metric = %d, want 9", got)
	}
	if got := metrics.Failed("webhook", "permanent"); got != 3 {
		t.Fatalf("failed{permanent} = %d, want 3", got)
	}
	var text strings.Builder
	_ = metrics.WriteText(&text)
	if !strings.Contains(text.String(), `elitea_audit_export_dead_lettered_total{sink="webhook",source="admin_audit"} 1`) {
		t.Fatalf("exposition lacks the dead letter series:\n%s", text.String())
	}
}

func TestPipelineCountsRefusalsPerEventNotPerBatch(t *testing.T) {
	rcv := newReceiver(t, newKey)
	events := testEvents(6, 1)
	rcv.refuse(events[2].EventID, http.StatusBadRequest)
	srv := httptest.NewServer(rcv)
	defer srv.Close()
	store := &memoryDeadLetters{}
	sink := Wrap(newTestWebhook(t, srv.URL, fixedKeys(newKey), nil), PipelineConfig{
		Metrics: NewMetrics(), DeadLetters: store, MaxPermanentAttempts: 3, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	// The batch behind the refused event grows between passes; the count
	// still belongs to the refused event.
	for _, upTo := range []int{4, 5, 6} {
		_ = sink.Send(context.Background(), events[2:upTo])
	}
	if len(store.records) != 1 || store.records[0] != "webhook/admin_audit:3/3" {
		t.Fatalf("dead letters = %v", store.records)
	}
}

func TestPipelineKeepsBatchPendingWhenDeadLetterCannotBeRecorded(t *testing.T) {
	rcv := newReceiver(t, newKey)
	rcv.script(422, 422)
	srv := httptest.NewServer(rcv)
	defer srv.Close()
	sink := Wrap(newTestWebhook(t, srv.URL, fixedKeys(newKey), nil), PipelineConfig{
		Metrics: NewMetrics(), DeadLetters: &memoryDeadLetters{fail: true}, MaxPermanentAttempts: 2,
	})
	events := testEvents(1, 1)
	_ = sink.Send(context.Background(), events)
	if err := sink.Send(context.Background(), events); err == nil {
		t.Fatal("acknowledged a batch whose dead letter was not recorded")
	}
}

// TestKillingAndRestoringTheReceiverLosesNothing is the issue's acceptance
// test: a receiver that is down while events keep arriving, then comes back,
// receives every event at least once, and nothing is dead-lettered.
func TestKillingAndRestoringTheReceiverLosesNothing(t *testing.T) {
	rcv := newReceiver(t, newKey)
	var mu sync.Mutex
	down := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		isDown := down
		mu.Unlock()
		if isDown {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		rcv.ServeHTTP(w, r)
	}))
	defer srv.Close()

	metrics := NewMetrics()
	store := &memoryDeadLetters{}
	sink := Wrap(newTestWebhook(t, srv.URL, fixedKeys(newKey), nil), PipelineConfig{
		Metrics: metrics, DeadLetters: store, MaxPermanentAttempts: 2,
	})

	// What the relay does: offer the oldest undelivered batch until it is
	// acknowledged, then move on.
	all := testEvents(30, 1)
	next := 0
	offer := func() bool {
		batch := all[next:min(next+10, len(all))]
		if err := sink.Send(context.Background(), batch); err != nil {
			return false
		}
		next += len(batch)
		return true
	}

	if !offer() {
		t.Fatal("healthy receiver refused")
	}
	mu.Lock()
	down = true
	mu.Unlock()
	for i := 0; i < 20; i++ { // a long outage: far more passes than any attempt limit
		if offer() {
			t.Fatal("a batch was acknowledged while the receiver was down")
		}
	}
	mu.Lock()
	down = false
	mu.Unlock()
	for next < len(all) {
		if !offer() {
			t.Fatal("receiver restored but delivery failed")
		}
	}
	for _, e := range all {
		if rcv.delivered(e.EventID) < 1 {
			t.Fatalf("event %s was lost", e.Ref())
		}
	}
	if len(store.records) != 0 {
		t.Fatalf("an outage dead-lettered %v", store.records)
	}
	if got := metrics.Failed("webhook", "transient"); got < 20 {
		t.Fatalf("failed{transient} = %d, want the outage counted", got)
	}
}

func TestFanoutDoesNotResendToHealthySink(t *testing.T) {
	healthy := &countingSink{name: "a", got: map[string]int{}}
	flaky := &countingSink{name: "b", failFirst: 3, got: map[string]int{}}
	metrics := NewMetrics()
	fan := Fanout{Wrap(healthy, PipelineConfig{Metrics: metrics}), Wrap(flaky, PipelineConfig{Metrics: metrics})}
	all := testEvents(8, 1)
	// The security relay re-offers its pending head, and the head grows while
	// one sink is down.
	for _, upTo := range []int{2, 4, 6, 8} {
		_ = fan.Send(context.Background(), all[:upTo])
	}
	for _, e := range all {
		if healthy.got[e.EventID] != 1 {
			t.Fatalf("healthy sink received %s %d times, want once", e.Ref(), healthy.got[e.EventID])
		}
		if flaky.got[e.EventID] != 1 {
			t.Fatalf("flaky sink received %s %d times after recovering, want once", e.Ref(), flaky.got[e.EventID])
		}
	}
	if err := fan.Send(context.Background(), all); err != nil {
		t.Fatalf("everything is settled: %v", err)
	}
	if healthy.calls != 4 || flaky.calls != 4 {
		t.Fatalf("calls healthy=%d flaky=%d; a fully settled batch is not sent again", healthy.calls, flaky.calls)
	}
}

type countingSink struct {
	name      string
	calls     int
	failFirst int
	got       map[string]int
}

func (c *countingSink) Name() string { return c.name }
func (c *countingSink) Send(_ context.Context, events []Event) error {
	c.calls++
	if c.calls <= c.failFirst {
		return errors.New("down")
	}
	for _, e := range events {
		if c.got != nil {
			c.got[e.EventID]++
		}
	}
	return nil
}

// --- Static header authentication (E4.4, #2391) ---

func newHeaderWebhook(t *testing.T, url, mode string, hdrs []StaticHeader, tweak func(*WebhookConfig)) *WebhookSink {
	t.Helper()
	auth, err := WebhookAuthenticators(mode, WebhookCredentials{Keys: fixedKeys(newKey), Headers: FixedStaticHeaders(hdrs)})
	if err != nil {
		t.Fatal(err)
	}
	return newTestWebhook(t, url, nil, func(c *WebhookConfig) {
		c.Authenticators = auth
		if tweak != nil {
			tweak(c)
		}
	})
}

// A mock intake that needs an API key header accepts the batch; without
// the header, or with another value, it refuses it.
func TestWebhookStaticHeaderReachesAnIntakeThatNeedsAnAPIKey(t *testing.T) {
	rcv := exporttest.NewWebhookReceiver(t)
	rcv.AcceptUnsigned()
	rcv.RequireHeader("DD-API-KEY", headerSecret)
	events := testEvents(3, 1)
	if err := newHeaderWebhook(t, rcv.URL(), AuthModeStaticHeader, headers("DD-API-KEY", headerSecret), nil).Send(context.Background(), events); err != nil {
		t.Fatalf("send: %v", err)
	}
	for _, e := range events {
		if rcv.Delivered(e.EventID) != 1 {
			t.Fatalf("event %s not delivered", e.EventID)
		}
	}
	got := rcv.Headers()[0]
	if got.Get(HeaderSignature) != "" || got.Get(HeaderKeyID) != "" {
		t.Fatal("the static_header mode signed the body")
	}
	if err := newHeaderWebhook(t, rcv.URL(), AuthModeStaticHeader, headers("DD-API-KEY", "wrong"), nil).Send(context.Background(), events); err == nil {
		t.Fatal("a wrong API key was accepted")
	}
}

// A mock intake that needs two headers (the Google SecOps webhook feed
// shape: an API key and a feed secret) accepts the batch, in ndjson.
func TestWebhookStaticHeadersReachTheSecOpsFeedShape(t *testing.T) {
	rcv := exporttest.NewWebhookReceiver(t)
	rcv.AcceptUnsigned()
	rcv.RequireHeader("X-goog-api-key", "key-"+headerSecret)
	rcv.RequireHeader("X-Webhook-Access-Key", "feed-"+headerSecret)
	hdrs := headers("X-goog-api-key", "key-"+headerSecret, "X-Webhook-Access-Key", "feed-"+headerSecret)
	events := testEvents(4, 1)
	sink := newHeaderWebhook(t, rcv.URL(), AuthModeStaticHeader, hdrs, func(c *WebhookConfig) { c.Framing = FramingNDJSON })
	if err := sink.Send(context.Background(), events); err != nil {
		t.Fatalf("send: %v", err)
	}
	if len(rcv.Received()) != 4 || rcv.Batches()[0].Framing != exporttest.FramingNDJSON {
		t.Fatalf("received %v in %q", rcv.Received(), rcv.Batches()[0].Framing)
	}
	// Only one header: refused.
	if err := newHeaderWebhook(t, rcv.URL(), AuthModeStaticHeader, hdrs[:1], func(c *WebhookConfig) { c.Framing = FramingNDJSON }).Send(context.Background(), events); err == nil {
		t.Fatal("one of two headers was accepted")
	}
}

// static_header_hmac sends both: a receiver may check both.
func TestWebhookStaticHeaderAndHMACTogether(t *testing.T) {
	rcv := exporttest.NewWebhookReceiver(t, exporttest.SigningKey{ID: newKey.ID, Secret: newKey.Secret, Created: newKey.Created})
	rcv.RequireHeader("Authorization", "Bearer "+headerSecret)
	sink := newHeaderWebhook(t, rcv.URL(), AuthModeStaticHeaderHMAC, headers("Authorization", "Bearer "+headerSecret), nil)
	if err := sink.Send(context.Background(), testEvents(2, 1)); err != nil {
		t.Fatalf("send: %v", err)
	}
	if rcv.KeyIDs()[0] != newKey.ID {
		t.Fatal("the signature is missing")
	}
	// Static headers alone fail a receiver that checks the signature.
	if err := newHeaderWebhook(t, rcv.URL(), AuthModeStaticHeader, headers("Authorization", "Bearer "+headerSecret), nil).Send(context.Background(), testEvents(1, 9)); err == nil {
		t.Fatal("an unsigned body passed the signature check")
	}
}

// echoingTransport fails with an error that quotes every request header, as
// a careless proxy or transport might.
type echoingTransport struct{}

func (echoingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	var parts []string
	for name, values := range r.Header {
		parts = append(parts, name+"="+strings.Join(values, ","))
	}
	return nil, fmt.Errorf("proxy refused %s", strings.Join(parts, ";"))
}

// reasonDeadLetters keeps everything a dead letter stores.
type reasonDeadLetters struct {
	mu   sync.Mutex
	rows []string
}

func (r *reasonDeadLetters) RecordDeadLetters(_ context.Context, sink string, events []Event, reason string, attempts int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range events {
		body, _ := json.Marshal(e)
		r.rows = append(r.rows, fmt.Sprintf("%s|%s|%d|%s", sink, reason, attempts, body))
	}
	return nil
}

// No header value ever appears in a log or an error: over a refused request
// (401), a transport failure (a closed receiver, and a transport whose
// error quotes the headers) and a malformed batch (dead-lettered), the
// captured logs, the returned errors and the dead letter are searched.
func TestWebhookNeverLogsOrReturnsAHeaderValue(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	hdrs := headers("DD-API-KEY", headerSecret, "X-Feed-Secret", "feed-"+headerSecret)
	var errs []string
	check := func(label string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: no error", label)
		}
		logger.Error("auditexport: send failed", "err", err)
		errs = append(errs, fmt.Sprintf("%v %+v %#v", err, err, err))
	}

	// 401: the intake refuses the key.
	refusing := exporttest.NewWebhookReceiver(t)
	refusing.AcceptUnsigned()
	refusing.RequireHeader("DD-API-KEY", "another-key")
	check("401", Wrap(newHeaderWebhook(t, refusing.URL(), AuthModeStaticHeader, hdrs, nil), PipelineConfig{Logger: logger}).Send(context.Background(), testEvents(1, 1)))

	// A closed receiver.
	closed := httptest.NewServer(http.NotFoundHandler())
	url := closed.URL
	closed.Close()
	check("closed", newHeaderWebhook(t, url, AuthModeStaticHeaderHMAC, hdrs, nil).Send(context.Background(), testEvents(1, 1)))

	// A transport whose error quotes the headers.
	check("echo", newHeaderWebhook(t, "https://intake.invalid/", AuthModeStaticHeader, hdrs, func(c *WebhookConfig) {
		c.Client = &http.Client{Transport: echoingTransport{}}
	}).Send(context.Background(), testEvents(1, 1)))

	// A malformed batch: refused on its own, dead-lettered after the bound.
	malformed := exporttest.NewWebhookReceiver(t)
	malformed.AcceptUnsigned()
	events := testEvents(1, 1)
	malformed.Refusals()[events[0].EventID] = http.StatusUnprocessableEntity
	store := &reasonDeadLetters{}
	sink := Wrap(newHeaderWebhook(t, malformed.URL(), AuthModeStaticHeader, hdrs, nil), PipelineConfig{
		Metrics: NewMetrics(), DeadLetters: store, MaxPermanentAttempts: 2, Logger: logger,
	})
	check("422", sink.Send(context.Background(), events))
	if err := sink.Send(context.Background(), events); err != nil {
		t.Fatalf("the dead-lettered event is settled: %v", err)
	}
	if len(store.rows) != 1 {
		t.Fatalf("dead letters = %v", store.rows)
	}

	everything := logs.String() + strings.Join(errs, "\n") + strings.Join(store.rows, "\n")
	if strings.Contains(everything, headerSecret) {
		t.Fatalf("a header value leaked:\n%s", everything)
	}
	if !strings.Contains(strings.Join(errs, "\n"), "[redacted]") {
		t.Fatalf("the echoing transport's error was not scrubbed: %v", errs)
	}
}

// The hmac mode is unchanged on the wire: the envelope body is the bytes
// json.Marshal gave before E4.4, and the request carries the same headers.
func TestWebhookHMACModeBodyAndHeadersAreUnchanged(t *testing.T) {
	var (
		body []byte
		got  http.Header
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		got = r.Header.Clone()
	}))
	defer srv.Close()
	at := time.Unix(1_800_000_000, 0)
	events := testEvents(3, 1)
	sink := newTestWebhook(t, srv.URL, fixedKeys(newKey), func(c *WebhookConfig) { c.Now = func() time.Time { return at } })
	if err := sink.Send(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(webhookBody{Schema: SchemaVersion, BatchID: batchKey(events), Events: events})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, want) {
		t.Fatalf("the envelope bytes changed:\n got %s\nwant %s", body, want)
	}
	for name, value := range map[string]string{
		"Content-Type": "application/json", "User-Agent": "elitea-audit-export/1",
		HeaderSignature: SignatureHeader(newKey.Secret, at, want), HeaderKeyID: newKey.ID,
		HeaderDelivery: batchKey(events), HeaderSchema: SchemaVersion,
	} {
		if got.Get(name) != value {
			t.Fatalf("%s = %q, want %q", name, got.Get(name), value)
		}
	}
	if got.Get(HeaderBatchID) != "" {
		t.Fatal("the envelope carries the batch id in the body, not in a header")
	}
}

// --- Body framing, byte limit and Retry-After (E4.1c, #2661) ---

// One batch in each framing parses at the intake as an object, an array and
// newline-separated objects, and the signature verifies over the exact
// received bytes of each (the receiver checks it before it parses).
func TestWebhookFramingsParseAndVerifyOverTheExactBytes(t *testing.T) {
	for _, tc := range []struct {
		framing, contentType string
		check                func(t *testing.T, body []byte)
	}{
		{FramingEnvelope, "application/json", func(t *testing.T, body []byte) {
			var b map[string]json.RawMessage
			if err := json.Unmarshal(body, &b); err != nil || b["events"] == nil || b["batch_id"] == nil {
				t.Fatalf("not an envelope: %s", body)
			}
		}},
		{FramingJSONArray, "application/json", func(t *testing.T, body []byte) {
			var a []map[string]any
			if err := json.Unmarshal(body, &a); err != nil || len(a) != 3 {
				t.Fatalf("not an array of 3: %s", body)
			}
		}},
		{FramingNDJSON, "application/x-ndjson", func(t *testing.T, body []byte) {
			lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
			if len(lines) != 3 || !strings.HasSuffix(string(body), "\n") {
				t.Fatalf("not 3 lines: %q", body)
			}
			for _, l := range lines {
				var e map[string]any
				if err := json.Unmarshal([]byte(l), &e); err != nil {
					t.Fatalf("line is not an object: %q", l)
				}
			}
		}},
	} {
		t.Run(tc.framing, func(t *testing.T) {
			rcv := newReceiver(t, newKey)
			srv := httptest.NewServer(rcv)
			defer srv.Close()
			at := time.Now()
			events := testEvents(3, 1)
			sink := newTestWebhook(t, srv.URL, fixedKeys(newKey), func(c *WebhookConfig) {
				c.Framing = tc.framing
				c.Now = func() time.Time { return at }
			})
			if err := sink.Send(context.Background(), events); err != nil {
				t.Fatalf("send: %v", err)
			}
			batches := rcv.Batches()
			if len(batches) != 1 || batches[0].Framing != tc.framing || len(batches[0].Events) != 3 {
				t.Fatalf("batches = %+v", batches)
			}
			b := batches[0]
			if b.Headers.Get(HeaderSignature) != SignatureHeader(newKey.Secret, at, b.Body) {
				t.Fatal("the signature does not cover the received bytes")
			}
			if b.Headers.Get("Content-Type") != tc.contentType {
				t.Fatalf("Content-Type = %q", b.Headers.Get("Content-Type"))
			}
			if b.BatchID != batchKey(events) || b.Headers.Get(HeaderDelivery) != b.BatchID {
				t.Fatalf("batch id %q", b.BatchID)
			}
			if tc.framing != FramingEnvelope && b.Headers.Get(HeaderBatchID) != b.BatchID {
				t.Fatalf("%s carries no %s", tc.framing, HeaderBatchID)
			}
			tc.check(t, b.Body)
		})
	}
}

// bigEvents are events of about size bytes of body each.
func bigEvents(n, from, size int) []Event {
	events := testEvents(n, from)
	for i := range events {
		events[i].Details = map[string]any{"pad": strings.Repeat("x", size)}
	}
	return events
}

// A batch over the byte limit is split, and every part is delivered, in
// order, each under the limit, in every framing.
func TestWebhookSplitsABatchOverTheByteLimitInOrder(t *testing.T) {
	for _, framing := range []string{FramingEnvelope, FramingJSONArray, FramingNDJSON} {
		t.Run(framing, func(t *testing.T) {
			rcv := newReceiver(t, newKey)
			srv := httptest.NewServer(rcv)
			defer srv.Close()
			events := bigEvents(10, 1, 5000)
			sink := newTestWebhook(t, srv.URL, fixedKeys(newKey), func(c *WebhookConfig) {
				c.Framing = framing
				c.MaxBatchBytes = MinMaxBatchBytes
			})
			if err := sink.Send(context.Background(), events); err != nil {
				t.Fatalf("send: %v", err)
			}
			batches := rcv.Batches()
			if len(batches) < 4 {
				t.Fatalf("%d parts for 10 events of 5 KB under 16 KiB", len(batches))
			}
			var order []string
			for _, b := range batches {
				if len(b.Body) > MinMaxBatchBytes {
					t.Fatalf("a part of %d bytes passes the limit", len(b.Body))
				}
				for _, e := range b.Events {
					order = append(order, e.EventID)
				}
			}
			for i, e := range events {
				if order[i] != e.EventID {
					t.Fatalf("event %d out of order", i)
				}
			}
		})
	}
}

// The Size of every framing is the length Write gives.
func TestWebhookFramingSizeMatchesTheWrittenBody(t *testing.T) {
	encoded := [][]byte{[]byte(`{"a":1}`), []byte(`{"b":"two"}`), []byte(`{}`)}
	for name, f := range webhookFramings {
		for n := 0; n <= len(encoded); n++ {
			total := 0
			for _, e := range encoded[:n] {
				total += len(e)
			}
			if got, want := len(f.Write(batchKey(nil), encoded[:n])), f.Size(n, total); got != want {
				t.Fatalf("%s with %d events: wrote %d bytes, Size says %d", name, n, got, want)
			}
		}
	}
}

// A single event over the limit is refused as that event alone, without a
// request, and dead-lettered after the bound; its neighbours are delivered.
func TestWebhookRefusesAnEventOverTheLimitAloneAndDeadLettersIt(t *testing.T) {
	rcv := newReceiver(t, newKey)
	srv := httptest.NewServer(rcv)
	defer srv.Close()
	events := testEvents(5, 20)
	events[2].Details = map[string]any{"pad": strings.Repeat("x", MinMaxBatchBytes)}
	raw := newTestWebhook(t, srv.URL, fixedKeys(newKey), func(c *WebhookConfig) { c.MaxBatchBytes = MinMaxBatchBytes })

	err := raw.Send(context.Background(), events)
	var permanent *PermanentError
	if !errors.As(err, &permanent) || len(permanent.Events) != 1 || permanent.Events[0].EventID != events[2].EventID {
		t.Fatalf("err = %v; want a permanent refusal of the large event alone", err)
	}
	if settledCount(err, len(events)) != 2 || !strings.Contains(err.Error(), "byte limit") {
		t.Fatalf("settled %d, err %v", settledCount(err, len(events)), err)
	}
	if rcv.Delivered(events[2].EventID) != 0 {
		t.Fatal("the oversized event was sent")
	}

	store := &memoryDeadLetters{}
	sink := Wrap(raw, PipelineConfig{Metrics: NewMetrics(), DeadLetters: store, MaxPermanentAttempts: 3, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	next := offerLikeTheRelay(sink, events, 4)
	if next != len(events) {
		t.Fatalf("position %d; the dead-lettered event is settled and the rest delivered", next)
	}
	if len(store.records) != 1 || store.records[0] != "webhook/admin_audit:22/3" {
		t.Fatalf("dead letters = %v", store.records)
	}
	for i, e := range events {
		got := rcv.Delivered(e.EventID)
		if (i == 2 && got != 0) || (i != 2 && got < 1) {
			t.Fatalf("event %d delivered %d times", i, got)
		}
	}
}

// fakeClock is an injected clock whose Sleep advances it.
type fakeClock struct {
	mu    sync.Mutex
	now   time.Time
	slept []time.Duration
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *fakeClock) Sleep(_ context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.slept = append(c.slept, d)
	c.now = c.now.Add(d)
	return nil
}

// A 429 with Retry-After: 2 is waited for (injected clock, no real sleep),
// in place of the backoff; no event is lost and nothing is dead-lettered.
func TestWebhookHonoursRetryAfterOnA429(t *testing.T) {
	for _, code := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			rcv := exporttest.NewWebhookReceiver(t, exporttest.SigningKey{ID: newKey.ID, Secret: newKey.Secret, Created: newKey.Created})
			rcv.SetStatus(code)
			rcv.SetRetryAfter("2")
			clock := &fakeClock{now: time.Now()}
			store := &memoryDeadLetters{}
			events := testEvents(3, 1)
			sink := Wrap(newTestWebhook(t, rcv.URL(), fixedKeys(newKey), func(c *WebhookConfig) {
				c.Now, c.Sleep = clock.Now, clock.Sleep
			}), PipelineConfig{Metrics: NewMetrics(), DeadLetters: store, MaxPermanentAttempts: 1})
			if err := sink.Send(context.Background(), events); err != nil {
				t.Fatalf("send: %v", err)
			}
			if len(clock.slept) != 1 || clock.slept[0] != 2*time.Second {
				t.Fatalf("slept %v; want exactly the 2 s the receiver asked for", clock.slept)
			}
			for _, e := range events {
				if rcv.Delivered(e.EventID) != 1 {
					t.Fatalf("event %s lost", e.EventID)
				}
			}
			if len(store.records) != 0 {
				t.Fatalf("dead-lettered %v", store.records)
			}
		})
	}
}

// A Retry-After past the send's deadline is not slept through: the Send
// fails transiently at once, the batch stays pending, and no request leaves
// before the wait is over, also in the next Send.
func TestWebhookRetryAfterPastTheDeadlineKeepsTheBatchPending(t *testing.T) {
	rcv := exporttest.NewWebhookReceiver(t, exporttest.SigningKey{ID: newKey.ID, Secret: newKey.Secret, Created: newKey.Created})
	rcv.SetStatus(http.StatusTooManyRequests)
	rcv.SetRetryAfter("120")
	clock := &fakeClock{now: time.Now()}
	sink := newTestWebhook(t, rcv.URL(), fixedKeys(newKey), func(c *WebhookConfig) { c.Now, c.Sleep = clock.Now, clock.Sleep })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := sink.Send(ctx, testEvents(1, 1))
	var permanent *PermanentError
	if err == nil || errors.As(err, &permanent) || !errors.Is(err, errRetryAfterPending) {
		t.Fatalf("err = %v; want a transient pending error", err)
	}
	if len(clock.slept) != 0 || rcv.Requests() != 1 {
		t.Fatalf("slept %v, requests %d", clock.slept, rcv.Requests())
	}
	if err := sink.Send(ctx, testEvents(1, 1)); !errors.Is(err, errRetryAfterPending) || rcv.Requests() != 1 {
		t.Fatalf("a request left before the wait was over: %v, %d requests", err, rcv.Requests())
	}
	clock.mu.Lock()
	clock.now = clock.now.Add(2 * time.Minute)
	clock.mu.Unlock()
	if err := sink.Send(ctx, testEvents(1, 1)); err != nil {
		t.Fatalf("after the wait: %v", err)
	}
}

func TestRetryAfterParsing(t *testing.T) {
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		value string
		want  time.Duration
		ok    bool
	}{
		{"2", 2 * time.Second, true},
		{" 7 ", 7 * time.Second, true},
		{"301", MaxRetryAfter, true},
		{"99999999999999999", MaxRetryAfter, true},
		{"99999999999999999999999", MaxRetryAfter, true},
		{now.Add(90 * time.Second).Format(http.TimeFormat), 90 * time.Second, true},
		{now.Add(time.Hour).Format(http.TimeFormat), MaxRetryAfter, true},
		{now.Add(-time.Minute).Format(http.TimeFormat), 0, false},
		{"0", 0, false},
		{"-3", 0, false},
		{"soon", 0, false},
		{"", 0, false},
	} {
		got, ok := retryAfter(tc.value, now)
		if got != tc.want || ok != tc.ok {
			t.Fatalf("retryAfter(%q) = %v, %v; want %v, %v", tc.value, got, ok, tc.want, tc.ok)
		}
	}
}

// An event whose label holds a newline is one line in ndjson.
func TestWebhookNDJSONKeepsAnEventWithANewlineOnOneLine(t *testing.T) {
	rcv := newReceiver(t, newKey)
	srv := httptest.NewServer(rcv)
	defer srv.Close()
	events := testEvents(3, 1)
	events[1].Details = map[string]any{"label": "first line\nsecond line\r\n"}
	events[1].Action = "POST /x\n/y"
	sink := newTestWebhook(t, srv.URL, fixedKeys(newKey), func(c *WebhookConfig) { c.Framing = FramingNDJSON })
	if err := sink.Send(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	body := rcv.Batches()[0].Body
	lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("%d lines for 3 events: %q", len(lines), body)
	}
	var e struct {
		Details map[string]string `json:"details"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &e); err != nil || e.Details["label"] != "first line\nsecond line\r\n" {
		t.Fatalf("the label did not survive: %v %q", err, lines[1])
	}
}

// The byte limit and the format are checked when the sink is built.
func TestNewWebhookSinkChecksFramingFormatAndLimit(t *testing.T) {
	base := WebhookConfig{URL: "https://x.invalid", Keys: fixedKeys(newKey), Client: &http.Client{}}
	for name, tweak := range map[string]func(*WebhookConfig){
		"framing":   func(c *WebhookConfig) { c.Framing = "xml" },
		"format":    func(c *WebhookConfig) { c.Format = "cef" },
		"low limit": func(c *WebhookConfig) { c.MaxBatchBytes = MinMaxBatchBytes - 1 },
		"high":      func(c *WebhookConfig) { c.MaxBatchBytes = MaxMaxBatchBytes + 1 },
		"no auth":   func(c *WebhookConfig) { c.Keys = nil },
	} {
		cfg := base
		tweak(&cfg)
		if _, err := NewWebhookSink(cfg); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	sink, err := NewWebhookSink(base)
	if err != nil || sink.cfg.MaxBatchBytes != DefaultMaxBatchBytes || sink.cfg.Framing != FramingEnvelope {
		t.Fatalf("defaults: %v %+v", err, sink)
	}
}

// An empty authenticator list is never an unauthenticated sink: it is the
// HMAC default, which needs keys. The caller's slice is not changed.
func TestNewWebhookSinkNeverSendsUnauthenticated(t *testing.T) {
	base := WebhookConfig{URL: "https://x.invalid", Client: &http.Client{}, Authenticators: []Authenticator{}}
	if _, err := NewWebhookSink(base); err == nil {
		t.Fatal("an empty authenticator list without keys was accepted")
	}
	base.Keys = fixedKeys(newKey)
	sink, err := NewWebhookSink(base)
	if err != nil || len(sink.cfg.Authenticators) != 1 {
		t.Fatalf("the HMAC default was not used: %v", err)
	}
	if _, ok := sink.cfg.Authenticators[0].(HMACAuthenticator); !ok {
		t.Fatal("the default is not the HMAC authenticator")
	}
	shared := []Authenticator{HMACAuthenticator{Keys: fixedKeys(newKey)}}
	at := time.Unix(1_800_000_000, 0)
	if _, err := NewWebhookSink(WebhookConfig{URL: "https://x.invalid", Client: &http.Client{}, Authenticators: shared, Now: func() time.Time { return at }}); err != nil {
		t.Fatal(err)
	}
	if shared[0].(HMACAuthenticator).Now != nil {
		t.Fatal("NewWebhookSink changed the caller's authenticator slice")
	}
}

// With no stated byte limit, an event larger than the default is sent in
// a request of its own, as before the limit existed: an upgrade does not
// dead-letter it. Its neighbours still go in parts under the default.
func TestWebhookDefaultLimitSendsAnOversizedEventAlone(t *testing.T) {
	rcv := newReceiver(t, newKey)
	srv := httptest.NewServer(rcv)
	defer srv.Close()
	events := testEvents(3, 1)
	events[1].Details = map[string]any{"pad": strings.Repeat("x", DefaultMaxBatchBytes)}
	sink := newTestWebhook(t, srv.URL, fixedKeys(newKey), nil)
	if err := sink.Send(context.Background(), events); err != nil {
		t.Fatalf("send: %v", err)
	}
	batches := rcv.Batches()
	if len(batches) != 3 || len(batches[1].Events) != 1 || batches[1].Events[0].EventID != events[1].EventID {
		t.Fatalf("%d requests; want the large event alone between its neighbours", len(batches))
	}
	for _, e := range events {
		if rcv.Delivered(e.EventID) != 1 {
			t.Fatalf("event %s not delivered", e.EventID)
		}
	}
}
