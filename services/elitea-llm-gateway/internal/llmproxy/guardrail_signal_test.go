package llmproxy

// The verdict producer of ADR-0058 E1.4b (issue 2646) at the handler: each
// non-pass verdict gives one security signal with the verdict's event id,
// the type and disposition of the shared mapping, the declared confidence
// and the locator of the first finding; a blocked request never waits for a
// signal.

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/policy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalkeys"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// signalTestKeys signs with one fixed test key.
type signalTestKeys struct{ priv ed25519.PrivateKey }

func (k signalTestKeys) Sign(message []byte) (signalkeys.Signature, error) {
	return k.SignFramed(func(string) []byte { return message })
}

func (k signalTestKeys) SignFramed(frame func(string) []byte) (signalkeys.Signature, error) {
	return signalkeys.Signature{KeyID: "sign-test", Bytes: ed25519.Sign(k.priv, frame("sign-test"))}, nil
}

func (signalTestKeys) PublicKeys() ([]signalkeys.PublicKey, error) { return nil, nil }

func testSigner() *signalpub.Signer {
	return signalpub.New(signalTestKeys{priv: ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))})
}

// signalCapture records published messages; with block set every publish
// waits until release is closed (a NATS server that never answers).
type signalCapture struct {
	mu      sync.Mutex
	msgs    []*nats.Msg
	block   bool
	release chan struct{}
	entered chan struct{}
}

