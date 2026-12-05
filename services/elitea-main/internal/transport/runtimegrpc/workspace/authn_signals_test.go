package workspace_test

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/workspace"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/workloadauth"
)

type recordingSink struct {
	mu  sync.Mutex
	got []runtimesignal.Refusal
}

func (r *recordingSink) WorkloadRefused(x runtimesignal.Refusal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, x)
}

func (r *recordingSink) take() []runtimesignal.Refusal {
	r.mu.Lock()
	defer r.mu.Unlock()
	got := r.got
	r.got = nil
	return got
}

type refuseWorkload struct{ err error }

func (r refuseWorkload) AuthorizeWorkload(context.Context, string, string) (string, error) {
	return "", r.err
}

const signalExecution = "0123456789abcdef0123456789abcdef"

func signalClaim() *runtimev1.WorkspaceClaimV1 {
	c := claim(2)
	c.Identity.ExecutionId = signalExecution
	return c
}

func dialRefusing(t *testing.T, refusal error, sink runtimesignal.Sink) runtimev1.WorkspaceStoreServiceClient {
	t.Helper()
	server, err := workspace.NewServer(refuseWorkload{err: refusal}, verifier{}, newStore(), nil)
	if err != nil {
		t.Fatal(err)
	}
	server.WithRefusalSignals(sink)
	codec, err := runtimegrpc.NewDirectionalStrictProtoCodec(64*1024, 80*1024)
	if err != nil {
		t.Fatal(err)
	}
	listener := bufconn.Listen(1 << 20)
	grpcServer := grpc.NewServer(runtimegrpc.StrictServerOptions(codec)...)
	runtimev1.RegisterWorkspaceStoreServiceServer(grpcServer, server)
	go func() { _ = grpcServer.Serve(listener) }()
	t.Cleanup(grpcServer.Stop)
	connection, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	return runtimev1.NewWorkspaceStoreServiceClient(connection)
}

// workspaceCall is one RPC and how to read its rejection code.
type workspaceCall struct {
	rpc  string
	call func(t *testing.T, client runtimev1.WorkspaceStoreServiceClient) runtimev1.RuntimeErrorCodeV1
}

