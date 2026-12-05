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
	want := []string{"plane:output", "rpc:Publish", "reason:workload_session_not_accepted"}
	if in.Type != "access.authn_failed" || in.Disposition != DispositionRejected || !slices.Equal(in.Labels, want) ||
		in.API != "elitea.runtime.v1.ExecutionOutputService/Publish" || in.ClientKey != "spiffe://elitea.test/workload/worker-1" ||
		in.Actor != (InputActor{Type: "unknown", Role: "subject"}) || in.ProjectID != 0 || in.SourceService != "" ||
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

func TestARuntimeRefusalOutsideTheClosedSetsIsNotASignal(t *testing.T) {
	r := runtimeRefusal()
	r.Plane = "content"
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

// The client key is bounded: an identity above 64 bytes keeps a prefix and
// a digest of the whole, and fits the ledger's bound; with no identity, the
// address keys as the limiter keys it.
func TestARuntimeRefusalClientKeyIsBounded(t *testing.T) {
	r := runtimeRefusal()
	r.PeerIdentity = "spiffe://elitea.test/" + strings.Repeat("a", 80)
	key := r.ClientKey()
	other := r
	other.PeerIdentity += "b"
	if len(key) != 64 || !strings.HasPrefix(key, "spiffe://elitea.test/") || key == other.ClientKey() {
		t.Fatalf("key %q (%d) / %q", key, len(key), other.ClientKey())
	}
	in, _ := DeriveRuntimeRefusalSignal(r)
	if err := checkInputShape(in); err != nil {
		t.Fatalf("shape: %v", err)
	}
	r.PeerIdentity = ""
	if r.ClientKey() != "10.0.0.9" {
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
	server.WithRefusalSignals(countingRuntimeSink{next: RuntimeRefusalSignals{Buffer: b}, n: &offered})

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
