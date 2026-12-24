package control

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	grpcpeer "google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	code "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/codesandbox"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
)

// recordingSink records every refusal the server hands it (ADR-0058 E2.4b).
type recordingSink struct {
	mu  sync.Mutex
	got []runtimesignal.Refusal
}

func (r *recordingSink) WorkloadRefused(x runtimesignal.Refusal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, x)
}

func (r *recordingSink) refusals() []runtimesignal.Refusal {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]runtimesignal.Refusal(nil), r.got...)
}

// signalExecution is an execution id in the form admission mints (32
// lower-case hex digits), so the refusal carries it.
const signalExecution = "0123456789abcdef0123456789abcdef"

// signalLease is validLease with an execution id the signal may carry.
func signalLease() domain.ActiveLease {
	lease := validLease()
	lease.Fence.ExecutionID = signalExecution
	lease.Fence.WorkloadSessionID = "ws-7c1f0e2d-secret"
	lease.Fence.ProducerID = "pr-9a2e4b6c-secret"
	return lease
}

// peerContext is a call from a verified workload at a TCP address.
func peerContext(t *testing.T, identity string) context.Context {
	t.Helper()
	uri, err := url.Parse(identity)
	if err != nil {
		t.Fatal(err)
	}
	certificate := &x509.Certificate{Raw: []byte{1}, URIs: []*url.URL{uri}}
	state := tls.ConnectionState{PeerCertificates: []*x509.Certificate{certificate}, VerifiedChains: [][]*x509.Certificate{{certificate}}}
	return grpcpeer.NewContext(t.Context(), &grpcpeer.Peer{
		Addr:     &net.TCPAddr{IP: net.ParseIP("10.1.2.3"), Port: 40123},
		AuthInfo: credentials.TLSInfo{State: state},
	})
}

type refusingRPC struct {
	rpc string
	// execution is the execution id the signal must carry ("" for none).
	execution string
	call      func(ctx context.Context, s *Server) (refused bool, retryable bool, err error)
}

// refusingServer is a control server whose workload authorizer refuses
// with refusal, every optional service composed so each RPC reaches its
// workload check.
func refusingServer(t *testing.T, refusal error, sink runtimesignal.Sink) *Server {
	t.Helper()
	return refusingServerWith(t, refusal, nil, sink)
}

// refusingServerWith is refusingServer with verifier in place of the real
// test verifier (nil keeps it).
func refusingServerWith(t *testing.T, refusal error, verifier CommandVerifier, sink runtimesignal.Sink) *Server {
	t.Helper()
	calls := []string{}
	lease := signalLease()
	config := testControlServerConfig()
	config.IndexRemovals = &indexRemoverStub{}
	issuer, err := NewSandboxGrantIssuer("key-1", ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32)), []string{"sandbox-prod"}, func() time.Time { return time.Unix(1000, 0) })
	if err != nil {
		t.Fatal(err)
	}
	config.SandboxGrants = issuer
	fixture := compiledSnapshotFixture(t)
	config.CompiledSnapshots, config.CompiledProfiles = fixture.config.CompiledSnapshots, fixture.config.CompiledProfiles
	config.OriginalCodeWorkspaces = fixture.config.OriginalCodeWorkspaces
	if verifier == nil {
		verifier = verifierSpy{calls: &calls, verifier: newTestVerifier(t)}
	}
	server, err := NewServer(config, workloadAuthorizerStub{calls: &calls, err: refusal},
		verifier,
		checkpointControllerStub{claimControllerStub: claimControllerStub{calls: &calls, lease: lease}},
		inputResolverStub{calls: &calls, manifest: validManifest()}, &settlementControllerStub{calls: &calls})
	if err != nil {
		t.Fatal(err)
	}
	return server.
		WithSteeringMessages(&steeringClaimerStub{}).
		WithEgressSummaries(&egressSummariesStub{calls: &calls}).
		WithRunSteps(&runStepsStub{calls: &calls}).
		WithDelegationAssertions(&delegationAssertionsStub{calls: &calls}).
		WithBrowserSessions(&browserSessionsStub{calls: &calls}, []string{testBrowserAudience}).
		WithEphemeralAgents(&ephemeralAgentsStub{calls: &calls}).
		WithRefusalSignals(sink)
}