func workspaceCalls() []workspaceCall {
	ctx := context.Background()
	return []workspaceCall{
		{"WorkspaceFetchPlan", func(t *testing.T, c runtimev1.WorkspaceStoreServiceClient) runtimev1.RuntimeErrorCodeV1 {
			return fetchAll(t, c, &runtimev1.WorkspaceFetchPlanRequestV1{Claim: signalClaim()})[0].GetRejection().GetCode()
		}},
		{"WorkspaceUpload", func(t *testing.T, c runtimev1.WorkspaceStoreServiceClient) runtimev1.RuntimeErrorCodeV1 {
			stream, err := c.WorkspaceUpload(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_ = stream.Send(&runtimev1.WorkspaceUploadFrameV1{Frame: &runtimev1.WorkspaceUploadFrameV1_Header{Header: &runtimev1.WorkspaceUploadHeaderV1{Claim: signalClaim(), Sha256: digest([]byte("x")), Bytes: 1}}})
			response, err := stream.CloseAndRecv()
			if err != nil {
				t.Fatal(err)
			}
			return response.GetRejection().GetCode()
		}},
		{"WorkspacePublish", func(t *testing.T, c runtimev1.WorkspaceStoreServiceClient) runtimev1.RuntimeErrorCodeV1 {
			old := cloudSHA
			request := publishRequest(2, &old)
			request.Claim = signalClaim()
			response, err := c.WorkspacePublish(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			return response.GetRejection().GetCode()
		}},
		{"WorkspaceEnvSecret", func(t *testing.T, c runtimev1.WorkspaceStoreServiceClient) runtimev1.RuntimeErrorCodeV1 {
			stream, err := c.WorkspaceEnvSecret(ctx, &runtimev1.WorkspaceEnvSecretRequestV1{Claim: signalClaim()})
			if err != nil {
				t.Fatal(err)
			}
			frame, err := stream.Recv()
			if err != nil {
				t.Fatal(err)
			}
			return frame.GetRejection().GetCode()
		}},
		{"WorkspaceForgeCredential", func(t *testing.T, c runtimev1.WorkspaceStoreServiceClient) runtimev1.RuntimeErrorCodeV1 {
			response, err := c.WorkspaceForgeCredential(ctx, &runtimev1.WorkspaceForgeCredentialRequestV1{Claim: signalClaim()})
			if err != nil {
				t.Fatal(err)
			}
			return response.GetRejection().GetCode()
		}},
		{"WorkspaceRecordEvent", func(t *testing.T, c runtimev1.WorkspaceStoreServiceClient) runtimev1.RuntimeErrorCodeV1 {
			response, err := c.WorkspaceRecordEvent(ctx, &runtimev1.WorkspaceRecordEventRequestV1{
				Claim: signalClaim(), Kind: runtimev1.WorkspaceExecutorEventKindV1_WORKSPACE_EXECUTOR_EVENT_KIND_V1_SCAN_BLOCKED, Findings: 1, Rules: []string{"aws-access-key"},
			})
			if err != nil {
				t.Fatal(err)
			}
			return response.GetRejection().GetCode()
		}},
		{"WorkspaceRecordChanges", func(t *testing.T, c runtimev1.WorkspaceStoreServiceClient) runtimev1.RuntimeErrorCodeV1 {
			header := changesHeader(2, nextSHA)
			header.Claim = signalClaim()
			return recordChanges(t, c, header).GetRejection().GetCode()
		}},
	}
}

// ADR-0058 E2.4b (#2361): every workspace RPC whose claim is refused
// AUTHENTICATION_FAILED gives one signal (plane workspace, the RPC, reason
// workload_session_not_accepted, the execution the claim named); an
// unreadable session registry answers DEPENDENCY_UNAVAILABLE and gives
// none. No signal holds the session id, the producer id or the fence token.
func TestEveryWorkspaceRefusalGivesOneSignal(t *testing.T) {
	refused := workloadauth.ErrWorkloadUnauthorized
	storeDown := fmt.Errorf("%w: %w", workloadauth.ErrWorkloadUnauthorized, workloadauth.ErrSessionStoreUnavailable)
	for _, call := range workspaceCalls() {
		t.Run(call.rpc, func(t *testing.T) {
			sink := &recordingSink{}
			client := dialRefusing(t, refused, sink)
			if code := call.call(t, client); code != runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_AUTHENTICATION_FAILED {
				t.Fatalf("answer %v, want AUTHENTICATION_FAILED", code)
			}
			got := sink.take()
			if len(got) != 1 {
				t.Fatalf("%d signals, want 1: %+v", len(got), got)
			}
			r := got[0]
			if r.Plane != runtimesignal.PlaneWorkspace || r.RPC != call.rpc || r.Service != "elitea.runtime.v1.WorkspaceStoreService" ||
				r.Reason != runtimesignal.ReasonWorkloadSessionNotAccepted || r.ExecutionID != signalExecution {
				t.Fatalf("refusal = %+v", r)
			}
			text := fmt.Sprintf("%#v %s", r, r.ClientKey())
			for _, secret := range []string{"session-1", "producer-1", "claim-1", "\x07\x07\x07"} {
				if strings.Contains(text, secret) {
					t.Fatalf("refusal holds %q: %s", secret, text)
				}
			}
		})
		t.Run(call.rpc+"/session store unavailable", func(t *testing.T) {
			sink := &recordingSink{}
			client := dialRefusing(t, storeDown, sink)
			if code := call.call(t, client); code != runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_DEPENDENCY_UNAVAILABLE {
				t.Fatalf("answer %v, want DEPENDENCY_UNAVAILABLE", code)
			}
			if got := sink.take(); len(got) != 0 {
				t.Fatalf("a retryable dependency fault gave signals: %+v", got)
			}
		})
	}
}
