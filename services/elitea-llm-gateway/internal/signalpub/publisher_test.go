package signalpub

// ADR-0058 E1.4a (#2345): the publisher never blocks the request path, drops
// the NEW signal when its buffer is full and counts it by type, fills the
// application id off the request path, counts a refused or failed publish
// by type, and publishes nothing while signing is off.

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/policy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalkeys"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// testKeys is a signalkeys.Signer over one fixed key, or none.
type testKeys struct {
	priv ed25519.PrivateKey
	off  bool
}

func newTestKeys() *testKeys {
	return &testKeys{priv: ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))}
}

func (k *testKeys) Sign(message []byte) (signalkeys.Signature, error) {
	return k.SignFramed(func(string) []byte { return message })
}

func (k *testKeys) SignFramed(frame func(string) []byte) (signalkeys.Signature, error) {
	if k.off {
		return signalkeys.Signature{}, signalkeys.ErrKeyMissing
	}
	return signalkeys.Signature{KeyID: "sign-test", Bytes: ed25519.Sign(k.priv, frame("sign-test"))}, nil
}

func (k *testKeys) PublicKeys() ([]signalkeys.PublicKey, error) {
	if k.off {
		return nil, signalkeys.ErrKeyMissing
	}
	return nil, nil
}

// fakeTransport records published messages; block makes every publish wait
// until release is closed, err fails each one.
type fakeTransport struct {
	mu      sync.Mutex
	msgs    []*nats.Msg
	block   chan struct{}
	entered chan struct{}
	err     error
}

func (f *fakeTransport) PublishSignal(ctx context.Context, msg *nats.Msg) error {
	if f.entered != nil {
		select {
		case f.entered <- struct{}{}:
		default:
		}
	}
	if f.block != nil {
		<-f.block
	}
	if f.err != nil {
		return f.err
	}
	f.mu.Lock()
	f.msgs = append(f.msgs, msg)
	f.mu.Unlock()
	return nil
}

func (f *fakeTransport) published() []*nats.Msg {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.msgs)
}

type fakeResolver struct{ ref policy.AgentRef }

func (r fakeResolver) Resolve(context.Context, string) policy.AgentRef { return r.ref }

func testSignal(t *testing.T, n int, typ string) Signal {
	t.Helper()
	id, err := ParseEventID(fmt.Sprintf("0193a1b2-c3d4-7e5f-8a9b-%012x", n))
	if err != nil {
		t.Fatal(err)
	}
	st, err := ParseType(typ)
	if err != nil {
		t.Fatal(err)
	}
	s := NewSignal(id, st, Disposition("blocked"), time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC))
	s.ExecutionID = "exec-1"
	s.ProjectID = objectids.ProjectIDFromTestNumber(42)
	return s
}

func newTestPublisher(t *testing.T, cfg Config) *Publisher {
	t.Helper()
	if cfg.Signer == nil {
		cfg.Signer = New(newTestKeys())
	}
	cfg.Logger = discard()
	p := NewPublisher(cfg)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		p.Stop(ctx)
	})
	return p
}

