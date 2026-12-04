package securitysignalclient

import (
	"context"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	securityv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/security/v1"
)

// fakeService answers Report with answer(call number, request).
type fakeService struct {
	mu       sync.Mutex
	requests []*securityv1.ReportRequestV1
	answer   func(ctx context.Context, n int, r *securityv1.ReportRequestV1) error
	calls    atomic.Int64
}

func (f *fakeService) Report(ctx context.Context, r *securityv1.ReportRequestV1, _ ...grpc.CallOption) (*securityv1.ReportResponseV1, error) {
	n := int(f.calls.Add(1))
	f.mu.Lock()
	f.requests = append(f.requests, r)
	f.mu.Unlock()
	if err := f.answer(ctx, n, r); err != nil {
		return nil, err
	}
	return &securityv1.ReportResponseV1{Accepted: int32(len(r.GetSignals()))}, nil //nolint:gosec // bounded by the batch size
}

func (f *fakeService) delivered() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		n += len(r.GetSignals())
	}
	return n
}

func meter(t *testing.T) (*sdkmetric.ManualReader, *sdkmetric.MeterProvider) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	return reader, provider
}

// droppedTotal reads elitea.security_signal.report.dropped by reason.
func droppedTotal(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != MetricDropped {
				continue
			}
			for _, p := range m.Data.(metricdata.Sum[int64]).DataPoints {
				reason, _ := p.Attributes.Value("reason")
				out[reason.AsString()] += p.Value
			}
		}
	}
	return out
}

// The client never blocks its caller: with a server that never answers,
// 10 000 Report calls return inside a short bound and the drop counter
// equals the overflow (what neither the queue nor the one call in flight
// holds).
func TestReportNeverBlocksAndCountsTheOverflow(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	var once sync.Once
	service := &fakeService{answer: func(ctx context.Context, _ int, _ *securityv1.ReportRequestV1) error {
		once.Do(func() { close(started) })
		select {
		case <-release:
		case <-ctx.Done():
		}
		return status.Error(codes.Unavailable, "never answers")
	}}
	reader, provider := meter(t)
	const queue = 256
	client, err := New(Config{Client: service, QueueSize: queue, CallTimeout: time.Hour, Meter: provider.Meter("t")})
	if err != nil {
		t.Fatal(err)
	}
	// One signal first, so the one call in flight is the hanging one.
	client.Report(Signal{Type: "access.authn_failed", Disposition: "rejected"})
	<-started

	const calls = 10_000
	var wg sync.WaitGroup
	begin := time.Now()
	for w := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := w; i < calls; i += 8 {
				client.Report(Signal{Type: "access.authn_failed", Disposition: "rejected"})
			}
		}()
	}
	wg.Wait()
	if elapsed := time.Since(begin); elapsed > 2*time.Second {
		t.Fatalf("10 000 Report calls took %s with a server that never answers", elapsed)
	}
	inFlight := service.delivered() // the signals of the hanging call
	if inFlight != 1 {
		t.Fatalf("want the one first signal in flight, got %d", inFlight)
	}
	want := int64(calls - queue)
	if got := client.Dropped(ReasonQueueFull); got != want {
		t.Fatalf("dropped %d for queue_full, want the overflow %d", got, want)
	}
	if got := droppedTotal(t, reader)[ReasonQueueFull]; got != want {
		t.Fatalf("the drop counter says %d, want the overflow %d", got, want)
	}
}

