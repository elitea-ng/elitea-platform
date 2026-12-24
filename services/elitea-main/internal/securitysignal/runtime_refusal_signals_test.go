package securitysignal

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/control"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/workloadauth"
)

func runtimeRefusal() runtimesignal.Refusal {
	return runtimesignal.Refusal{
		Plane: runtimesignal.PlaneOutput, Service: "elitea.runtime.v1.ExecutionOutputService", RPC: "Publish",
		Reason:       runtimesignal.ReasonWorkloadSessionNotAccepted,
		PeerIdentity: "spiffe://elitea.test/workload/worker-1", PeerAddress: netip.MustParseAddr("10.0.0.9"),
		ExecutionID: "0123456789abcdef0123456789abcdef", Time: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
	}
}

func TestARuntimeRefusalIsOneUnauthenticatedAuthnFailed(t *testing.T) {
	in, ok := DeriveRuntimeRefusalSignal(runtimeRefusal())
	if !ok {
		t.Fatal("not derived")
	}
	want := []string{"plane:output", "rpc:Publish", "reason:workload_session_not_accepted", "peer:spiffe://elitea.test/workload/worker-1"}
	if in.Type != "access.authn_failed" || in.Disposition != DispositionRejected || !slices.Equal(in.Labels, want) ||
		in.API != "elitea.runtime.v1.ExecutionOutputService/Publish" || in.ClientKey != "10.0.0.9" ||
		in.Actor != (InputActor{Type: "unknown", Role: "subject"}) || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(0)) || in.SourceService != "" ||
		in.ExecutionID != "0123456789abcdef0123456789abcdef" || in.Target != nil || in.ConversationID != "" {
		t.Fatalf("input = %+v", in)
	}
	if err := checkInputShape(in); err != nil {
		t.Fatalf("shape: %v", err)
	}
	if _, ok := Builtin().Lookup(in.Type); !ok {
		t.Fatal("type not registered")
	}
	for _, l := range in.Labels {
		if _, ok := Name(l); !ok {
			t.Fatalf("label %q fails the Name grammar", l)
		}
	}
	if _, ok := Name(in.API); !ok {
		t.Fatalf("api %q fails the Name grammar", in.API)
	}
}

// The content plane (E2.4d, issue 3340) is a runtime plane with its own
// reason claim_invalid.
func TestAContentPlaneRefusalIsARuntimeAuthnFailed(t *testing.T) {
	r := runtimeRefusal()
	r.Plane, r.Service, r.RPC = runtimesignal.PlaneContent, "elitea.runtime.v1.RuntimeContentService", "GetInput"
	r.Reason = runtimesignal.ReasonClaimInvalid
	in, ok := DeriveRuntimeRefusalSignal(r)
	want := []string{"plane:content", "rpc:GetInput", "reason:claim_invalid", "peer:spiffe://elitea.test/workload/worker-1"}
	if !ok || in.Type != "access.authn_failed" || !slices.Equal(in.Labels, want) ||
		in.API != "elitea.runtime.v1.RuntimeContentService/GetInput" || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(0)) {
		t.Fatalf("input = %+v (%v)", in, ok)
	}
}

func TestARuntimeRefusalOutsideTheClosedSetsIsNotASignal(t *testing.T) {
	r := runtimeRefusal()
	r.Plane = "storage"
	if _, ok := DeriveRuntimeRefusalSignal(r); ok {
		t.Fatal("an unknown plane was derived")
	}
	r = runtimeRefusal()
	r.Reason = "stale_fence"
	if _, ok := DeriveRuntimeRefusalSignal(r); ok {
		t.Fatal("a reason that is not authentication was derived")
	}
	r = runtimeRefusal()
	r.ExecutionID = "not an execution"
	if in, ok := DeriveRuntimeRefusalSignal(r); !ok || in.ExecutionID != "" {
		t.Fatalf("execution id kept: %+v", in)
	}
}

