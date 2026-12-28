package modelgrpc_test

// The assembler in the signed identity tuple (ADR-0058 E1.19 #2567): a model
// call reaches the gateway with the assembler of the PEER IDENTITY the mTLS
// interceptor verified, under a valid v3 signature, and never with a value a
// caller sent.

import (
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/metadata"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	llmv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/llm/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy/gatewaytest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth/grpcauthtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/modelgrpc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
)

const (
	engineName  = "elitea-subapp-callback"
	otherName   = "elitea-other-client"
	callbackID  = llmproxy.CallbackExecutionPrefix + "0b9e7a52-58c4-4c3e-9b1e-111111111111"
	workerExec  = "0123456789abcdef0123456789abcdef"
	embedBody   = `{"model":"text-embedding","input":"hi"}`
	engineGrant = "deepwiki"
)

// grantVerifier admits every execution and answers the callback token's
// grant provider.
type grantVerifier struct{ provider string }

func (grantVerifier) VerifyExecution(context.Context, string, string, string, string, string) (bool, error) {
	return true, nil
}

func (grantVerifier) VerifyCallbackExecution(context.Context, string, string, string, string) (bool, error) {
	return true, nil
}

func (v grantVerifier) CallbackEngine(context.Context, string, string, string) (string, error) {
	return v.provider, nil
}

// authedPipeline resolves project 7 and user 3 (token 55) as the public
// handler's middleware would, then runs the real /llm proxy.
func authedPipeline(t *testing.T, gateway http.Handler, provider string) http.Handler {
	t.Helper()
	proxy, err := llmproxy.New(llmproxy.Config{
		Gateway:           gatewaytest.Client(t, gateway, secret),
		ExecutionVerifier: grantVerifier{provider: provider},
	})
	if err != nil {
		t.Fatal(err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := middleware.ContextWithProject(r.Context(), middleware.ProjectContext{ProjectID: objectids.ProjectIDFromTestNumber(7)})
		ctx = auth.ContextWithUser(ctx, auth.User{ID: "00000000-0000-0000-0000-000000000003", TokenID: "00000000-0000-0000-0000-000000000055"})
		proxy.ServeHTTP(w, r.WithContext(ctx))
	})
}

func startWithPeers(t *testing.T, pki *grpcauthtest.PKI, handler http.Handler, peers llmproxy.AssemblerPeers) string {
	t.Helper()
	service, err := modelgrpc.NewServer(handler, nil, modelgrpc.WithAssemblerPeers(peers))
	if err != nil {
		t.Fatal(err)
	}
	clients, err := grpcauth.NewAllowlist([]string{"dns:" + workerName, "dns:" + engineName, "dns:" + otherName})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server, err := runtimegrpc.NewPlatformServer(runtimegrpc.PlatformServerConfig{
		Address: listener.Addr().String(),
		TLS:     pki.ServerTLS(t),
		Policy:  runtimegrpc.DefaultPlatformGRPCPolicy(),
	}, service.PlatformService(clients))
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	})
	return listener.Addr().String()
}

func TestTheAssemblerComesFromTheVerifiedPeer(t *testing.T) {
	peers := llmproxy.AssemblerPeers{Worker: "dns:" + workerName, Engine: "dns:" + engineName}
	cases := []struct {
		name      string
		peer      string
		execution string
		peers     llmproxy.AssemblerPeers
		want      string
	}{
		{"worker", workerName, workerExec, peers, "worker"},
		{"engine with a verified callback execution", engineName, callbackID, peers, "engine:" + engineGrant},
		{"engine without a callback execution", engineName, workerExec, peers, ""},
		{"another admitted client", otherName, callbackID, peers, ""},
		{"no peers configured", workerName, workerExec, llmproxy.AssemblerPeers{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pki := grpcauthtest.NewPKI(t)
			gateway := newFakeGateway()
			address := startWithPeers(t, pki, authedPipeline(t, gateway, engineGrant), tc.peers)
			models := client(t, address, pki.ClientTLS(t, tc.peer))
			// The caller also sends an assembler of its own, as metadata and as
			// an extra header name: neither may reach the signature.
			ctx := metadata.AppendToOutgoingContext(bearer(context.Background(), goodToken),
				"x-elitea-assembler", "engine:forged")
			if _, err := models.Embeddings(ctx, &llmv1.EmbeddingsRequest{
				Call: &llmv1.ModelCall{ProjectId: "7", ExecutionId: tc.execution},
				Body: []byte(embedBody),
			}); err != nil {
				t.Fatal(err)
			}
			seen, _ := gateway.last()
			if got := seen.Header.Get(llmproxy.HeaderAssembler); got != tc.want {
				t.Fatalf("the gateway saw assembler %q, want %q", got, tc.want)
			}
			assembler, ok := llmproxy.VerifiedIdentityAssembler(seen.Header, []byte(secret))
			if !ok || assembler != tc.want {
				t.Fatalf("verified assembler = %q, %v; want %q", assembler, ok, tc.want)
			}
			if tc.want != "" && !strings.HasPrefix(seen.Header.Get(llmproxy.HeaderSignature), "sha256=") {
				t.Fatalf("no signature: %v", seen.Header)
			}
		})
	}
}