func TestBatchesAreDeliveredOnceWithMintedEventIDs(t *testing.T) {
	service := &fakeService{answer: func(context.Context, int, *securityv1.ReportRequestV1) error { return nil }}
	client, err := New(Config{Client: service})
	if err != nil {
		t.Fatal(err)
	}
	for range 250 {
		client.Report(Signal{Type: "egress.host_refused", Disposition: "blocked", Labels: []string{"reason:denied"}})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if got := service.delivered(); got != 250 {
		t.Fatalf("delivered %d, want 250", got)
	}
	uuid := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	seen := map[string]bool{}
	for _, r := range service.requests {
		if len(r.GetSignals()) > maxBatch {
			t.Fatalf("a request carries %d signals, more than %d", len(r.GetSignals()), maxBatch)
		}
		for _, s := range r.GetSignals() {
			if !uuid.MatchString(s.GetEventId()) || seen[s.GetEventId()] {
				t.Fatalf("event id %q is not a fresh v4 UUID", s.GetEventId())
			}
			seen[s.GetEventId()] = true
			if s.GetOccurredAtUnixMs() == 0 {
				t.Fatal("occurred_at was not set")
			}
		}
	}
	if client.Report(Signal{Type: "egress.host_refused"}) || client.Dropped(ReasonClosed) != 1 {
		t.Fatal("a report after Close was not counted as closed")
	}
}

func TestRetriesAreBoundedThenCounted(t *testing.T) {
	service := &fakeService{answer: func(context.Context, int, *securityv1.ReportRequestV1) error {
		return status.Error(codes.Unavailable, "down")
	}}
	client, err := New(Config{Client: service, MaxAttempts: 3, Backoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	client.Report(Signal{Type: "platform.chain_broken", Disposition: "observed"})
	waitFor(t, func() bool { return client.Dropped(ReasonUnavailable) == 1 })
	if got := service.calls.Load(); got != 3 {
		t.Fatalf("made %d attempts, want 3", got)
	}
	// The same event id on every attempt: Main stores it once.
	ids := map[string]bool{}
	for _, r := range service.requests {
		ids[r.GetSignals()[0].GetEventId()] = true
	}
	if len(ids) != 1 {
		t.Fatalf("the attempts carried %d event ids, want 1", len(ids))
	}
}

func TestRefusedCallerIsNotRetried(t *testing.T) {
	for _, code := range []codes.Code{codes.Unauthenticated, codes.PermissionDenied, codes.Unimplemented} {
		service := &fakeService{answer: func(context.Context, int, *securityv1.ReportRequestV1) error {
			return status.Error(code, "no")
		}}
		client, err := New(Config{Client: service, Backoff: time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		client.Report(Signal{Type: "access.authn_failed", Disposition: "rejected"})
		waitFor(t, func() bool { return client.Dropped(ReasonRefused) == 1 })
		if got := service.calls.Load(); got != 1 {
			t.Fatalf("%s: made %d calls, want 1", code, got)
		}
	}
}

// One bad signal refuses a whole batch on the server; the client resends
// halves so only the bad one is lost.
func TestInvalidBatchIsSplit(t *testing.T) {
	gate := make(chan struct{})
	service := &fakeService{answer: func(_ context.Context, n int, r *securityv1.ReportRequestV1) error {
		if n == 1 {
			<-gate // hold the first call so the next three batch together
			return nil
		}
		for _, s := range r.GetSignals() {
			if s.GetType() == "bad" {
				return status.Error(codes.InvalidArgument, "refused")
			}
		}
		return nil
	}}
	client, err := New(Config{Client: service})
	if err != nil {
		t.Fatal(err)
	}
	client.Report(Signal{Type: "access.authn_failed", Disposition: "rejected"})
	waitFor(t, func() bool { return service.calls.Load() == 1 })
	client.Report(Signal{Type: "access.authn_failed", Disposition: "rejected"})
	client.Report(Signal{Type: "bad"})
	client.Report(Signal{Type: "access.authn_failed", Disposition: "rejected"})
	close(gate)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if got := client.Dropped(ReasonInvalid); got != 1 {
		t.Fatalf("dropped %d as invalid, want only the bad one", got)
	}
	// 1 held call, the refused batch of 3, then its halves: [good] and
	// [bad good], refused again, then [bad] and [good].
	if got := service.calls.Load(); got != 6 {
		t.Fatalf("made %d calls, want 6", got)
	}
}

// A part of a split batch keeps the bounded retries: a passing failure
// while the halves are sent does not drop them.
func TestSplitHalvesAreRetried(t *testing.T) {
	gate := make(chan struct{})
	service := &fakeService{answer: func(_ context.Context, n int, r *securityv1.ReportRequestV1) error {
		switch {
		case n == 1:
			<-gate
			return nil
		case len(r.GetSignals()) == 2:
			return status.Error(codes.InvalidArgument, "refused")
		case n == 3:
			return status.Error(codes.Unavailable, "blip")
		}
		return nil
	}}
	client, err := New(Config{Client: service, Backoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	client.Report(Signal{Type: "access.authn_failed", Disposition: "rejected"})
	waitFor(t, func() bool { return service.calls.Load() == 1 })
	client.Report(Signal{Type: "access.authn_failed", Disposition: "rejected"})
	client.Report(Signal{Type: "access.authn_failed", Disposition: "rejected"})
	close(gate)
	// Before Close: a closing client makes one attempt per batch.
	waitFor(t, func() bool { return service.calls.Load() == 5 })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Close(ctx); err != nil {
		t.Fatal(err)
	}
	// held, the refused pair, the first half (blip), its retry, the second.
	if got := service.calls.Load(); got != 5 {
		t.Fatalf("made %d calls, want 5", got)
	}
	if client.Dropped(ReasonUnavailable) != 0 || client.Dropped(ReasonInvalid) != 0 {
		t.Fatalf("dropped unavailable=%d invalid=%d", client.Dropped(ReasonUnavailable), client.Dropped(ReasonInvalid))
	}
}

// A summary without its first occurrence is sent as starting when it ends,
// never with a time Main refuses.
func TestSummaryFirstSeenDefaultsToOccurredAt(t *testing.T) {
	client := &Client{now: time.Now}
	at := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for _, first := range []time.Time{{}, at.Add(time.Minute)} {
		msg := client.toProto(Signal{Type: "egress.host_refused", OccurredAt: at, Count: 12, FirstSeen: first})
		if msg.GetCount() != 12 || msg.GetFirstSeenUnixMs() != at.UnixMilli() {
			t.Fatalf("first seen %v: sent count %d first %d", first, msg.GetCount(), msg.GetFirstSeenUnixMs())
		}
	}
	msg := client.toProto(Signal{Type: "egress.host_refused", OccurredAt: at, Count: 12, FirstSeen: at.Add(-time.Minute)})
	if msg.GetFirstSeenUnixMs() != at.Add(-time.Minute).UnixMilli() {
		t.Fatal("a valid first occurrence was changed")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(time.Millisecond)
	}
}