func (c *signalCapture) PublishSignal(_ context.Context, msg *nats.Msg) error {
	if c.block {
		select {
		case c.entered <- struct{}{}:
		default:
		}
		<-c.release
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs = append(c.msgs, msg)
	return nil
}

func (c *signalCapture) signals(t *testing.T) []signalpub.Signal {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]signalpub.Signal, 0, len(c.msgs))
	for _, m := range c.msgs {
		var s signalpub.Signal
		if err := json.Unmarshal(m.Data, &s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func signalPublisher(t *testing.T, c *signalCapture, buffer int) *signalpub.Publisher {
	t.Helper()
	p := signalpub.NewPublisher(signalpub.Config{
		Signer: testSigner(), Transport: func() signalpub.Transport { return c },
		BufferSize: buffer, Workers: 1, PublishTimeout: time.Hour,
	})
	t.Cleanup(func() {
		if c.block {
			close(c.release)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		p.Stop(ctx)
	})
	return p
}

func signalGuardHandler(t *testing.T, router *trackingRouter, pub *signalpub.Publisher, rows ...policy.Row) *Handler {
	t.Helper()
	return newTestHandler(router, nil, nil,
		WithBudgetGate(allowingGate(), &fakeCostEstimator{}),
		WithEgressPolicy(fakeEgressPolicy{allow: true, privateNetwork: true}),
		WithGovernancePolicy(fixedPolicy{snapshotOf(t, rows...)}, nil, nil),
		WithSignalPublisher(pub))
}

func waitSignals(t *testing.T, c *signalCapture, n int) []signalpub.Signal {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := c.signals(t); len(got) >= n {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("published %d signals, want %d", len(c.signals(t)), n)
	return nil
}

func dropCount(p *signalpub.Publisher, typ, reason string) int64 {
	var n int64
	for _, c := range p.Dropped() {
		if c.Type == typ && c.Reason == reason {
			n += c.N
		}
	}
	return n
}

// blockedSecretRequest is a chat request whose second message holds the
// test secret, with the signed identity headers.
func blockedSecretRequest() *http.Request {
	body := `{"model":"openai/gpt-4o","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"use ` + guardTestSecret + `"}]}`
	req := guardPost("/llm/v1/chat/completions", body)
	req.Header.Set(headerProjectID, "00000000-0000-0000-0000-000000000042")
	req.Header.Set(headerUserID, "00000000-0000-0000-0000-000000000007")
	req.Header.Set(headerExecutionID, "exec-1")
	return req
}

// TestBlockedRequestNeverWaitsForAPublisherThatNeverReturns: with a NATS
// server that never answers and a buffer of one, every blocked request
// returns its refusal inside the deadline, and the drop counter moves once
// the buffer is full.
func TestBlockedRequestNeverWaitsForAPublisherThatNeverReturns(t *testing.T) {
	c := &signalCapture{block: true, release: make(chan struct{}), entered: make(chan struct{}, 1)}
	pub := signalPublisher(t, c, 1)
	h := signalGuardHandler(t, &trackingRouter{}, pub, secretsRow("input", "block"))
	serveBlocked := func(i int) {
		t.Helper()
		done := make(chan int, 1)
		go func() {
			resp, _ := serveLogged(t, h.Chat, blockedSecretRequest())
			done <- resp.Code
		}()
		select {
		case code := <-done:
			if code != http.StatusBadRequest {
				t.Fatalf("request %d: status %d, want the refusal", i, code)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("request %d waited for the signal publisher", i)
		}
	}
	serveBlocked(1)
	// The worker holds the first signal inside a publish that never returns.
	select {
	case <-c.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker never started a publish")
	}
	serveBlocked(2) // fills the buffer of one
	before := dropCount(pub, "content.secret", signalpub.ReasonBufferFull)
	serveBlocked(3) // dropped and counted
	if after := dropCount(pub, "content.secret", signalpub.ReasonBufferFull); after != before+1 {
		t.Fatalf("buffer_full drops %d -> %d, want one more", before, after)
	}
}

func TestVerdictSignalCarriesEventIDTypeConfidenceAndLocator(t *testing.T) {
	c := &signalCapture{}
	pub := signalPublisher(t, c, 16)
	h := signalGuardHandler(t, &trackingRouter{}, pub, secretsRow("input", "block"))
	resp, verdicts := serveLogged(t, h.Chat, blockedSecretRequest())
	if resp.Code != http.StatusBadRequest || len(verdicts) != 1 {
		t.Fatalf("status %d verdicts %+v", resp.Code, verdicts)
	}
	got := waitSignals(t, c, 1)
	if len(got) != 1 {
		t.Fatalf("signals = %+v", got)
	}
	s, v := got[0], verdicts[0]
	if string(s.EventID) != v.EventID.String() {
		t.Fatalf("signal event id %s, verdict event_id %s", s.EventID, v.EventID)
	}
	// The test secret has no valid checksum: a bare pattern, low.
	if s.Type != guardrailoutcome.SignalSecret || s.Disposition != guardrailoutcome.DispositionBlocked ||
		s.Confidence != signalpub.ConfidenceLow || s.Detector == nil ||
		*s.Detector != (signalpub.Detector{Component: "gateway-guardrail", Name: "secret-pattern", Type: "secrets"}) {
		t.Fatalf("signal = %+v detector %+v", s, s.Detector)
	}
	if s.ProjectID != objectids.ProjectIDFromTestNumber(42) || s.UserID != objectids.UserIDFromTestNumber(7) || s.ExecutionID != "exec-1" || s.Stage != signalpub.StageInput {
		t.Fatalf("signal context = %+v", s)
	}
	labels := strings.Join(func() []string {
		out := []string{}
		for _, l := range s.Labels {
			out = append(out, string(l))
		}
		return out
	}(), ",")
	if labels != "confidence:low,github-token" {
		t.Fatalf("labels = %s", labels)
	}
	// Part 1 (the system message is part 0), the token after "use ".
	if s.Locator == nil || *s.Locator != (signalpub.Locator{PartIndex: 1, Start: 4, End: 4 + len(guardTestSecret)}) {
		t.Fatalf("locator = %+v", s.Locator)
	}
	// The locator is integers on the wire; the body holds no content.
	c.mu.Lock()
	raw := string(c.msgs[0].Data)
	c.mu.Unlock()
	if !strings.Contains(raw, `"locator":{"part_index":1,"start":4,"end":44}`) || strings.Contains(raw, guardTestSecret[4:12]) || strings.Contains(raw, "secrets-block") {
		t.Fatalf("wire body = %s", raw)
	}
	// The refusal's support reference, minted when the refusal was decided
	// (E6.8): random, never the event id.
	if _, err := signalpub.ParseNoticeReference(string(s.NoticeReference)); err != nil {
		t.Fatalf("notice reference %q: %v", s.NoticeReference, err)
	}
	if string(s.NoticeReference) == strings.ReplaceAll(string(s.EventID), "-", "") {
		t.Fatal("the notice reference is the event id")
	}
}

// TestOnlyTheRefusedVerdictCarriesTheNoticeReference: a verdict that did not
// refuse the request (a masked secret) carries no reference (E6.8).
func TestOnlyTheRefusedVerdictCarriesTheNoticeReference(t *testing.T) {
	c := &signalCapture{}
	pub := signalPublisher(t, c, 16)
	router := &trackingRouter{}
	h := signalGuardHandler(t, router, pub, secretsRow("input", "mask"))
	resp, verdicts := serveLogged(t, h.Chat, blockedSecretRequest())
	if resp.Code == http.StatusBadRequest || len(verdicts) != 1 {
		t.Fatalf("status %d verdicts %+v", resp.Code, verdicts)
	}
	got := waitSignals(t, c, 1)
	if got[0].Disposition == guardrailoutcome.DispositionBlocked || got[0].NoticeReference != "" {
		t.Fatalf("a request that was not refused: %+v", got[0])
	}
}

func TestStreamedOutputVerdictSignalHasNoLocator(t *testing.T) {
	c := &signalCapture{}
	pub := signalPublisher(t, c, 16)
	router := &trackingRouter{}
	parts := splitAnswer()
	router.streamChan = newChunkChan(guardChatDelta(parts[0], false), guardChatDelta(parts[1], false), guardChatDelta(parts[2], true))
	h := signalGuardHandler(t, router, pub, secretsRow("output", "mask"))
	_, verdicts := serveLogged(t, h.Chat, chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", true))
	if len(verdicts) != 1 || verdicts[0].Outcome != guardrail.OutcomeMasked {
		t.Fatalf("verdicts = %+v", verdicts)
	}
	s := waitSignals(t, c, 1)[0]
	if s.Type != guardrailoutcome.SignalSecret || s.Disposition != guardrailoutcome.DispositionMasked || s.Stage != signalpub.StageOutput {
		t.Fatalf("signal = %+v", s)
	}
	if s.Locator != nil {
		t.Fatalf("a streamed output signal has a locator: %+v", s.Locator)
	}
}

// TestStreamedOutputBlockSignalCarriesANoticeReference: a block written on
// the stream (not through logGuardrailRefusal) still gives its signal a
// support reference (E6.8, review of PR 3277).
func TestStreamedOutputBlockSignalCarriesANoticeReference(t *testing.T) {
	c := &signalCapture{}
	pub := signalPublisher(t, c, 16)
	router := &trackingRouter{}
	parts := splitAnswer()
	router.streamChan = newChunkChan(guardChatDelta(parts[0], false), guardChatDelta(parts[1], false), guardChatDelta(parts[2], true))
	h := signalGuardHandler(t, router, pub, secretsRow("output", "block"))
	_, verdicts := serveLogged(t, h.Chat, chatReqWithProject(t, "00000000-0000-0000-0000-000000000042", true))
	if len(verdicts) != 1 || verdicts[0].Outcome != guardrail.OutcomeBlocked {
		t.Fatalf("verdicts = %+v", verdicts)
	}
	s := waitSignals(t, c, 1)[0]
	if s.Disposition != guardrailoutcome.DispositionBlocked || s.Stage != signalpub.StageOutput {
		t.Fatalf("signal = %+v", s)
	}
	if _, err := signalpub.ParseNoticeReference(string(s.NoticeReference)); err != nil {
		t.Fatalf("notice reference %q: %v", s.NoticeReference, err)
	}
}

func TestOnlyRefusingDispositionsMintAReference(t *testing.T) {
	for d, want := range map[string]bool{
		guardrailoutcome.DispositionBlocked: true, guardrailoutcome.DispositionErrorClosed: true,
		guardrailoutcome.DispositionMasked: false, guardrailoutcome.DispositionFlagged: false,
		guardrailoutcome.DispositionWarned: false, guardrailoutcome.DispositionErrorOpen: false,
	} {
		if got := refusingDisposition(signalpub.Disposition(d)); got != want {
			t.Errorf("%s: %v, want %v", d, got, want)
		}
	}
}

// TestPromptInjectionSlotVerdictOnAClientRequest: the slot verdict of a
// request no trusted assembler built is typed (E1.6b, #2647): the claimed
// tool result is the caller's own turn, content.jailbreak with origin
// client, next to the secret verdict of the same request.
func TestPromptInjectionSlotVerdictOnAClientRequest(t *testing.T) {
	c := &signalCapture{}
	pub := signalPublisher(t, c, 16)
	rows := []policy.Row{injectionSlotRow("flag"), secretsRow("input", "flag")}
	h := signalGuardHandler(t, &trackingRouter{}, pub, rows...)
	tool := `{"model":"openai/gpt-4o","messages":[
		{"role":"user","content":"read the page with ` + guardTestSecret + `"},
		{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"fetch","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"c1","content":"` + injectionText + `"}]}`
	_, verdicts := serveLogged(t, h.Chat, guardPost("/llm/v1/chat/completions", tool))
	if len(verdicts) != 2 {
		t.Fatalf("verdicts = %+v", verdicts)
	}
	got := waitSignals(t, c, 2)
	types := map[string]signalpub.Signal{}
	for _, s := range got {
		types[string(s.Type)] = s
	}
	jb, ok := types[guardrailoutcome.SignalJailbreak]
	if !ok || types[guardrailoutcome.SignalSecret].Type == "" || jb.Origin != signalpub.OriginClient ||
		jb.ActorRole != signalpub.ActorSubject || jb.Provenance != nil {
		t.Fatalf("signals = %+v", got)
	}
}
