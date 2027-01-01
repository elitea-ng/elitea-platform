package internaltoolgrpc_test

import (
	"context"
	"crypto/rand"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/internaltoolgrpc"
)

type staticContextChecker struct {
	verdict mcp.ContextLivenessVerdict
}

func (s *staticContextChecker) CheckContext(_ context.Context, _ mcp.InternalOBOClaims) (mcp.ContextLivenessVerdict, error) {
	return s.verdict, nil
}

func TestInternalToolServiceEnforcesOBOTokenAndKeepsBearerCompat(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	signer, err := mcp.NewInternalOBOSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	checker := &staticContextChecker{
		verdict: mcp.ContextLivenessVerdict{Alive: true, Epoch: 4, LeaseExpiresAt: time.Now().Add(5 * time.Minute)},
	}
	verifier, err := mcp.NewInternalOBOVerifier(signer, checker)
	if err != nil {
		t.Fatal(err)
	}

	readToken, err := signer.Mint(mcp.InternalOBOMintRequest{
		Ctx:               "grpc-ctx-1",
		ActorUserID:       objectids.UserIDFromTestNumber(41),
		ProjectID:         objectids.ProjectIDFromTestNumber(7),
		AllowedOperations: []string{mcp.OBOOpRead},
		Epoch:             4,
		ExecutionLeaseExp: time.Now().Add(5 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}

	var seenAuth atomic.Value
	var hits atomic.Int32
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		seenAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`))
	})

	server, err := internaltoolgrpc.NewServer(handler, nil)
	if err != nil {
		t.Fatal(err)
	}
	server.WithInternalOBO(verifier)

	// 1. Valid eio1. token in x-elitea-internal-obo is verified and forwarded as Bearer eio1.
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("x-elitea-internal-obo", readToken))
	resp, err := server.ListTools(ctx, &runtimev1.InternalToolListRequestV1{
		Scope: &runtimev1.InternalToolScopeV1{ProjectId: "00000000-0000-0000-0000-000000000007", Scope: "elitea_core/builder"},
	})
	if err != nil || resp == nil {
		t.Fatalf("expected valid OBO ListTools success, got err=%v", err)
	}
	if authHdr, _ := seenAuth.Load().(string); authHdr != "Bearer "+readToken {
		t.Fatalf("expected forwarded OBO bearer, got %q", authHdr)
	}

	// 2. Wrong project in eio1. rejected with PermissionDenied before hitting handler.
	beforeHits := hits.Load()
	_, err = server.ListTools(ctx, &runtimev1.InternalToolListRequestV1{
		Scope: &runtimev1.InternalToolScopeV1{ProjectId: "00000000-0000-0000-0000-000000000099", Scope: "elitea_core/builder"},
	})
	if status.Code(err) != codes.PermissionDenied || hits.Load() != beforeHits {
		t.Fatalf("expected PermissionDenied without handler call, got err=%v hits=%d", err, hits.Load())
	}

	// 3. Revoked epoch rejected at gRPC boundary.
	checker.verdict.Epoch = 5
	_, err = server.ListTools(ctx, &runtimev1.InternalToolListRequestV1{
		Scope: &runtimev1.InternalToolScopeV1{ProjectId: "00000000-0000-0000-0000-000000000007", Scope: "elitea_core/builder"},
	})
	if status.Code(err) != codes.PermissionDenied || hits.Load() != beforeHits {
		t.Fatalf("expected PermissionDenied on revoked epoch, got err=%v", err)
	}

	// 4. Backward compatibility: direct actor bearer token without eio1. still passes through.
	compatCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer pat_direct_token"))
	if _, err := server.ListTools(compatCtx, &runtimev1.InternalToolListRequestV1{
		Scope: &runtimev1.InternalToolScopeV1{ProjectId: "00000000-0000-0000-0000-000000000007", Scope: "elitea_core/builder"},
	}); err != nil {
		t.Fatalf("expected direct bearer compatibility, got %v", err)
	}
	if authHdr, _ := seenAuth.Load().(string); !strings.HasPrefix(authHdr, "Bearer pat_direct_token") {
		t.Fatalf("expected direct bearer preserved, got %q", authHdr)
	}

	// 5. Fail closed when server has no OBO validator configured and eio1. is supplied.
	noOBOServer, err := internaltoolgrpc.NewServer(handler, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = noOBOServer.ListTools(ctx, &runtimev1.InternalToolListRequestV1{
		Scope: &runtimev1.InternalToolScopeV1{ProjectId: "00000000-0000-0000-0000-000000000007", Scope: "elitea_core/builder"},
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected fail-closed PermissionDenied when verifier nil, got %v", err)
	}

	// 6. Conflicting/multiple x-elitea-internal-obo headers or bearer mismatch fail closed.
	checker.verdict.Epoch = 4
	otherReadToken, err := signer.Mint(mcp.InternalOBOMintRequest{
		Ctx:               "grpc-ctx-2",
		ActorUserID:       objectids.UserIDFromTestNumber(41),
		ProjectID:         objectids.ProjectIDFromTestNumber(7),
		AllowedOperations: []string{mcp.OBOOpRead},
		Epoch:             4,
		ExecutionLeaseExp: time.Now().Add(5 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	dupCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		"x-elitea-internal-obo", readToken,
		"x-elitea-internal-obo", otherReadToken,
	))
	if _, err := server.ListTools(dupCtx, &runtimev1.InternalToolListRequestV1{
		Scope: &runtimev1.InternalToolScopeV1{ProjectId: "00000000-0000-0000-0000-000000000007", Scope: "elitea_core/builder"},
	}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied on duplicate x-elitea-internal-obo headers, got %v", err)
	}
	mismatchCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		"x-elitea-internal-obo", readToken,
		"authorization", "Bearer "+otherReadToken,
	))
	if _, err := server.ListTools(mismatchCtx, &runtimev1.InternalToolListRequestV1{
		Scope: &runtimev1.InternalToolScopeV1{ProjectId: "00000000-0000-0000-0000-000000000007", Scope: "elitea_core/builder"},
	}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied on header/bearer eio1 mismatch, got %v", err)
	}

	// 7. SearchCapabilities, DescribeCapability, AdmitDelegatedLaunch, and InvokeToolkit enforce OBO
	// while InvokeToolkit preserves actor/claim bearer on downstream HTTP request.
	runToken, err := signer.Mint(mcp.InternalOBOMintRequest{
		Ctx:               "grpc-ctx-1",
		ActorUserID:       objectids.UserIDFromTestNumber(41),
		ProjectID:         objectids.ProjectIDFromTestNumber(7),
		AllowedOperations: []string{mcp.OBOOpRead, mcp.OBOOpRun},
		Epoch:             4,
		ExecutionLeaseExp: time.Now().Add(5 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	orchHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/search"):
			_, _ = w.Write([]byte(`{"items":[],"total_matching":0,"note":"The project has 2 agents."}`))
		case strings.HasSuffix(r.URL.Path, "/describe"):
			_, _ = w.Write([]byte(`{"id":"00000000-0000-0000-0000-000000000005","version_id":"00000000-0000-0000-0000-000000000001","kind":"agent","name":"helper","trust":"project","spec_json":{}}`))
		case strings.HasSuffix(r.URL.Path, "/admit_launch"):
			_, _ = w.Write([]byte(`{"admitted":true,"application_id":"00000000-0000-0000-0000-000000000005","version_id":"00000000-0000-0000-0000-000000000001","kind":"agent","name":"helper"}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	})
	orchServer, err := internaltoolgrpc.NewServer(orchHandler, nil)
	if err != nil {
		t.Fatal(err)
	}
	orchServer.WithAdmitLaunchHandler(orchHandler).WithInternalOBO(verifier)

	// Read-only OBO token is refused on AdmitDelegatedLaunch and InvokeToolkit (need "run").
	if _, err := orchServer.AdmitDelegatedLaunch(ctx, &runtimev1.AdmitDelegatedLaunchRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", Kind: "agent", Id: "00000000-0000-0000-0000-000000000005"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected read-only OBO refused on AdmitDelegatedLaunch, got %v", err)
	}
	invokeStream := &recordingInvokeStream{ctx: ctx}
	if err := orchServer.InvokeToolkit(&runtimev1.InternalToolInvokeRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000012", ToolName: "search"}, invokeStream); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected read-only OBO refused on InvokeToolkit, got %v", err)
	}

	// Wrong project rejected on SearchCapabilities / DescribeCapability.
	if _, err := orchServer.SearchCapabilities(ctx, &runtimev1.SearchCapabilitiesRequestV1{ProjectId: "00000000-0000-0000-0000-000000000099"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected wrong-project OBO refused on SearchCapabilities, got %v", err)
	}
	if _, err := orchServer.DescribeCapability(ctx, &runtimev1.DescribeCapabilityRequestV1{ProjectId: "00000000-0000-0000-0000-000000000099", Kind: "agent", Id: "00000000-0000-0000-0000-000000000005"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected wrong-project OBO refused on DescribeCapability, got %v", err)
	}

	// Valid run OBO + actor bearer succeeds on all four RPCs and preserves actor bearer on InvokeToolkit.
	runCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		"x-elitea-internal-obo", runToken,
		"authorization", "Bearer pat_actor_claim",
	))
	found, err := orchServer.SearchCapabilities(runCtx, &runtimev1.SearchCapabilitiesRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007"})
	if err != nil {
		t.Fatalf("SearchCapabilities with valid OBO failed: %v", err)
	}
	if found.GetNote() != "The project has 2 agents." {
		t.Fatalf("the note of the search was lost: %q", found.GetNote())
	}
	if _, err := orchServer.DescribeCapability(runCtx, &runtimev1.DescribeCapabilityRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", Kind: "agent", Id: "00000000-0000-0000-0000-000000000005"}); err != nil {
		t.Fatalf("DescribeCapability with valid OBO failed: %v", err)
	}
	if _, err := orchServer.AdmitDelegatedLaunch(runCtx, &runtimev1.AdmitDelegatedLaunchRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", Kind: "agent", Id: "00000000-0000-0000-0000-000000000005"}); err != nil {
		t.Fatalf("AdmitDelegatedLaunch with valid OBO failed: %v", err)
	}
	invokeStream = &recordingInvokeStream{ctx: runCtx}
	if err := orchServer.InvokeToolkit(&runtimev1.InternalToolInvokeRequestV1{ProjectId: "00000000-0000-0000-0000-000000000007", ToolkitId: "00000000-0000-0000-0000-000000000012", ToolName: "search"}, invokeStream); err != nil {
		t.Fatalf("InvokeToolkit with valid OBO + actor bearer failed: %v", err)
	}
	if authHdr, _ := seenAuth.Load().(string); authHdr != "Bearer pat_actor_claim" {
		t.Fatalf("InvokeToolkit must preserve actor/claim bearer instead of overwriting with eio1., got %q", authHdr)
	}
}

type recordingInvokeStream struct {
	grpc.ServerStreamingServer[runtimev1.InternalToolInvokeFrameV1]
	ctx    context.Context
	frames []*runtimev1.InternalToolInvokeFrameV1
}

func (s *recordingInvokeStream) Context() context.Context { return s.ctx }
func (s *recordingInvokeStream) Send(frame *runtimev1.InternalToolInvokeFrameV1) error {
	s.frames = append(s.frames, frame)
	return nil
}