// The client key is the peer's address, keyed as the limiter keys it, so
// the pods of one workload identity stay apart; the identity is a bounded
// label: an identity outside the label grammar or bound is its digest.
func TestARuntimeRefusalClientKeyIsBounded(t *testing.T) {
	r := runtimeRefusal()
	if r.ClientKey() != "10.0.0.9" {
		t.Fatalf("key %q", r.ClientKey())
	}
	for _, id := range []string{"spiffe://elitea.test/" + strings.Repeat("a", 200), "worker 1\n", "wörker"} {
		r.PeerIdentity = id
		other := r
		other.PeerIdentity += "b"
		label := r.PeerLabel()
		if !strings.HasPrefix(label, "peer:sha256:") || len(label) != len("peer:sha256:")+16 || label == other.PeerLabel() {
			t.Fatalf("%q: label %q / %q", id, label, other.PeerLabel())
		}
		in, _ := DeriveRuntimeRefusalSignal(r)
		if err := checkInputShape(in); err != nil {
			t.Fatalf("shape: %v", err)
		}
		for _, l := range in.Labels {
			if _, ok := Name(l); !ok {
				t.Fatalf("label %q fails the Name grammar", l)
			}
		}
	}
	r.PeerIdentity = ""
	if r.PeerLabel() != "" || r.ClientKey() != "10.0.0.9" {
		t.Fatalf("ipv4 key %q", r.ClientKey())
	}
	r.PeerAddress = netip.MustParseAddr("2001:db8:1:2:3:4:5:6")
	if r.ClientKey() != "2001:db8:1:2::/64" {
		t.Fatalf("ipv6 key %q", r.ClientKey())
	}
}

// refusingWorkloadAuthorizer refuses every workload.
type refusingWorkloadAuthorizer struct{}

func (refusingWorkloadAuthorizer) AuthorizeWorkload(context.Context, string, string) (string, error) {
	return "", workloadauth.ErrWorkloadUnauthorized
}

// Only the refusal path runs: the embedded nil interfaces are never called.
type (
	unusedVerifier    struct{ control.CommandVerifier }
	unusedClaims      struct{ control.ClaimController }
	unusedInputs      struct{ control.ClaimInputResolver }
	unusedSettlements struct{ control.SettlementController }
)

