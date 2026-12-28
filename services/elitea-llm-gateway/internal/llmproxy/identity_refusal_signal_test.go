package llmproxy

// ADR-0058 E2.4c (#2362): every edge identity refusal writer publishes one
// access.authn_failed through refuseIdentity, folded per reason and client
// key per second on the volume stream; the answer is unchanged and never
// waits for the signal; no signal holds the signature, a header value or
// the secret.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

var edgeTestSecret = []byte("edge-identity-test-secret-0123456789")

// identityRefusalWriters are the five writers of the 403 "invalid identity
// signature": each must publish.
var identityRefusalWriters = []struct {
	name  string
	serve func(h *Handler, w http.ResponseWriter, r *http.Request)
}{
	{"buildContext", func(h *Handler, w http.ResponseWriter, r *http.Request) { h.buildContext(w, r, false) }},
	{"modelsProjectID", func(h *Handler, w http.ResponseWriter, r *http.Request) { h.Models(w, r) }},
	{"CheckConnection", func(h *Handler, w http.ResponseWriter, r *http.Request) { h.CheckConnection(w, r) }},
	{"ListProviderModels", func(h *Handler, w http.ResponseWriter, r *http.Request) { h.ListProviderModels(w, r) }},
	{"ListProviderVoices", func(h *Handler, w http.ResponseWriter, r *http.Request) { h.ListProviderVoices(w, r) }},
}

func edgePublisher(capture signalpub.Transport, clock func() time.Time) *signalpub.Publisher {
	return signalpub.NewPublisher(signalpub.Config{
		Signer: testSigner(), Transport: func() signalpub.Transport { return capture },
		Clock: clock, FlushInterval: -1,
	})
}

func unsignedRequest(remote string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", strings.NewReader(`{}`))
	r.RemoteAddr = remote
	r.Header.Set(headerProjectID, "00000000-0000-0000-0000-000000004242")
	r.Header.Set(headerUserID, "00000000-0000-0000-0000-000000000077")
	return r
}

func stopEdgePublisher(t *testing.T, p *signalpub.Publisher) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p.Stop(ctx)
}

func TestEveryIdentityRefusalWriterPublishesTheRefusal(t *testing.T) {
	for _, wr := range identityRefusalWriters {
		t.Run(wr.name, func(t *testing.T) {
			capture := &signalCapture{}
			pub := edgePublisher(capture, roundClock)
			h := NewHandler(nil, nil, edgeTestSecret, WithSignalPublisher(pub))
			rec := httptest.NewRecorder()
			wr.serve(h, rec, unsignedRequest("192.0.2.10:51234"))
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "invalid identity signature") ||
				!strings.Contains(rec.Body.String(), "permission_error") {
				t.Fatalf("answer %d %s, want the unchanged 403 permission_error", rec.Code, rec.Body.String())
			}
			stopEdgePublisher(t, pub)
			sigs := capture.signals(t)
			if len(sigs) != 1 {
				t.Fatalf("%d signals, want 1", len(sigs))
			}
			s := sigs[0]
			if s.Type != signalpub.TypeAuthnFailed || s.Disposition != "rejected" || s.ClientKey != "192.0.2.10" ||
				!slices.Contains(s.Labels, signalpub.Label("plane:gateway_http")) ||
				!slices.Contains(s.Labels, signalpub.Label("reason:signature_missing")) {
				t.Fatalf("signal %+v", s)
			}
			if !s.ProjectID.IsZero() || !s.UserID.IsZero() || s.ExecutionID != "" {
				t.Fatalf("the refused tuple's claims reached the signal: %+v", s)
			}
			if subject := capture.msgs[0].Subject; !strings.HasPrefix(subject, signalpub.VolumeSubjectPrefix) {
				t.Fatalf("published on %s, want the volume stream", subject)
			}
		})
	}
}

func TestIdentityRefusalReasons(t *testing.T) {
	signed := func(execution string) http.Header {
		h := http.Header{}
		SignIdentityHeaders(h, edgeTestSecret, "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002", "3", execution)
		return h
	}
	v1WithExecution := signed("")
	v1WithExecution.Set(headerExecutionID, "exec-1")
	wrongSecret := http.Header{}
	SignIdentityHeaders(wrongSecret, []byte("another-secret-of-enough-length-000"), "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002", "3", "")
	badAssembler := http.Header{}
	SignIdentityHeadersWithAssembler(badAssembler, edgeTestSecret, "1", "00000000-0000-0000-0000-000000000002", "3", "exec-1", "worker")
	badAssembler.Set(headerAssembler, "engine:other")
	otherScheme := http.Header{}
	otherScheme.Set(headerSignature, "md5=abcdef")
	for name, c := range map[string]struct {
		hdr    http.Header
		secret []byte
		want   string
	}{
		"missing":                   {http.Header{}, edgeTestSecret, signalpub.EdgeReasonSignatureMissing},
		"wrong secret":              {wrongSecret, edgeTestSecret, signalpub.EdgeReasonSignatureInvalid},
		"another scheme":            {otherScheme, edgeTestSecret, signalpub.EdgeReasonSchemeUnsupported},
		"v1 next to an execution":   {v1WithExecution, edgeTestSecret, signalpub.EdgeReasonSchemeUnsupported},
		"v3 with another assembler": {badAssembler, edgeTestSecret, signalpub.EdgeReasonSignatureInvalid},
		"no secret at the gateway":  {signed(""), nil, signalpub.EdgeReasonSignatureInvalid},
	} {
		if verifySignature(c.hdr, c.secret) {
			t.Fatalf("%s: the fixture verifies", name)
		}
		if got := identityRefusalReason(c.hdr, c.secret); got != c.want {
			t.Errorf("%s: reason %q, want %q", name, got, c.want)
		}
	}
}