// inBand reads an in-band rejection.
func inBand(response rejectionCarrier, err error) (bool, bool, error) {
	if err != nil {
		return false, false, err
	}
	r := response.GetRejection()
	if r == nil {
		return false, false, nil
	}
	if r.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE {
		return true, true, nil
	}
	return r.GetCode() == runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_AUTHENTICATION_FAILED, false, nil
}

// statusAnswer reads a gRPC status answer.
func statusAnswer(err error) (bool, bool, error) {
	switch status.Code(err) {
	case codes.Unauthenticated:
		return true, false, nil
	case codes.Unavailable:
		return true, true, nil
	}
	return false, false, err
}

// workloadRefusingRPCs is every control RPC that answers a refused
// workload session through workloadRefusal or workloadRefusalStatus.
func workloadRefusingRPCs(t *testing.T) []refusingRPC {
	lease := signalLease()
	fence, identity := fenceProto(lease.Fence), identityForFence(lease.Fence)
	snapshot := compiledSnapshotFixture(t).request
	sandbox := &runtimev1.AuthorizeSandboxJobRequestV1{Identity: identity, Fence: fence, ActivationId: "node/activation-1", RequestDigest: bytes.Repeat([]byte{3}, 32), Audience: "sandbox-prod"}
	checkpoint := &runtimev1.AuthorizeAgentModelCheckpointRequestV1{Identity: identity, Fence: fence, CheckpointDigest: &runtimev1.DigestV1{Algorithm: runtimev1.DigestAlgorithmV1_DIGEST_ALGORITHM_V1_SHA256, Value: bytes.Repeat([]byte{1}, 32)}}
	runSteps := &runtimev1.ReportRunStepsRequestV1{Identity: identity, Fence: fence}
	return []refusingRPC{
		{"ClaimCommand", "", func(ctx context.Context, s *Server) (bool, bool, error) {
			return inBand(s.ClaimCommand(ctx, &runtimev1.ClaimCommandRequestV1{WorkloadSessionId: "session-1", ProducerId: "producer-1"}))
		}},
		{"BeginExecution", signalExecution, func(ctx context.Context, s *Server) (bool, bool, error) {
			return inBand(s.BeginExecution(ctx, &runtimev1.BeginExecutionRequestV1{Identity: identity, Fence: fence}))
		}},
		{"AuthorizeInvocation", signalExecution, func(ctx context.Context, s *Server) (bool, bool, error) {
			return inBand(s.AuthorizeInvocation(ctx, &runtimev1.AuthorizeInvocationRequestV1{Identity: identity, Fence: fence}))
		}},
		{"AuthorizeAgentModelCheckpoint", signalExecution, func(ctx context.Context, s *Server) (bool, bool, error) {
			return inBand(s.AuthorizeAgentModelCheckpoint(ctx, checkpoint))
		}},
		{"RenewLease", signalExecution, func(ctx context.Context, s *Server) (bool, bool, error) {
			return inBand(s.RenewLease(ctx, &runtimev1.RenewLeaseRequestV1{IdempotencyKey: "renew-1", Identity: identity, Fence: fence}))
		}},
		{"ObserveDesiredState", signalExecution, func(ctx context.Context, s *Server) (bool, bool, error) {
			return inBand(s.ObserveDesiredState(ctx, &runtimev1.ObserveDesiredStateRequestV1{Identity: identity, Fence: fence}))
		}},
		{"PrepareSettlement", signalExecution, func(ctx context.Context, s *Server) (bool, bool, error) {
			return inBand(s.PrepareSettlement(ctx, &runtimev1.PrepareSettlementRequestV1{
				IdempotencyKey: "settle-1", Identity: identity, Fence: fence,
				Proposal: &runtimev1.SettlementProposalV1{PrepareIdempotencyKey: "settle-1"},
			}))
		}},
		{"RemoveIndex", signalExecution, func(ctx context.Context, s *Server) (bool, bool, error) {
			return inBand(s.RemoveIndex(ctx, validRemoveIndexRequest(lease.Fence)))
		}},
		{"ClaimSteeringMessages", signalExecution, func(ctx context.Context, s *Server) (bool, bool, error) {
			return inBand(s.ClaimSteeringMessages(ctx, steeringRequestFor(lease.Fence)))
		}},
		{"ReportEgressSummary", signalExecution, func(ctx context.Context, s *Server) (bool, bool, error) {
			return inBand(s.ReportEgressSummary(ctx, egressSummaryRequestFor(lease.Fence)))
		}},
		{"ReportRunSteps", signalExecution, func(ctx context.Context, s *Server) (bool, bool, error) {
			return inBand(s.ReportRunSteps(ctx, runSteps))
		}},
		{"MintDelegationAssertion", signalExecution, func(ctx context.Context, s *Server) (bool, bool, error) {
			return inBand(s.MintDelegationAssertion(ctx, mintRequestFor(lease.Fence, "https://mcp.example.com/mcp")))
		}},
		{"ReportBrowserSession", signalExecution, func(ctx context.Context, s *Server) (bool, bool, error) {
			return inBand(s.ReportBrowserSession(ctx, browserSessionRequestFor(lease.Fence)))
		}},
		{"ReportEphemeralAgents", signalExecution, func(ctx context.Context, s *Server) (bool, bool, error) {
			return inBand(s.ReportEphemeralAgents(ctx, ephemeralAgentsRequestFor(lease.Fence, ephemeralAgentWire())))
		}},
		{"AuthorizeSandboxJob", signalExecution, func(ctx context.Context, s *Server) (bool, bool, error) {
			_, err := s.AuthorizeSandboxJob(ctx, sandbox)
			return statusAnswer(err)
		}},
		{"AuthorizeRustCompiledSnapshot", signalExecution, func(ctx context.Context, s *Server) (bool, bool, error) {
			_, err := s.AuthorizeRustCompiledSnapshot(ctx, snapshot)
			return statusAnswer(err)
		}},
	}
}