// Acceptance (#2361): with an ingest that never returns, 1 000 refused
// claims, sent concurrently, return inside the RPC deadline through the
// real control server and the real request-path buffer; every signal the
// buffer could not take is counted, none waited.
func TestRuntimeRefusalsNeverWaitForAStuckIngest(t *testing.T) {
	ing := &fakeBatchIngester{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	defer close(ing.block)
	b, reader := newTestBuffer(t, ing, BufferConfig{PreAuthBudget: MinBufferBudget, Batch: 16})
	runCtx, stop := context.WithCancel(context.Background())
	defer stop()
	go b.Run(runCtx)

	server, err := control.NewServer(control.ServerConfig{MaxInputManifestBytes: 1, MaxInputEntries: 1, MaxInputContentBytes: 1, MaxStringBytes: 1},
		refusingWorkloadAuthorizer{}, unusedVerifier{}, unusedClaims{}, unusedInputs{}, unusedSettlements{})
	if err != nil {
		t.Fatal(err)
	}
	var offered atomic.Int64
	server.WithRefusalSignals(countingRuntimeSink{next: NewRuntimeRefusalSignals(b), n: &offered})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	const claims = 1000
	var wg sync.WaitGroup
	for range claims {
		wg.Add(1)
		go func() {
			defer wg.Done()
			response, err := server.ClaimCommand(ctx, &runtimev1.ClaimCommandRequestV1{WorkloadSessionId: "session-1", ProducerId: "producer-1"})
			if err != nil || response.GetRejection().GetCode() != runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_AUTHENTICATION_FAILED {
				t.Errorf("response=%v err=%v", response, err)
			}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		t.Fatal("the refused claims did not return inside the deadline")
	}
	if offered.Load() != claims {
		t.Fatalf("%d refusals offered, want %d", offered.Load(), claims)
	}
	if got := droppedCounts(t, reader)[DropBufferFullPreAuth]; got == 0 {
		t.Fatalf("a stuck ingest dropped nothing: %v", droppedCounts(t, reader))
	}
}

type countingRuntimeSink struct {
	next runtimesignal.Sink
	n    *atomic.Int64
}

func (c countingRuntimeSink) WorkloadRefused(r runtimesignal.Refusal) {
	c.n.Add(1)
	c.next.WorkloadRefused(r)
}

// No signal holds the workload session id, the producer id, the signed
// command or certificate bytes: the refusal does not carry them, and the
// Input built from it holds none of the request's other values.
func TestARuntimeRefusalSignalHoldsNoSecret(t *testing.T) {
	r := runtimeRefusal()
	in, _ := DeriveRuntimeRefusalSignal(r)
	text := fmt.Sprintf("%#v", in)
	for _, secret := range []string{"session-1", "producer-1", "BEGIN CERTIFICATE", "signature"} {
		if strings.Contains(text, secret) {
			t.Fatalf("input holds %q: %s", secret, text)
		}
	}
}

// A refused claim (no execution id) folds in the pre-authentication
// aggregation table per client key per second; a refusal that names an
// execution never folds (its flood bound is the budget plus the row caps).
func TestRuntimeRefusalAggregation(t *testing.T) {
	r := runtimeRefusal()
	r.ExecutionID = ""
	in, _ := DeriveRuntimeRefusalSignal(r)
	if !aggregatable(in) {
		t.Fatal("a refusal without an execution id is not aggregatable")
	}
	in, _ = DeriveRuntimeRefusalSignal(runtimeRefusal())
	if aggregatable(in) {
		t.Fatal("a refusal naming an execution was aggregatable")
	}
}

// A Worker whose session was revoked keeps polling with its execution id:
// only the first refusal of a key in a second keeps the id, the rest fold,
// so 1 000 refusals of one key in one second take two budget entries (the
// first, and the folded summary of the rest), not 1 000. Another key, and
// the next second, keep theirs.
func TestRepeatedRuntimeRefusalsOfOneKeyFoldWithinTheSecond(t *testing.T) {
	ing := &fakeBatchIngester{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	defer close(ing.block)
	at := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	// The real buffer with its aggregation table (newTestBuffer turns it off).
	b, err := NewBuffer(BufferConfig{Ingester: ing, DB: bufferDB{}, Ticker: newManualTicker().seam,
		PreAuthBudget: MinBufferBudget, Now: func() time.Time { return at }})
	if err != nil {
		t.Fatal(err)
	}
	sink := NewRuntimeRefusalSignals(b)
	for i := range 1000 {
		r := runtimeRefusal()
		r.Time = at.Add(time.Duration(i) * time.Microsecond)
		r.ExecutionID = fmt.Sprintf("%032x", i+1)
		sink.WorkloadRefused(r)
	}
	b.flushAggregation(true)
	if n := b.Len(BudgetPreAuth); n != 2 {
		t.Fatalf("%d budget entries for 1 000 refusals of one key in one second, want 2", n)
	}
	other := runtimeRefusal()
	other.Time, other.RPC = at, "RenewLease"
	first, _ := DeriveRuntimeRefusalSignal(other)
	if !sink.firstOfSecond(first) {
		t.Fatal("another key lost its execution id")
	}
	next := runtimeRefusal()
	next.Time = at.Add(time.Second)
	in, _ := DeriveRuntimeRefusalSignal(next)
	if !sink.firstOfSecond(in) || sink.firstOfSecond(in) {
		t.Fatal("the next second: first keeps the id, a repeat does not")
	}
	late, _ := DeriveRuntimeRefusalSignal(runtimeRefusal())
	if sink.firstOfSecond(late) {
		t.Fatal("a refusal of an earlier second kept its id")
	}
	// The gate is fixed-size: once full, the second's further keys fold.
	full := NewRuntimeRefusalSignals(nil)
	for i := range runtimeRefusalGateKeys {
		r := runtimeRefusal()
		r.PeerAddress = netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)})
		in, _ := DeriveRuntimeRefusalSignal(r)
		if !full.firstOfSecond(in) {
			t.Fatalf("key %d refused below the bound", i)
		}
	}
	r := runtimeRefusal()
	r.PeerAddress = netip.MustParseAddr("192.0.2.1")
	in, _ = DeriveRuntimeRefusalSignal(r)
	if full.firstOfSecond(in) || len(full.seen) != runtimeRefusalGateKeys {
		t.Fatal("the gate grew past its bound")
	}
}