func TestTenThousandRefusalsOfOneKeyInOneSecondPublishOneMessage(t *testing.T) {
	capture := &signalCapture{}
	pub := edgePublisher(capture, roundClock)
	h := NewHandler(nil, nil, edgeTestSecret, WithSignalPublisher(pub))
	const n = 10000
	for range n {
		h.CheckConnection(httptest.NewRecorder(), unsignedRequest("192.0.2.20:4000"))
	}
	// Another client key folds apart.
	h.CheckConnection(httptest.NewRecorder(), unsignedRequest("[2001:db8:1:2::5]:4000"))
	stopEdgePublisher(t, pub)
	byKey := map[signalpub.ClientKey]signalpub.Signal{}
	for _, s := range capture.signals(t) {
		byKey[s.ClientKey] = s
	}
	if len(byKey) != 2 || byKey["192.0.2.20"].Count != n || byKey["2001:db8:1:2::/64"].Count != 0 {
		t.Fatalf("signals by key %+v, want one of count %d and one single", byKey, n)
	}
	// The signal's time is the publisher's clock, the bucket's own.
	if got := byKey["192.0.2.20"]; !got.Time.Equal(fixtureBase) || got.LastSeen.Before(got.Time) {
		t.Fatalf("time %v last_seen %v, want the publisher clock %v", got.Time, got.LastSeen, fixtureBase)
	}
}

// neverAnswers is a NATS that never acknowledges: every publish waits for
// its deadline.
type neverAnswers struct{ calls atomic.Int64 }

func (n *neverAnswers) PublishSignal(ctx context.Context, _ *nats.Msg) error {
	n.calls.Add(1)
	<-ctx.Done()
	return ctx.Err()
}

func TestAFailedPublishNeverChangesTheAnswer(t *testing.T) {
	var mu sync.Mutex
	now := fixtureBase
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func() { mu.Lock(); now = now.Add(time.Second); mu.Unlock() }
	transport := &neverAnswers{}
	pub := signalpub.NewPublisher(signalpub.Config{
		Signer: testSigner(), Transport: func() signalpub.Transport { return transport },
		Clock: clock, FlushInterval: -1, Workers: 1, PublishTimeout: 20 * time.Millisecond,
	})
	defer stopEdgePublisher(t, pub)
	h := NewHandler(nil, nil, edgeTestSecret, WithSignalPublisher(pub))

	// The only worker is held by a publish that is never answered.
	h.ListProviderModels(httptest.NewRecorder(), unsignedRequest("192.0.2.30:1"))
	advance()
	pub.Flush()
	waitFor(t, func() bool { return transport.calls.Load() >= 1 })

	const n = 1000
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range n {
			rec := httptest.NewRecorder()
			h.ListProviderModels(rec, unsignedRequest("192.0.2.31:1"))
			if rec.Code != http.StatusForbidden {
				t.Errorf("status %d, want 403", rec.Code)
				return
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the refusals waited for the signal publish")
	}
	advance()
	pub.Flush()
	waitFor(t, func() bool {
		var failed int64
		for _, c := range pub.Failed() {
			if c.Type == string(signalpub.TypeAuthnFailed) {
				failed += c.N
			}
		}
		return failed == n+1
	})
}

func TestNoIdentityRefusalSignalHoldsTheSignatureHeadersOrSecret(t *testing.T) {
	capture := &signalCapture{}
	pub := edgePublisher(capture, roundClock)
	h := NewHandler(nil, nil, edgeTestSecret, WithSignalPublisher(pub))
	r := unsignedRequest("192.0.2.40:1")
	r.Header.Set(headerProjectID, "project-claim-marker")
	r.Header.Set(headerUserID, "00000000-0000-0000-0000-000000000007")
	r.Header.Set(headerTenantID, "tenant-claim-marker")
	r.Header.Set(headerExecutionID, "execution-claim-marker")
	forged := http.Header{}
	SignIdentityHeaders(forged, []byte("forger-secret-of-sufficient-length0"), "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002", "3", "")
	signature := forged.Get(headerSignature)
	r.Header.Set(headerSignature, signature)
	h.Models(httptest.NewRecorder(), r)
	stopEdgePublisher(t, pub)
	if len(capture.msgs) != 1 {
		t.Fatalf("%d messages, want 1", len(capture.msgs))
	}
	m := capture.msgs[0]
	raw, _ := json.Marshal(m.Header)
	published := string(m.Data) + string(raw)
	for _, secretValue := range []string{
		signature, strings.TrimPrefix(signature, signaturePrefix), string(edgeTestSecret),
		"project-claim-marker", "00000000-0000-0000-0000-000000000007", "tenant-claim-marker", "execution-claim-marker",
	} {
		if strings.Contains(published, secretValue) {
			t.Fatalf("the published message holds %q", secretValue)
		}
	}
}
