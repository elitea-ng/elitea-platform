package credentialgrpc

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth/grpcauthtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
)

// On a real platform listener over mutual TLS, the service admits the
// gateway's runtime-CA identity and refuses every other one, the worker's
// included: a runtime-CA certificate alone does not reach provider secrets.
func TestOnThePlatformListenerOnlyTheGatewayResolves(t *testing.T) {
	f := newFixture(t)
	pki := grpcauthtest.NewPKI(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server, err := runtimegrpc.NewPlatformServer(runtimegrpc.PlatformServerConfig{
		Address: listener.Addr().String(), TLS: pki.ServerTLS(t), Policy: runtimegrpc.DefaultPlatformGRPCPolicy(),
	}, f.server.PlatformService())
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
		if err := <-served; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Errorf("platform listener: %v", err)
		}
	})
	dial := func(name string) gatewayv1.ProviderCredentialServiceClient {
		connection, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(pki.ClientTLS(t, name))))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = connection.Close() })
		return gatewayv1.NewProviderCredentialServiceClient(connection)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request := &gatewayv1.ResolveProviderCredentialsRequest{Grant: "good-grant", GrantScope: "good-scope", Credentials: []*gatewayv1.ProviderCredentialRef{ref(callerProject, rowOwn)}}

	response, err := dial(gatewayPeer).ResolveProviderCredentials(ctx, request)
	if err != nil || response.GetCredentials()[0].GetMaterial()[FieldAPIKey] != "sk-own" {
		t.Fatalf("the gateway = %v, %v", response, err)
	}
	for _, name := range []string{"elitea-worker", "elitea-subapp-callback"} {
		if _, err := dial(name).ResolveProviderCredentials(ctx, request); status.Code(err) != codes.PermissionDenied {
			t.Errorf("%s = %v, want PermissionDenied", name, err)
		}
		guardrail := &gatewayv1.ResolveGuardrailSecretRequest{Grant: "good-grant", GrantScope: "good-scope", GuardrailId: guardrailID, Detector: "moderator", Field: "auth_secret"}
		if _, err := dial(name).ResolveGuardrailSecret(ctx, guardrail); status.Code(err) != codes.PermissionDenied {
			t.Errorf("%s guardrail = %v, want PermissionDenied", name, err)
		}
	}
}
