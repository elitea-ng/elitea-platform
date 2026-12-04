package internaltoolgrpc_test

import (
	"context"
	"crypto/rand"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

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
		ActorUserID:       41,
		ProjectID:         7,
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
		Scope: &runtimev1.InternalToolScopeV1{ProjectId: 7, Scope: "elitea_core/builder"},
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
		Scope: &runtimev1.InternalToolScopeV1{ProjectId: 99, Scope: "elitea_core/builder"},
	})
	if status.Code(err) != codes.PermissionDenied || hits.Load() != beforeHits {
		t.Fatalf("expected PermissionDenied without handler call, got err=%v hits=%d", err, hits.Load())
	}

	// 3. Revoked epoch rejected at gRPC boundary.
	checker.verdict.Epoch = 5
	_, err = server.ListTools(ctx, &runtimev1.InternalToolListRequestV1{
		Scope: &runtimev1.InternalToolScopeV1{ProjectId: 7, Scope: "elitea_core/builder"},
	})
	if status.Code(err) != codes.PermissionDenied || hits.Load() != beforeHits {
		t.Fatalf("expected PermissionDenied on revoked epoch, got err=%v", err)
	}

	// 4. Backward compatibility: direct actor bearer token without eio1. still passes through.
	compatCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("authorization", "Bearer pat_direct_token"))
	if _, err := server.ListTools(compatCtx, &runtimev1.InternalToolListRequestV1{
		Scope: &runtimev1.InternalToolScopeV1{ProjectId: 7, Scope: "elitea_core/builder"},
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
		Scope: &runtimev1.InternalToolScopeV1{ProjectId: 7, Scope: "elitea_core/builder"},
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected fail-closed PermissionDenied when verifier nil, got %v", err)
	}
}