// An engine id outside the bound is not signed: the call goes out as v2 with
// no assembler.
func TestAnEngineIDOutsideTheBoundIsNotSigned(t *testing.T) {
	pki := grpcauthtest.NewPKI(t)
	gateway := newFakeGateway()
	peers := llmproxy.AssemblerPeers{Worker: "dns:" + workerName, Engine: "dns:" + engineName}
	address := startWithPeers(t, pki, authedPipeline(t, gateway, "Deep Wiki!"), peers)
	models := client(t, address, pki.ClientTLS(t, engineName))
	if _, err := models.Embeddings(bearer(context.Background(), goodToken), &llmv1.EmbeddingsRequest{
		Call: &llmv1.ModelCall{ProjectId: "7", ExecutionId: callbackID},
		Body: []byte(embedBody),
	}); err != nil {
		t.Fatal(err)
	}
	seen, _ := gateway.last()
	if assembler, ok := llmproxy.VerifiedIdentityAssembler(seen.Header, []byte(secret)); !ok || assembler != "" {
		t.Fatalf("verified assembler = %q, %v", assembler, ok)
	}
}

// With ELITEA_GATEWAY_SIGN_ASSEMBLER off (no peers), worker and engine calls
// are signed exactly as before the assembler existed: the v1/v2 digest
// SignIdentityHeaders gives, and no assembler header (golden).
func TestSwitchOffSignsWorkerAndEngineCallsAsBefore(t *testing.T) {
	for _, tc := range []struct{ peer, execution string }{
		{workerName, workerExec},
		{engineName, callbackID},
	} {
		pki := grpcauthtest.NewPKI(t)
		gateway := newFakeGateway()
		address := startWithPeers(t, pki, authedPipeline(t, gateway, engineGrant), llmproxy.AssemblerPeers{})
		models := client(t, address, pki.ClientTLS(t, tc.peer))
		if _, err := models.Embeddings(bearer(context.Background(), goodToken), &llmv1.EmbeddingsRequest{
			Call: &llmv1.ModelCall{ProjectId: "7", ExecutionId: tc.execution},
			Body: []byte(embedBody),
		}); err != nil {
			t.Fatal(err)
		}
		seen, _ := gateway.last()
		want := http.Header{}
		llmproxy.SignIdentityHeaders(want, []byte(secret), seen.Header.Get(llmproxy.HeaderProjectID),
			seen.Header.Get(llmproxy.HeaderUserID), seen.Header.Get(llmproxy.HeaderTenantID), tc.execution)
		if got := seen.Header.Get(llmproxy.HeaderSignature); got == "" || got != want.Get(llmproxy.HeaderSignature) {
			t.Fatalf("%s: signature %q, want the v2 digest %q", tc.peer, got, want.Get(llmproxy.HeaderSignature))
		}
		if seen.Header.Get(llmproxy.HeaderExecutionID) != tc.execution || seen.Header.Get(llmproxy.HeaderAssembler) != "" {
			t.Fatalf("%s: headers %v", tc.peer, seen.Header)
		}
	}
}
