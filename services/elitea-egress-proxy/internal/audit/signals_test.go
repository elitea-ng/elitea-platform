package audit

import (
	"context"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-egress-proxy/internal/proxy"
)

// hangingClient never returns until released: Main is stuck.
type hangingClient struct {
	release chan struct{}
	calls   chan struct{}
}

func (h *hangingClient) ReportRunSummary(ctx context.Context, _ *runtimev1.ReportRunSummaryRequestV1, _ ...grpc.CallOption) (*runtimev1.ReportRunSummaryResponseV1, error) {
	<-h.release
	return nil, ctx.Err()
}

func (h *hangingClient) ReportSignals(ctx context.Context, _ *runtimev1.ReportSignalsRequestV1, _ ...grpc.CallOption) (*runtimev1.ReportSignalsResponseV1, error) {
	select {
	case h.calls <- struct{}{}:
	default:
	}
	<-h.release
	return nil, status.Error(codes.Unavailable, "released")
}

func (h *hangingClient) ReportUndeliveredSignals(ctx context.Context, _ *runtimev1.ReportUndeliveredSignalsRequestV1, _ ...grpc.CallOption) (*runtimev1.ReportUndeliveredSignalsResponseV1, error) {
	select {
	case <-h.release:
	case <-ctx.Done():
	}
	return nil, status.Error(codes.Unavailable, "released")
}

func refusalSignal(n int) proxy.Signal {
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	return proxy.Signal{
		EventID: "0b8f0f4e-8d1c-4c1e-9d55-6c7e2c1a0000", Type: refusalsignal.HostRefused, Reason: "host-not-allowed",
		Host: strings.Repeat("h", 200) + ".example", Port: 443, ExecutionID: "exec-1", ProjectID: objectids.ProjectIDFromTestNumber(7),
		Count: int64(n + 1), FirstSeen: at, LastSeen: at.Add(time.Second),
	}
}

// A Main that never answers holds the delivery goroutine, never the
// caller: SubmitSignals returns at once, and once the queue is full every
// further batch is dropped and counted.
func TestAHangingClientDelaysNoRefusalAndCountsTheDrops(t *testing.T) {
	client := &hangingClient{release: make(chan struct{}), calls: make(chan struct{}, 1)}
	r := New(client, "replica-a", time.Hour, nil)
	r.Start()
	defer func() {
		close(client.release)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		r.Close(ctx)
	}()
	r.SubmitSignals([]proxy.Signal{refusalSignal(0)})
	<-client.calls // the delivery goroutine is now stuck in the call
	done := make(chan struct{})
	go func() {
		defer close(done)
		for n := range queueSize + 3 {
			r.SubmitSignals([]proxy.Signal{refusalSignal(n)})
		}
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("SubmitSignals blocked on a hanging client")
	}
	// A signal drop never counts as a lost run summary.
	if r.Dropped() != 0 || r.SignalsDropped() != 3 {
		t.Fatalf("dropped %d summaries, %d signals", r.Dropped(), r.SignalsDropped())
	}
}

func TestSignalRequestsFitMainsBounds(t *testing.T) {
	r := New(&fakeClient{}, "replica-a", time.Second, nil)
	var signals []proxy.Signal
	for n := range 700 {
		signals = append(signals, refusalSignal(n))
	}
	requests := r.signalRequests(signals)
	total := 0
	for _, request := range requests {
		if proto.Size(request) > maxReportBytes || len(request.GetSignals()) > maxSignalsPerRequest || request.GetReplicaId() != "replica-a" {
			t.Fatalf("a request of %d bytes and %d signals", proto.Size(request), len(request.GetSignals()))
		}
		total += len(request.GetSignals())
	}
	if total != 700 || len(requests) < 3 {
		t.Fatalf("%d signals in %d requests", total, len(requests))
	}
	got := requests[0].GetSignals()[0]
	if got.GetType() != runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_HOST_REFUSED || got.GetExecutionId() != "exec-1" ||
		got.GetProjectId() != "00000000-0000-0000-0000-000000000007" || got.GetPort() != 443 || got.GetCount() != 1 || got.GetLastSeenUnixMs()-got.GetFirstSeenUnixMs() != 1000 {
		t.Fatalf("%v", got)
	}
}

func TestSignalsAreDeliveredAndAnOlderMainIsNotRetried(t *testing.T) {
	client := &fakeClient{}
	r := New(client, "replica-a", time.Second, nil)
	r.Start()
	r.SubmitSignals([]proxy.Signal{refusalSignal(0), refusalSignal(1)})
	deadline := time.Now().Add(5 * time.Second)
	for r.SignalsDelivered() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if r.SignalsDelivered() != 2 || r.Delivered() != 0 {
		t.Fatalf("delivered %d signals, %d summaries", r.SignalsDelivered(), r.Delivered())
	}
	r.Close(context.Background())

	old := &unimplementedClient{}
	r = New(old, "replica-a", time.Second, nil)
	r.deliverSignals(r.signalRequests([]proxy.Signal{refusalSignal(0)})[0])
	if old.calls != 1 || r.SignalsDropped() != 1 || r.Dropped() != 0 {
		t.Fatalf("calls %d, dropped %d", old.calls, r.SignalsDropped())
	}
}

type unimplementedClient struct{ calls, undeliveredCalls int }

func (u *unimplementedClient) ReportRunSummary(context.Context, *runtimev1.ReportRunSummaryRequestV1, ...grpc.CallOption) (*runtimev1.ReportRunSummaryResponseV1, error) {
	return &runtimev1.ReportRunSummaryResponseV1{}, nil
}

func (u *unimplementedClient) ReportUndeliveredSignals(context.Context, *runtimev1.ReportUndeliveredSignalsRequestV1, ...grpc.CallOption) (*runtimev1.ReportUndeliveredSignalsResponseV1, error) {
	u.undeliveredCalls++
	return nil, status.Error(codes.Unimplemented, "method ReportUndeliveredSignals not implemented")
}

func (u *unimplementedClient) ReportSignals(context.Context, *runtimev1.ReportSignalsRequestV1, ...grpc.CallOption) (*runtimev1.ReportSignalsResponseV1, error) {
	u.calls++
	return nil, status.Error(codes.Unimplemented, "method ReportSignals not implemented")
}
