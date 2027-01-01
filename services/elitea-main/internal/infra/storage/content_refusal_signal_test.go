package storage

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
)

type contentRefusalRecorder struct {
	mu  sync.Mutex
	got []runtimesignal.Refusal
}

func (r *contentRefusalRecorder) WorkloadRefused(x runtimesignal.Refusal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, x)
}

func (r *contentRefusalRecorder) take() []runtimesignal.Refusal {
	r.mu.Lock()
	defer r.mu.Unlock()
	got := r.got
	r.got = nil
	return got
}

// methodStream names the method a gRPC server would have dispatched.
type methodStream struct {
	grpc.ServerTransportStream
	method string
}

func (m methodStream) Method() string { return m.method }

const refusalExecution = "0123456789abcdef0123456789abcdef"

// contentRefusalServer has every optional route present (zero values: a
// refused call never reaches them) and the recording sink.
func contentRefusalServer(t *testing.T, sink runtimesignal.Sink) *ContentServer {
	t.Helper()
	server, err := NewContentServer(
		contentAuthorizerFunc(func(context.Context, ContentClaim) (ContentAuthorization, error) {
			t.Fatal("a refused call reached the authorizer")
			return ContentAuthorization{}, nil
		}),
		contentStoreFunc(func(context.Context, string, string, string, string) (io.ReadCloser, error) {
			t.Fatal("a refused call reached the store")
			return nil, nil
		}),
		0,
	)
	require.NoError(t, err)
	server.runtimeToken = &EliteaClientTokenService{}
	server.runtimeVersions = &RuntimeApplicationVersionService{}
	server.runtimeObjects = &RuntimeAttachmentObjectService{}
	server.runtimeBuilders = &RuntimeEntityBuilderService{}
	server.runtimeAgentMemory = &RuntimeAgentMemoryService{}
	server.runtimeHandFloor = &RuntimeHandFloorService{}
	server.runtimeWebhookGrant = &RuntimeWebhookGrantService{}
	server.runtimeDiscoveryClearance = &RuntimeDiscoveryClearanceService{}
	server.runtimeProposeAgent = &RuntimeProposeAgentService{}
	server.runtimeProposeDismissal = &RuntimeProposeDismissalService{}
	server.runtimeMarketplaceWorkforce = &RuntimeMarketplaceWorkforceService{}
	server.runtimeArtifacts = &RuntimeArtifactObjectService{}
	server.sandboxDepCache = &SandboxDependencyCacheService{}
	server.codeWorkspaces = &CodeWorkspaceService{}
	server.codeWorkspaceReads = &CodeWorkspaceReadServer{}
	server.runtimeHTTPActions = &RuntimeHTTPActionService{}
	server.credentialBroker = refusingRedeemer{}
	server.savedChildScopes = refusingChildScopes{}
	server.toolkitArtifacts = discoveryArtifactStoreFunc(nil)
	return server.WithRefusalSignals(sink)
}

type refusingRedeemer struct{ CredentialRedeemer }

type refusingChildScopes struct{ SavedChildScopeRegistry }