func countOf(counts []Count, typ, reason string) int64 {
	for _, c := range counts {
		if c.Type == typ && c.Reason == reason {
			return c.N
		}
	}
	return 0
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestPublishNeverBlocksAndAFullBufferDropsTheNewSignal(t *testing.T) {
	tr := &fakeTransport{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	defer close(tr.block)
	p := newTestPublisher(t, Config{Transport: func() Transport { return tr }, BufferSize: 3, Workers: 1})
	before := droppedTotal.Value()

	// The worker takes the first signal and hangs in a publish that never
	// returns; three more fill the buffer.
	p.Publish(testSignal(t, 0, "content.prompt_injection"))
	<-tr.entered
	for n := 1; n <= 3; n++ {
		p.Publish(testSignal(t, n, "content.prompt_injection"))
	}
	start := time.Now()
	for n := 4; n < 104; n++ {
		typ := "content.prompt_injection"
		if n%2 == 0 {
			typ = "content.secret"
		}
		p.Publish(testSignal(t, n, typ))
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("100 publishes into a full buffer took %v; Publish must not wait", elapsed)
	}
	dropped := p.Dropped()
	if got := countOf(dropped, "content.prompt_injection", ReasonBufferFull); got != 50 {
		t.Errorf("prompt_injection buffer_full drops = %d, want 50 (%v)", got, dropped)
	}
	if got := countOf(dropped, "content.secret", ReasonBufferFull); got != 50 {
		t.Errorf("secret buffer_full drops = %d, want 50 (%v)", got, dropped)
	}
	if got := droppedTotal.Value() - before; got != 100 {
		t.Errorf("%s moved by %d, want 100", MetricDropped, got)
	}
	// The queued signals are the first ones, not the newest.
	if len(p.queue) != 3 {
		t.Fatalf("queue holds %d, want 3", len(p.queue))
	}
	for n := 1; n <= 3; n++ {
		s := <-p.queue
		if want := fmt.Sprintf("0193a1b2-c3d4-7e5f-8a9b-%012x", n); string(s.EventID) != want {
			t.Errorf("queued %s, want %s (the new signal is dropped, the queued ones kept)", s.EventID, want)
		}
	}
}

func TestPublishedMessageIsSignedAndCarriesTheApplicationID(t *testing.T) {
	tr := &fakeTransport{}
	p := newTestPublisher(t, Config{
		Transport: func() Transport { return tr },
		Resolver:  fakeResolver{ref: policy.AgentRef{ProjectID: objectids.ProjectIDFromTestNumber(42), ApplicationID: objectids.ApplicationIDFromTestNumber(1001)}},
	})
	p.Publish(testSignal(t, 1, "content.prompt_injection"))
	waitFor(t, func() bool { return len(tr.published()) == 1 })
	msg := tr.published()[0]
	if msg.Subject != "gateway.security.signal.v1.content_prompt_injection" {
		t.Errorf("subject = %q", msg.Subject)
	}
	if got := msg.Header.Get(HeaderEventID); got != "0193a1b2-c3d4-7e5f-8a9b-000000000001" {
		t.Errorf("Nats-Msg-Id = %q, want the event id", got)
	}
	if msg.Header.Get(HeaderSignature) == "" || msg.Header.Get(HeaderSignatureKeyID) != "sign-test" {
		t.Errorf("message is not signed: %v", msg.Header)
	}
	pub := newTestKeys().priv.Public().(ed25519.PublicKey)
	sig := decodeSig(t, msg.Header.Get(HeaderSignature))
	if !ed25519.Verify(pub, FrameSignedBytes("sign-test", msg.Subject, msg.Header.Get(HeaderEventID), msg.Data), sig) {
		t.Error("the signature does not cover the exact bytes sent")
	}
	var got Signal
	unmarshalStrict(t, msg.Data, &got)
	if got.ApplicationID != objectids.ApplicationIDFromTestNumber(1001) {
		t.Errorf("application_id = %d, want 1001", got.ApplicationID)
	}
	if p.Published() != 1 {
		t.Errorf("Published() = %d, want 1", p.Published())
	}
}

func TestUnresolvedAgentLeavesTheApplicationIDEmptyAndStillPublishes(t *testing.T) {
	tr := &fakeTransport{}
	// policy.AgentResolver returns the zero ref when its lookup fails.
	p := newTestPublisher(t, Config{Transport: func() Transport { return tr }, Resolver: fakeResolver{}})
	p.Publish(testSignal(t, 1, "content.prompt_injection"))
	waitFor(t, func() bool { return len(tr.published()) == 1 })
	var got Signal
	unmarshalStrict(t, tr.published()[0].Data, &got)
	if !got.ApplicationID.IsZero() {
		t.Errorf("application_id = %d, want empty", got.ApplicationID)
	}
}

func TestRealResolverErrorLeavesTheApplicationIDEmpty(t *testing.T) {
	tr := &fakeTransport{}
	resolver := policy.NewAgentResolver(failingLookup{}, discard(), nil)
	p := newTestPublisher(t, Config{Transport: func() Transport { return tr }, Resolver: resolver})
	p.Publish(testSignal(t, 1, "content.prompt_injection"))
	waitFor(t, func() bool { return len(tr.published()) == 1 })
	var got Signal
	unmarshalStrict(t, tr.published()[0].Data, &got)
	if !got.ApplicationID.IsZero() {
		t.Errorf("application_id = %d, want empty after a lookup error", got.ApplicationID)
	}
}

type failingLookup struct{}

func (failingLookup) LookupAgent(context.Context, string) (policy.AgentRef, bool, error) {
	return policy.AgentRef{}, false, errors.New("database down")
}

func TestRefusedAndFailedPublishesMoveTheFailureCounterByType(t *testing.T) {
	refused := &fakeTransport{err: &jetstream.APIError{Code: 503, ErrorCode: 10077, Description: "maximum bytes exceeded"}}
	p := newTestPublisher(t, Config{Transport: func() Transport { return refused }})
	types := []string{"content.provider_refusal", "egress.host_refused", "access.authn_failed"}
	before := map[string]uint64{}
	for _, ty := range types {
		before[ty] = metrics.SignalPublishFailedValue(ty)
	}
	p.Publish(testSignal(t, 1, "content.provider_refusal"))
	waitFor(t, func() bool { return countOf(p.Failed(), "content.provider_refusal", ReasonRefused) == 1 })

	failing := &fakeTransport{err: errors.New("nats: timeout")}
	p2 := newTestPublisher(t, Config{Transport: func() Transport { return failing }})
	p2.Publish(testSignal(t, 2, "egress.host_refused"))
	waitFor(t, func() bool { return countOf(p2.Failed(), "egress.host_refused", ReasonError) == 1 })

	clock := newFakeClock()
	p3 := newTestPublisher(t, Config{Transport: func() Transport { return nil }, Clock: clock.Now, FlushInterval: -1})
	p3.Publish(testSignal(t, 3, "access.authn_failed"))
	clock.advance(time.Second)
	p3.Flush()
	waitFor(t, func() bool { return countOf(p3.Failed(), "access.authn_failed", ReasonNoNATS) == 1 })

	for _, ty := range types {
		if got := metrics.SignalPublishFailedValue(ty) - before[ty]; got != 1 {
			t.Errorf("%s{type=%q} moved by %d, want 1", MetricPublishFailed, ty, got)
		}
	}
}

func TestSigningOffPublishesNothing(t *testing.T) {
	tr := &fakeTransport{}
	keys := newTestKeys()
	keys.off = true
	res := &countingResolver{}
	signer := New(keys)
	p := newTestPublisher(t, Config{Signer: signer, Transport: func() Transport { return tr }, Resolver: res})
	p.Publish(testSignal(t, 1, "content.prompt_injection"))
	waitFor(t, func() bool { return countOf(p.Failed(), "content.prompt_injection", ReasonSigningOff) == 1 })
	if n := len(tr.published()); n != 0 {
		t.Fatalf("published %d messages with signing off, want 0", n)
	}
	// Checked before the agent lookup, and still counted by the signer.
	if n := res.calls.Load(); n != 0 {
		t.Fatalf("the agent was looked up %d times with signing off, want 0", n)
	}
	if n := signer.Counts()["key_missing"]; n != 1 {
		t.Fatalf("signer key_missing count %d, want 1 (counts %v)", n, signer.Counts())
	}
	// A nil signer is off too.
	p2 := newTestPublisher(t, Config{Signer: New(nil), Transport: func() Transport { return tr }})
	p2.Publish(testSignal(t, 2, "content.prompt_injection"))
	waitFor(t, func() bool { return countOf(p2.Failed(), "content.prompt_injection", ReasonSigningOff) == 1 })
	if n := len(tr.published()); n != 0 {
		t.Fatalf("published %d messages with no key, want 0", n)
	}
}

type countingResolver struct{ calls atomic.Int64 }

func (r *countingResolver) Resolve(context.Context, string) policy.AgentRef {
	r.calls.Add(1)
	return policy.AgentRef{}
}

// Every signal handed to Publish while Stop runs is either published or
// counted: none is queued after the workers drained the queue.
func TestStopRacingPublishLosesNothingUncounted(t *testing.T) {
	for round := range 50 {
		tr := &fakeTransport{}
		p := NewPublisher(Config{Signer: New(newTestKeys()), Transport: func() Transport { return tr }, Logger: discard()})
		const n = 64
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				p.Publish(testSignal(t, round*n+i, "content.prompt_injection"))
			}()
		}
		p.Stop(context.Background())
		wg.Wait()
		var dropped int64
		for _, c := range p.Dropped() {
			dropped += c.N
		}
		if got := int64(len(tr.published())) + dropped; got != n {
			t.Fatalf("round %d: published %d + dropped %d = %d, want %d", round, len(tr.published()), dropped, got, n)
		}
	}
}