// Every control RPC that refuses a workload session gives exactly one
// signal: plane control, its RPC, reason workload_session_not_accepted, the
// verified peer identity as the client key and the execution the request
// named. An unreadable session registry gives none and stays retryable.
func TestEveryWorkloadRefusalOfTheControlServerGivesOneSignal(t *testing.T) {
	const peerIdentity = "spiffe://elitea.test/workload/intruder"
	for _, rpc := range workloadRefusingRPCs(t) {
		t.Run(rpc.rpc, func(t *testing.T) {
			sink := &recordingSink{}
			server := refusingServer(t, errSessionNotAccepted, sink)
			refused, retryable, err := rpc.call(peerContext(t, peerIdentity), server)
			if err != nil || !refused || retryable {
				t.Fatalf("answer refused=%v retryable=%v err=%v, want a non-retryable authentication refusal", refused, retryable, err)
			}
			got := sink.refusals()
			if len(got) != 1 {
				t.Fatalf("%d signals, want 1: %+v", len(got), got)
			}
			r := got[0]
			if r.Plane != runtimesignal.PlaneControl || r.RPC != rpc.rpc || r.Service != controlService ||
				r.Reason != runtimesignal.ReasonWorkloadSessionNotAccepted || r.ClientKey() != "10.1.2.3" || r.PeerLabel() != "peer:"+peerIdentity ||
				r.PeerAddress.String() != "10.1.2.3" || r.ExecutionID != rpc.execution || r.Time.IsZero() {
				t.Fatalf("refusal = %+v (client key %q)", r, r.ClientKey())
			}
			assertNoSecretInRefusal(t, r)
		})
		t.Run(rpc.rpc+"/session store unavailable", func(t *testing.T) {
			sink := &recordingSink{}
			server := refusingServer(t, errSessionStoreDown, sink)
			refused, retryable, err := rpc.call(peerContext(t, peerIdentity), server)
			if err != nil || !refused || !retryable {
				t.Fatalf("answer refused=%v retryable=%v err=%v, want the retryable dependency answer", refused, retryable, err)
			}
			if got := sink.refusals(); len(got) != 0 {
				t.Fatalf("a retryable dependency fault gave signals: %+v", got)
			}
		})
	}
}