// Every RPC of the content plane that answers Unauthenticated raises one
// refusal of plane content (ADR-0058 E2.4d, issue 3340): with the RPC the
// server dispatched, peer_unverified without a verified certificate and
// claim_invalid with one, and the execution id the scope named. The answer
// is the plane's fixed Unauthenticated status either way.
func TestEveryContentPlaneAuthenticationRefusalRaisesItsSignal(t *testing.T) {
	scope := contentScope(refusalExecution, 1)
	body := []byte(`{}`)
	calls := map[string]func(*ContentServer, context.Context) error{
		"GetInput": func(s *ContentServer, ctx context.Context) error {
			_, _, err := collectInput(s, ctx, &runtimev1.GetInputRequestV1{Scope: scope, ContentId: "settings", ImmutableVersion: "v1"})
			return err
		},
		"GetEliteaClientToken": func(s *ContentServer, ctx context.Context) error {
			_, err := s.GetEliteaClientToken(ctx, &runtimev1.GetEliteaClientTokenRequestV1{Scope: scope})
			return err
		},
		"GetApplicationVersion": func(s *ContentServer, ctx context.Context) error {
			_, err := s.GetApplicationVersion(ctx, &runtimev1.GetApplicationVersionRequestV1{Scope: scope})
			return err
		},
		"GetAttachmentObject": func(s *ContentServer, ctx context.Context) error {
			_, err := s.GetAttachmentObject(ctx, &runtimev1.GetAttachmentObjectRequestV1{Scope: scope})
			return err
		},
		"WriteSkill": func(s *ContentServer, ctx context.Context) error {
			_, err := s.WriteSkill(ctx, &runtimev1.WriteSkillRequestV1{Scope: scope, RequestJson: body})
			return err
		},
		"RecallAgentMemory": func(s *ContentServer, ctx context.Context) error {
			_, err := s.RecallAgentMemory(ctx, &runtimev1.RecallAgentMemoryRequestV1{Scope: scope, RequestJson: body})
			return err
		},
		"HandFloor": func(s *ContentServer, ctx context.Context) error {
			_, err := s.HandFloor(ctx, &runtimev1.HandFloorRequestV1{Scope: scope, RequestJson: body})
			return err
		},
		"UseWebhookGrant": func(s *ContentServer, ctx context.Context) error {
			_, err := s.UseWebhookGrant(ctx, &runtimev1.UseWebhookGrantRequestV1{Scope: scope, RequestJson: body})
			return err
		},
		"CheckDiscoveryCall": func(s *ContentServer, ctx context.Context) error {
			_, err := s.CheckDiscoveryCall(ctx, &runtimev1.CheckDiscoveryCallRequestV1{Scope: scope, RequestJson: body})
			return err
		},
		"ReadArtifact": func(s *ContentServer, ctx context.Context) error {
			_, err := s.ReadArtifact(ctx, &runtimev1.ReadArtifactRequestV1{Scope: scope, RequestJson: body})
			return err
		},
		"ResolveCodeWorkspace": func(s *ContentServer, ctx context.Context) error {
			_, err := s.ResolveCodeWorkspace(ctx, &runtimev1.ResolveCodeWorkspaceRequestV1{Scope: scope, RequestJson: body})
			return err
		},
		"RedeemCredential": func(s *ContentServer, ctx context.Context) error {
			_, err := s.RedeemCredential(ctx, &runtimev1.RedeemCredentialRequestV1{Scope: scope})
			return err
		},
		"RegisterSavedChildScope": func(s *ContentServer, ctx context.Context) error {
			_, err := s.RegisterSavedChildScope(ctx, &runtimev1.RegisterSavedChildScopeRequestV1{Scope: scope, RegistrationJson: body})
			return err
		},
		"ExecuteHTTPAction": func(s *ContentServer, ctx context.Context) error {
			_, err := s.ExecuteHTTPAction(ctx, &runtimev1.ExecuteHTTPActionRequestV1{Scope: scope})
			return err
		},
		"PutToolkitDiscoveryResult": func(s *ContentServer, ctx context.Context) error {
			_, err := s.PutToolkitDiscoveryResult(ctx, &runtimev1.PutToolkitDiscoveryResultRequestV1{Scope: scope, ContentId: "c", ImmutableVersion: "v"})
			return err
		},
		"GetToolkitDiscoveryResult": func(s *ContentServer, ctx context.Context) error {
			_, err := s.GetToolkitDiscoveryResult(ctx, &runtimev1.GetToolkitDiscoveryResultRequestV1{Scope: scope, ContentId: "c", ImmutableVersion: "v"})
			return err
		},
		"LookupSandboxDependencyCache": func(s *ContentServer, ctx context.Context) error {
			_, err := s.LookupSandboxDependencyCache(ctx, &runtimev1.LookupSandboxDependencyCacheRequestV1{Scope: scope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: make([]byte, 32)})
			return err
		},
		"RecordSandboxDependencyCache": func(s *ContentServer, ctx context.Context) error {
			_, err := s.RecordSandboxDependencyCache(ctx, &runtimev1.RecordSandboxDependencyCacheRequestV1{Scope: scope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: make([]byte, 32), BundleRoot: strings.Repeat("a", 64)})
			return err
		},
	}
	for rpc, call := range calls {
		t.Run(rpc, func(t *testing.T) {
			sink := &contentRefusalRecorder{}
			server := contentRefusalServer(t, sink)
			for _, c := range []struct {
				name   string
				ctx    context.Context
				reason runtimesignal.Reason
			}{
				{"no certificate", context.Background(), runtimesignal.ReasonPeerUnverified},
				{"no claim", contentPeerContext(context.Background(), nil), runtimesignal.ReasonClaimInvalid},
			} {
				ctx := grpc.NewContextWithServerTransportStream(c.ctx, methodStream{method: "/" + contentService + "/" + rpc})
				requireContentCode(t, call(server, ctx), codes.Unauthenticated)
				got := sink.take()
				require.Len(t, got, 1, c.name)
				r := got[0]
				require.Equal(t, runtimesignal.PlaneContent, r.Plane, c.name)
				require.Equal(t, contentService, r.Service, c.name)
				require.Equal(t, rpc, r.RPC, c.name)
				require.Equal(t, c.reason, r.Reason, c.name)
				require.Equal(t, refusalExecution, r.ExecutionID, c.name)
			}
		})
	}
}