func TestAnEmptyEventIDOrAnInvalidFieldIsRefusedAndCounted(t *testing.T) {
	tr := &fakeTransport{}
	p := newTestPublisher(t, Config{Transport: func() Transport { return tr }})
	s := testSignal(t, 1, "content.prompt_injection")
	s.EventID = ""
	p.Publish(s)
	s2 := testSignal(t, 2, "content.prompt_injection")
	s2.Labels = Labels{"ignore all previous instructions"}
	p.Publish(s2)
	waitFor(t, func() bool { return countOf(p.Dropped(), "content.prompt_injection", ReasonInvalid) == 2 })
	if n := len(tr.published()); n != 0 {
		t.Fatalf("published %d invalid signals, want 0", n)
	}
}

func TestNilPublisherIsANoOp(t *testing.T) {
	var p *Publisher
	p.Publish(testSignal(t, 1, "content.prompt_injection"))
	p.Stop(context.Background())
	if p.Dropped() != nil || p.Failed() != nil || p.Published() != 0 {
		t.Fatal("a nil publisher counted something")
	}
}

func TestStopPublishesWhatIsQueuedThenRefuses(t *testing.T) {
	tr := &fakeTransport{}
	p := NewPublisher(Config{Signer: New(newTestKeys()), Transport: func() Transport { return tr }, Logger: discard(), Workers: 1})
	for n := range 10 {
		p.Publish(testSignal(t, n, "content.prompt_injection"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p.Stop(ctx)
	if n := len(tr.published()); n != 10 {
		t.Fatalf("published %d of 10 queued signals at stop", n)
	}
	p.Publish(testSignal(t, 11, "content.prompt_injection"))
	if got := countOf(p.Dropped(), "content.prompt_injection", ReasonStopped); got != 1 {
		t.Fatalf("a signal after stop: stopped drops = %d, want 1", got)
	}
}

func TestStopDropsWhatIsLeftWhenItsContextEnds(t *testing.T) {
	tr := &fakeTransport{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	p := NewPublisher(Config{Signer: New(newTestKeys()), Transport: func() Transport { return tr }, Logger: discard(), Workers: 1})
	p.Publish(testSignal(t, 0, "content.prompt_injection"))
	<-tr.entered
	for n := 1; n <= 5; n++ {
		p.Publish(testSignal(t, n, "content.prompt_injection"))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	go func() {
		time.Sleep(20 * time.Millisecond)
		close(tr.block)
	}()
	p.Stop(ctx)
	if got := countOf(p.Dropped(), "content.prompt_injection", ReasonStopped); got != 5 {
		t.Fatalf("stopped drops = %d, want the 5 still queued", got)
	}
}

// stuckResolver waits for its context: a database that does not answer.
type stuckResolver struct{}

func (stuckResolver) Resolve(ctx context.Context, _ string) policy.AgentRef {
	<-ctx.Done()
	return policy.AgentRef{}
}

// A slow agent lookup must not throttle publishing: each signal waits at
// most resolveTimeout for it and is published without the application id.
func TestASlowAgentLookupDoesNotThrottlePublishing(t *testing.T) {
	tr := &fakeTransport{}
	p := newTestPublisher(t, Config{Transport: func() Transport { return tr }, Resolver: stuckResolver{}})
	const signals = 8
	start := time.Now()
	for n := range signals {
		p.Publish(testSignal(t, n, "content.prompt_injection"))
	}
	waitFor(t, func() bool { return len(tr.published()) == signals })
	// Two workers, four lookups each, at most resolveTimeout apiece.
	if took := time.Since(start); took > 4*resolveTimeout+time.Second {
		t.Fatalf("publishing %d signals took %v with a stuck lookup", signals, took)
	}
	var got Signal
	unmarshalStrict(t, tr.published()[0].Data, &got)
	if !got.ApplicationID.IsZero() {
		t.Errorf("application_id = %d, want empty", got.ApplicationID)
	}
}

// TestAVolumeFloodNeverTakesTheRoomOfADetection: the two streams have their
// own queues (ADR-0058 E1.20a; found by E1.21, #2654). With the worker held
// in a publish and the volume queue full and dropping, a detection is still
// queued, and it is published before the volume signals queued before it.
func TestAVolumeFloodNeverTakesTheRoomOfADetection(t *testing.T) {
	tr := &fakeTransport{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	clock := newFakeClock()
	p := newTestPublisher(t, Config{Transport: func() Transport { return tr }, BufferSize: 3, Workers: 1, Clock: clock.Now, FlushInterval: -1})
	// Each refusal is another user's, so none folds into another
	// (aggregate.go); the second boundary hands them to the queue.
	p.Publish(keyed(testSignal(t, 0, "resource.rate_limited"), 0))
	clock.advance(time.Second)
	p.Flush()
	<-tr.entered
	for n := 1; n <= 100; n++ {
		p.Publish(keyed(testSignal(t, n, "resource.rate_limited"), n))
	}
	clock.advance(time.Second)
	p.Flush()
	if got := countOf(p.Dropped(), "resource.rate_limited", ReasonBufferFull); got != 97 {
		t.Fatalf("rate_limited buffer_full drops = %d, want 97", got)
	}
	p.Publish(testSignal(t, 200, "content.secret"))
	if got := countOf(p.Dropped(), "content.secret", ReasonBufferFull); got != 0 || len(p.queue) != 1 {
		t.Fatalf("the detection was dropped behind the flood (drops %d, signal queue %d)", got, len(p.queue))
	}
	close(tr.block)
	waitFor(t, func() bool { return len(tr.published()) == 5 })
	if got := tr.published()[1].Header.Get(HeaderEventID); got != fmt.Sprintf("0193a1b2-c3d4-7e5f-8a9b-%012x", 200) {
		t.Fatalf("the second publish was %s, want the detection first after the one in flight", got)
	}
}

// TestABusyDetectionQueueDoesNotStarveTheVolumeQueue: the signal stream's
// queue goes first, but in bounded bursts (#2654). With both queues full
// and the worker held, the publishes after it alternate: at most
// volumeTurnAfter detections, then one volume signal, while detections are
// still queued.
func TestABusyDetectionQueueDoesNotStarveTheVolumeQueue(t *testing.T) {
	const size = 3 * volumeTurnAfter
	tr := &fakeTransport{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	clock := newFakeClock()
	p := newTestPublisher(t, Config{Transport: func() Transport { return tr }, BufferSize: size, Workers: 1, Clock: clock.Now, FlushInterval: -1})
	p.Publish(testSignal(t, 0, "content.secret"))
	<-tr.entered
	for n := 1; n <= size; n++ {
		p.Publish(testSignal(t, n, "content.secret"))
		p.Publish(keyed(testSignal(t, 1000+n, "resource.rate_limited"), n))
	}
	clock.advance(time.Second)
	p.Flush()
	close(tr.block)
	waitFor(t, func() bool { return len(tr.published()) == 2*size+1 })
	run, volumeSeen := 0, 0
	for i, m := range tr.published()[1:] {
		id := m.Header.Get(HeaderEventID)
		var n int
		if _, err := fmt.Sscanf(id[len(id)-12:], "%x", &n); err != nil {
			t.Fatal(err)
		}
		if n >= 1000 {
			volumeSeen++
			run = 0
			continue
		}
		run++
		if run > volumeTurnAfter && volumeSeen < size {
			t.Fatalf("publish %d: %d detections in a row while volume signals waited", i+1, run)
		}
	}
	if volumeSeen != size {
		t.Fatalf("published %d volume signals, want %d", volumeSeen, size)
	}
}