// A peer with no verified identity is keyed by its address; one with no
// address and no identity has no client key.
func TestARefusedPeerWithoutIdentityIsKeyedByItsAddress(t *testing.T) {
	sink := &recordingSink{}
	server := refusingServer(t, errSessionNotAccepted, sink)
	ctx := grpcpeer.NewContext(t.Context(), &grpcpeer.Peer{Addr: &net.TCPAddr{IP: net.ParseIP("2001:db8:1:2:3:4:5:6"), Port: 1}})
	if _, err := server.ClaimCommand(ctx, &runtimev1.ClaimCommandRequestV1{WorkloadSessionId: "s", ProducerId: "p"}); err != nil {
		t.Fatal(err)
	}
	if _, err := server.ClaimCommand(t.Context(), &runtimev1.ClaimCommandRequestV1{WorkloadSessionId: "s", ProducerId: "p"}); err != nil {
		t.Fatal(err)
	}
	got := sink.refusals()
	if len(got) != 2 || got[0].ClientKey() != "2001:db8:1:2::/64" || got[1].ClientKey() != "" {
		t.Fatalf("refusals = %+v", got)
	}
}

// An execution id that is not in the form Main mints is caller-supplied
// text and is left out.
func TestAnExecutionIDOutsideTheMintedFormIsLeftOut(t *testing.T) {
	sink := &recordingSink{}
	server := refusingServer(t, errSessionNotAccepted, sink)
	lease := signalLease()
	identity := identityForFence(lease.Fence)
	for _, id := range []string{"execution-1", "<script>", strings.Repeat("A", 32), "0123456789ABCDEF0123456789ABCDEF"} {
		identity.ExecutionId = id
		if _, err := server.BeginExecution(t.Context(), &runtimev1.BeginExecutionRequestV1{Identity: identity, Fence: fenceProto(lease.Fence)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range sink.refusals() {
		if r.ExecutionID != "" {
			t.Fatalf("execution id %q was kept", r.ExecutionID)
		}
	}
}

// A signed command that does not verify gives one signal with reason
// command_authentication and no execution id (the command's fields are
// unauthenticated bytes); the answer is the same AUTHENTICATION_FAILED.
func TestTheSignedCommandRefusalGivesOneSignal(t *testing.T) {
	calls := []string{}
	sink := &recordingSink{}
	server, err := NewServer(testControlServerConfig(), workloadAuthorizerStub{calls: &calls},
		sandboxVerifierStub{err: ErrCommandAuthentication}, claimControllerStub{calls: &calls},
		inputResolverStub{calls: &calls}, &settlementControllerStub{calls: &calls})
	if err != nil {
		t.Fatal(err)
	}
	server.WithRefusalSignals(sink)
	response, err := server.ClaimCommand(peerContext(t, "spiffe://elitea.test/workload/runner"), &runtimev1.ClaimCommandRequestV1{
		WorkloadSessionId: "session-1", ProducerId: "producer-1",
		SignedCommand: &runtimev1.SignedWorkerCommandEnvelopeV1{KeyId: "forged-key", WorkerCommandBytes: []byte("forged command bytes"), Signature: []byte("forged signature")},
	})
	if err != nil || response.GetRejection().GetCode() != runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_AUTHENTICATION_FAILED {
		t.Fatalf("response=%v err=%v", response, err)
	}
	got := sink.refusals()
	if len(got) != 1 || got[0].Reason != runtimesignal.ReasonCommandAuthentication || got[0].RPC != "ClaimCommand" || got[0].ExecutionID != "" {
		t.Fatalf("refusals = %+v", got)
	}
	assertNoSecretInRefusal(t, got[0], "forged command bytes", "forged signature")

	// Any other verify failure (a malformed command) is not authentication.
	sink2 := &recordingSink{}
	other, err := NewServer(testControlServerConfig(), workloadAuthorizerStub{calls: &calls},
		sandboxVerifierStub{err: ErrMalformedWorkerCommand}, claimControllerStub{calls: &calls},
		inputResolverStub{calls: &calls}, &settlementControllerStub{calls: &calls})
	if err != nil {
		t.Fatal(err)
	}
	other.WithRefusalSignals(sink2)
	if _, err := other.ClaimCommand(t.Context(), &runtimev1.ClaimCommandRequestV1{WorkloadSessionId: "s", ProducerId: "p"}); err != nil {
		t.Fatal(err)
	}
	if got := sink2.refusals(); len(got) != 0 {
		t.Fatalf("a malformed command gave signals: %+v", got)
	}
}

// The two sandbox RPCs answer a signed command that does not verify with
// PermissionDenied (unchanged) and raise command_authentication, with no
// execution id (the command's fields are unauthenticated). Any other
// verify failure raises nothing.
func TestTheSandboxRPCsSignedCommandRefusalGivesOneSignal(t *testing.T) {
	lease := signalLease()
	fence, identity := fenceProto(lease.Fence), identityForFence(lease.Fence)
	forged := &runtimev1.SignedWorkerCommandEnvelopeV1{KeyId: "forged-key", WorkerCommandBytes: []byte("forged command bytes"), Signature: []byte("forged signature")}
	snapshot := compiledSnapshotFixture(t).request
	snapshot.SignedCommand = forged
	sandbox := &runtimev1.AuthorizeSandboxJobRequestV1{Identity: identity, Fence: fence, ActivationId: "node/activation-1",
		RequestDigest: bytes.Repeat([]byte{3}, 32), Audience: "sandbox-prod", SignedCommand: forged}
	calls := map[string]func(ctx context.Context, s *Server) error{
		"AuthorizeSandboxJob": func(ctx context.Context, s *Server) error {
			_, err := s.AuthorizeSandboxJob(ctx, sandbox)
			return err
		},
		"AuthorizeRustCompiledSnapshot": func(ctx context.Context, s *Server) error {
			_, err := s.AuthorizeRustCompiledSnapshot(ctx, snapshot)
			return err
		},
	}
	for rpc, call := range calls {
		t.Run(rpc, func(t *testing.T) {
			sink := &recordingSink{}
			server := refusingServerWith(t, nil, sandboxVerifierStub{err: ErrCommandAuthentication}, sink)
			if err := call(peerContext(t, "spiffe://elitea.test/workload/sandbox"), server); status.Code(err) != codes.PermissionDenied {
				t.Fatalf("answer %v, want PermissionDenied", err)
			}
			got := sink.refusals()
			if len(got) != 1 || got[0].Reason != runtimesignal.ReasonCommandAuthentication || got[0].RPC != rpc || got[0].ExecutionID != "" {
				t.Fatalf("refusals = %+v", got)
			}
			assertNoSecretInRefusal(t, got[0], "forged command bytes", "forged signature")
			other := &recordingSink{}
			server = refusingServerWith(t, nil, sandboxVerifierStub{err: ErrMalformedWorkerCommand}, other)
			if err := call(peerContext(t, "spiffe://elitea.test/workload/sandbox"), server); status.Code(err) != codes.PermissionDenied {
				t.Fatalf("answer %v, want PermissionDenied", err)
			}
			if got := other.refusals(); len(got) != 0 {
				t.Fatalf("a malformed command gave signals: %+v", got)
			}
		})
	}
}

// The two peer checks of AuthorizeRustCompiledSnapshot: no peer at all,
// and a peer without a verified chain. Each answers Unauthenticated, as
// before, and gives one peer_unverified signal.
func TestTheCompiledSnapshotPeerChecksGiveOneSignalEach(t *testing.T) {
	for name, ctxOf := range map[string]func(t *testing.T) context.Context{
		"no peer": func(t *testing.T) context.Context { return t.Context() },
		"unverified chain": func(t *testing.T) context.Context {
			certificate := &x509.Certificate{Raw: []byte{1}}
			state := tls.ConnectionState{PeerCertificates: []*x509.Certificate{certificate}}
			return grpcpeer.NewContext(t.Context(), &grpcpeer.Peer{
				Addr: &net.TCPAddr{IP: net.ParseIP("192.0.2.7"), Port: 5}, AuthInfo: credentials.TLSInfo{State: state},
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := compiledSnapshotFixture(t)
			calls := []string{}
			sink := &recordingSink{}
			server, err := NewServer(fixture.config, workloadAuthorizerStub{calls: &calls}, sandboxVerifierStub{command: fixture.command},
				claimControllerStub{calls: &calls, lease: fixture.lease}, inputResolverStub{calls: &calls, manifest: validManifest()}, &settlementControllerStub{calls: &calls})
			if err != nil {
				t.Fatal(err)
			}
			server.WithRefusalSignals(sink)
			if _, err := server.AuthorizeRustCompiledSnapshot(ctxOf(t), fixture.request); status.Code(err) != codes.Unauthenticated {
				t.Fatalf("err = %v, want Unauthenticated", err)
			}
			got := sink.refusals()
			if len(got) != 1 || got[0].Reason != runtimesignal.ReasonPeerUnverified || got[0].RPC != "AuthorizeRustCompiledSnapshot" ||
				got[0].PeerIdentity != "" || got[0].ExecutionID != fixture.lease.Fence.ExecutionID {
				t.Fatalf("refusals = %+v", got)
			}
			if name == "unverified chain" && got[0].ClientKey() != "192.0.2.7" {
				t.Fatalf("client key %q", got[0].ClientKey())
			}
		})
	}
}

// A refusal never waits for the signal: with a sink whose consumer never
// reads (a channel nobody drains, dropping when full), 1 000 concurrent
// refused claims return inside an RPC deadline. The same with the real
// request-path buffer and an ingest that never returns is
// internal/securitysignal TestRuntimeRefusalsNeverWaitForAStuckIngest.
func TestRefusedClaimsNeverWaitForTheSignal(t *testing.T) {
	stalled := make(chan runtimesignal.Refusal, 1)
	server, err := NewServer(testControlServerConfig(), refusingAuthorizer{}, newTestVerifier(t),
		claimControllerStub{calls: &[]string{}}, inputResolverStub{calls: &[]string{}}, &settlementControllerStub{calls: &[]string{}})
	if err != nil {
		t.Fatal(err)
	}
	server.WithRefusalSignals(handOff(stalled))
	ctx, cancel := context.WithTimeout(peerContext(t, "spiffe://elitea.test/workload/intruder"), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for range 1000 {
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
		t.Fatal("1 000 refused claims did not return inside the deadline")
	}
}

// refusingAuthorizer refuses every workload; safe for concurrent use.
type refusingAuthorizer struct{}

func (refusingAuthorizer) AuthorizeWorkload(context.Context, string, string) (string, error) {
	return "", errSessionNotAccepted
}

// handOff is a non-blocking sink over a channel nobody drains.
type handOff chan runtimesignal.Refusal

func (h handOff) WorkloadRefused(r runtimesignal.Refusal) {
	select {
	case h <- r:
	default:
	}
}

// assertNoSecretInRefusal fails when a refusal holds the workload session
// id, the producer id, the fence token, certificate bytes or any of extra.
func assertNoSecretInRefusal(t *testing.T, r runtimesignal.Refusal, extra ...string) {
	t.Helper()
	lease := signalLease()
	token := hex.EncodeToString(lease.Fence.Token[:])
	text := fmt.Sprintf("%#v %s %s", r, r.ClientKey(), r.API())
	for _, secret := range append([]string{"session-1", "producer-1", lease.Fence.WorkloadSessionID, lease.Fence.ProducerID, token, "\x01"}, extra...) {
		if strings.Contains(text, secret) {
			t.Fatalf("refusal %s holds %q", text, secret)
		}
	}
}

// snapshotFixture is a compiled snapshot request that reaches the peer
// checks (the same fixture as code_workspace_compile_test.go's compile case).
type snapshotFixture struct {
	config  ServerConfig
	request *runtimev1.AuthorizeRustCompiledSnapshotRequestV1
	command *runtimev1.WorkerCommandV1
	lease   domain.ActiveLease
}

func compiledSnapshotFixture(t *testing.T) snapshotFixture {
	t.Helper()
	lease := signalLease()
	identity := identityForFence(lease.Fence)
	identity.TenantId = "tenant"
	identity.ResourceProjectId = "00000000-0000-0000-0000-000000000002"
	command := &runtimev1.WorkerCommandV1{CommandId: lease.Fence.CommandID, ExecutionId: lease.Fence.ExecutionID, Generation: lease.Fence.Generation, TenantId: "tenant", ResourceProjectId: "00000000-0000-0000-0000-000000000002", CommandType: runtimev1.WorkerCommandTypeV1_WORKER_COMMAND_TYPE_V1_AGENT_EXECUTE_APPLICATION}
	raw, err := os.ReadFile("testdata/compiled-snapshot-v1/binding.json")
	if err != nil {
		t.Fatal(err)
	}
	binding, err := domain.ParseRustSnapshotBinding(raw)
	if err != nil {
		t.Fatal(err)
	}
	binding.TenantID, binding.ProjectID, binding.PolicyRevision = "tenant", objectids.ProjectIDFromTestNumber(2), "cargo-broker-execute-v1"
	binding.SourceSHA256 = code.Digest([]byte("fn main(){}"))
	fixture, err := os.ReadFile("../../../../../../libs/proto/elitea/runtime/v1/code_prepared_workspace_both_v5.json")
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.Index(fixture, []byte(`,"workspace":`))
	if at < 0 {
		t.Fatal("workspace fixture missing")
	}
	base := []byte(`{"revision":5,"language":"rust","source":"fn main(){}","input":{},"image_digest":"` + binding.ExecutionImageDigest + `","policy_revision":"cargo-broker-execute-v1","timeout_seconds":10}`)
	prepared := append(bytes.TrimSuffix(base, []byte("}")), fixture[at:]...)
	job, err := storage.ParseCodePreparedRequest(prepared)
	if err != nil {
		t.Fatal(err)
	}
	binding.BasePreparedRequestSHA256 = job.Fingerprint
	bindingJSON, err := domain.SnapshotJSON(binding)
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := domain.NewRustSnapshotProfiles([]domain.RustSnapshotProfile{{Binding: binding, DependencyBundleSHA256: job.DependencyBundleSHA256}})
	if err != nil {
		t.Fatal(err)
	}
	reference := code.OriginalVisitRef{VisitID: strings.Repeat("4", 64), Revision: 1, DigestSHA256: strings.Repeat("5", 64)}
	issuer, err := NewSandboxGrantIssuer("key-1", ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32)), []string{"sandbox-prod"}, func() time.Time { return time.Unix(1000, 0) })
	if err != nil {
		t.Fatal(err)
	}
	config := testControlServerConfig()
	config.SandboxGrants = issuer
	config.CompiledSnapshots = &compiledIndexStub{}
	config.CompiledProfiles = profiles
	config.OriginalCodeWorkspaces = &workspaceCompileAuthorizerStub{ref: reference, fingerprint: job.Fingerprint}
	request := &runtimev1.AuthorizeRustCompiledSnapshotRequestV1{
		Identity: identity, Fence: fenceProto(lease.Fence), ActivationId: "node/compile", Audience: "sandbox-prod",
		Purpose: runtimev1.RustCompiledSnapshotPurposeV1_RUST_COMPILED_SNAPSHOT_PURPOSE_V1_COMPILE, PreparedJobJson: prepared, BindingJson: bindingJSON,
		OriginalCodeVisit: &runtimev1.OriginalCodeVisitRefV1{VisitId: reference.VisitID, Revision: 1, DigestSha256: reference.DigestSHA256},
	}
	return snapshotFixture{config: config, request: request, command: command, lease: lease}
}