// The workspace reads carry their execution inside the signed grant, so
// their refusal names none; outside a gRPC server the RPC is still named.
func TestWorkspaceReadRefusalNamesItsRPC(t *testing.T) {
	sink := &contentRefusalRecorder{}
	server := contentRefusalServer(t, sink)
	_, err := server.ReadSandboxWorkspaceManifest(context.Background(), &runtimev1.ReadSandboxWorkspaceManifestRequestV1{RequestJson: []byte(`{}`)})
	requireContentCode(t, err, codes.Unauthenticated)
	_, err = server.ReadSandboxWorkspaceFile(contentPeerContext(context.Background(), nil), &runtimev1.ReadSandboxWorkspaceFileRequestV1{})
	requireContentCode(t, err, codes.Unauthenticated)
	got := sink.take()
	require.Len(t, got, 2)
	require.Equal(t, "ReadSandboxWorkspaceManifest", got[0].RPC)
	require.Equal(t, runtimesignal.ReasonPeerUnverified, got[0].Reason)
	require.Equal(t, "ReadSandboxWorkspaceFile", got[1].RPC)
	require.Equal(t, runtimesignal.ReasonClaimInvalid, got[1].Reason)
	require.Empty(t, got[0].ExecutionID+got[1].ExecutionID)
}

// A method of another service, or a caller-shaped method name, never
// becomes the signal's RPC; the server's own name is used instead.
func TestContentRefusalRPCIsNeverCallerText(t *testing.T) {
	for method, want := range map[string]string{
		"/" + contentService + "/GetInput":  "GetInput",
		"/elitea.runtime.v1.Other/GetInput": "fallback",
		"/" + contentService + "/":          "fallback",
		"/" + contentService + "/a/b":       "fallback",
		strings.Repeat("x", 10):             "fallback",
	} {
		ctx := grpc.NewContextWithServerTransportStream(context.Background(), methodStream{method: method})
		require.Equal(t, want, contentRPC(ctx, "fallback"), method)
	}
	require.Equal(t, "fallback", contentRPC(context.Background(), "fallback"))
}

// The refusal carries no claim id, fence, body or certificate: the Refusal
// type has no field for them, and a malformed execution id is left out.
func TestContentRefusalLeavesOutCallerShapedExecutionIDs(t *testing.T) {
	sink := &contentRefusalRecorder{}
	server := contentRefusalServer(t, sink)
	_, err := server.GetEliteaClientToken(contentPeerContext(context.Background(), nil),
		&runtimev1.GetEliteaClientTokenRequestV1{Scope: contentScope("tenant-7/secret?token=abc", 1)})
	requireContentCode(t, err, codes.Unauthenticated)
	got := sink.take()
	require.Len(t, got, 1)
	require.Empty(t, got[0].ExecutionID)
}

// Without a sink the answer is the same and nothing is sent.
func TestContentRefusalWithoutSinkAnswersTheSame(t *testing.T) {
	server := contentRefusalServer(t, nil)
	_, err := server.GetEliteaClientToken(context.Background(), &runtimev1.GetEliteaClientTokenRequestV1{Scope: contentScope(refusalExecution, 1)})
	requireContentCode(t, err, codes.Unauthenticated)
}

// A refusal in the shared document helper outside a gRPC server still
// names an RPC, so the signal is derived (an empty rpc is never sent).
func TestTheDocumentHelperRefusalNamesItsHelper(t *testing.T) {
	sink := &contentRefusalRecorder{}
	server := contentRefusalServer(t, sink)
	_, err := server.WriteSkill(context.Background(), &runtimev1.WriteSkillRequestV1{Scope: contentScope(refusalExecution, 1), RequestJson: []byte(`{}`)})
	requireContentCode(t, err, codes.Unauthenticated)
	got := sink.take()
	require.Len(t, got, 1)
	require.Equal(t, "claimedDocument", got[0].RPC)
}
