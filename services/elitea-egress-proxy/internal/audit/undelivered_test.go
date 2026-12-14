package audit

import (
	"context"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-egress-proxy/internal/proxy"
)

// flakyMain refuses every signal batch (Unavailable), and refuses the
// first refuse undelivered reports before it accepts them. Like Main, it
// raises from a report only what the cumulative count adds to what it has
// recorded, so a repeated report raises nothing.
type flakyMain struct {
	mu       sync.Mutex
	refuse   int
	reports  []*runtimev1.ReportUndeliveredSignalsRequestV1
	recorded map[runtimev1.EgressSignalTypeV1]int64
	raised   []int64
}

func (m *flakyMain) ReportRunSummary(context.Context, *runtimev1.ReportRunSummaryRequestV1, ...grpc.CallOption) (*runtimev1.ReportRunSummaryResponseV1, error) {
	return &runtimev1.ReportRunSummaryResponseV1{}, nil
}

func (m *flakyMain) ReportSignals(context.Context, *runtimev1.ReportSignalsRequestV1, ...grpc.CallOption) (*runtimev1.ReportSignalsResponseV1, error) {
	return nil, status.Error(codes.Unavailable, "main is down")
}

func (m *flakyMain) ReportUndeliveredSignals(_ context.Context, in *runtimev1.ReportUndeliveredSignalsRequestV1, _ ...grpc.CallOption) (*runtimev1.ReportUndeliveredSignalsResponseV1, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reports = append(m.reports, in)
	if m.refuse > 0 {
		m.refuse--
		return nil, status.Error(codes.Unavailable, "main is down")
	}
	for _, e := range in.GetUndelivered() {
		if e.GetCount() > m.recorded[e.GetType()] {
			m.raised = append(m.raised, e.GetCount()-m.recorded[e.GetType()])
			m.recorded[e.GetType()] = e.GetCount()
		}
	}
	return &runtimev1.ReportUndeliveredSignalsResponseV1{}, nil
}

// A batch Main refused is counted by type and reported on the report's own
// path: the first report is refused and sent again, the second is accepted
// and raises once for the whole batch, and an unchanged count is not sent
// again.
func TestALostBatchIsReportedUntilMainAcceptsAndRaisedOnce(t *testing.T) {
	main := &flakyMain{refuse: 1, recorded: map[runtimev1.EgressSignalTypeV1]int64{}}
	r := New(main, "elitea-egress-proxy-a", time.Second, nil)
	batch := r.signalRequests([]proxy.Signal{refusalSignal(0), refusalSignal(1), refusalSignal(2)})[0]
	r.deliverSignals(batch)
	if r.SignalsDropped() != 3 || r.Undelivered(refusalsignal.HostRefused) != 3 {
		t.Fatalf("dropped %d, undelivered %d", r.SignalsDropped(), r.Undelivered(refusalsignal.HostRefused))
	}

	for range 4 {
		r.reportUndelivered(context.Background())
	}
	main.mu.Lock()
	defer main.mu.Unlock()
	if len(main.reports) != 2 {
		t.Fatalf("%d reports, want the refused one and the accepted one", len(main.reports))
	}
	if len(main.raised) != 1 || main.raised[0] != 3 {
		t.Fatalf("raised %v, want one raise of 3", main.raised)
	}
	accepted := main.reports[1]
	if accepted.GetProcessId() != main.reports[0].GetProcessId() || len(accepted.GetUndelivered()) != 1 ||
		accepted.GetUndelivered()[0].GetType() != runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_HOST_REFUSED ||
		accepted.GetUndelivered()[0].GetCount() != 3 || len(accepted.GetAcknowledged()) != 0 {
		t.Fatalf("accepted report %v", accepted)
	}
}

// The report never waits in the signal queue: with the queue full it is
// still sent, and it carries what Main acknowledged before.
func TestTheUndeliveredReportBypassesAFullQueue(t *testing.T) {
	main := &flakyMain{recorded: map[runtimev1.EgressSignalTypeV1]int64{}}
	r := New(main, "elitea-egress-proxy-a", time.Second, nil)
	r.dropSignals([]*runtimev1.EgressSignalV1{{Type: runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_TOKEN_INVALID}})
	r.reportUndelivered(context.Background())
	// No delivery loop runs: every further batch fills the queue and drops.
	for n := range queueSize + 2 {
		r.SubmitSignals([]proxy.Signal{refusalSignal(n)})
	}
	r.reportUndelivered(context.Background())
	main.mu.Lock()
	defer main.mu.Unlock()
	if len(main.reports) != 2 || len(main.raised) != 2 || main.raised[1] != 2 {
		t.Fatalf("reports %d, raised %v", len(main.reports), main.raised)
	}
	last := main.reports[1]
	if len(last.GetUndelivered()) != 2 || len(last.GetAcknowledged()) != 1 ||
		last.GetAcknowledged()[0].GetType() != runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_TOKEN_INVALID ||
		last.GetAcknowledged()[0].GetCount() != 1 {
		t.Fatalf("last report %v", last)
	}
}

// Two processes under one pod name never share a row.
func TestEachProcessHasItsOwnID(t *testing.T) {
	a, b := New(&fakeClient{}, "pod-1", time.Second, nil), New(&fakeClient{}, "pod-1", time.Second, nil)
	if a.processID == b.processID || len(a.processID) <= len("pod-1-") || !refusalsignal.ValidID(a.processID) {
		t.Fatalf("%q %q", a.processID, b.processID)
	}
}

// Signals the shutdown drain could not deliver are reported with a fresh
// bound, even though the drain's own context is spent.
func TestTheDrainsDropsAreReportedAfterAnExpiredShutdown(t *testing.T) {
	main := &flakyMain{recorded: map[runtimev1.EgressSignalTypeV1]int64{}}
	r := New(main, "elitea-egress-proxy-a", time.Second, nil)
	r.SubmitSignals([]proxy.Signal{refusalSignal(0), refusalSignal(1)})
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	r.Close(expired)
	main.mu.Lock()
	defer main.mu.Unlock()
	if len(main.raised) != 1 || main.raised[0] != 2 {
		t.Fatalf("raised %v, want one raise of 2", main.raised)
	}
}

// A signal of no known type stays on the gauge and never makes Main refuse
// the report of the others.
func TestAnUnspecifiedTypeIsNotReported(t *testing.T) {
	main := &flakyMain{recorded: map[runtimev1.EgressSignalTypeV1]int64{}}
	r := New(main, "elitea-egress-proxy-a", time.Second, nil)
	r.dropSignals([]*runtimev1.EgressSignalV1{{}, {Type: runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_VOLUME_LIMIT}})
	r.reportUndelivered(context.Background())
	main.mu.Lock()
	defer main.mu.Unlock()
	if r.SignalsDropped() != 2 || len(main.reports) != 1 || len(main.reports[0].GetUndelivered()) != 1 {
		t.Fatalf("dropped %d, reports %v", r.SignalsDropped(), main.reports)
	}
}

// An older Main is not asked again every tick.
func TestAnOlderMainHoldsTheReportsBack(t *testing.T) {
	old := &unimplementedClient{}
	r := New(old, "elitea-egress-proxy-a", time.Second, nil)
	r.dropSignals([]*runtimev1.EgressSignalV1{{Type: runtimev1.EgressSignalTypeV1_EGRESS_SIGNAL_TYPE_V1_HOST_REFUSED}})
	for range 3 {
		r.reportUndelivered(context.Background())
	}
	if old.undeliveredCalls != 1 {
		t.Fatalf("%d calls to an older Main, want 1", old.undeliveredCalls)
	}
}
