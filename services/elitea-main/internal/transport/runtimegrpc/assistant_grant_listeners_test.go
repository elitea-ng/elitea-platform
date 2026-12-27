package runtimegrpc

// The admin assistant's grant credential (ADR-0064 section 4) on the two
// internal listeners that admit callers per service: the platform listener
// accepts it on ListAdminTools and CallAdminTool and nowhere else; the content
// listener, built by the same function, accepts it on no method at all. Both
// are the real server over mutual TLS, and a refused call never reaches the
// handler.

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/assistantguard"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth/grpcauthtest"
)

const stubGrant = "eag1.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// toolStub counts the calls that reach a handler of InternalToolService.
type toolStub struct {
	runtimev1.UnimplementedInternalToolServiceServer
	reached atomic.Int32
}

func (s *toolStub) ListTools(context.Context, *runtimev1.InternalToolListRequestV1) (*runtimev1.InternalToolListResponseV1, error) {
	s.reached.Add(1)
	return &runtimev1.InternalToolListResponseV1{}, nil
}

func (s *toolStub) ListAdminTools(context.Context, *runtimev1.AdminToolListRequestV1) (*runtimev1.InternalToolListResponseV1, error) {
	s.reached.Add(1)
	return &runtimev1.InternalToolListResponseV1{}, nil
}

func (s *toolStub) CallAdminTool(context.Context, *runtimev1.AdminToolCallRequestV1) (*runtimev1.AdminToolCallResponseV1, error) {
	s.reached.Add(1)
	return &runtimev1.AdminToolCallResponseV1{}, nil
}

func toolService(t *testing.T, stub *toolStub) PlatformService {
	t.Helper()
	worker, err := grpcauth.NewAllowlist([]string{"dns:elitea-worker"})
	if err != nil {
		t.Fatal(err)
	}
	return PlatformService{
		Name:    runtimev1.InternalToolService_ServiceDesc.ServiceName,
		Clients: worker,
		Register: func(registrar grpc.ServiceRegistrar) {
			runtimev1.RegisterInternalToolServiceServer(registrar, stub)
		},
	}
}

func withGrant(ctx context.Context, pairs ...string) context.Context {
	return metadata.AppendToOutgoingContext(ctx, pairs...)
}

func TestThePlatformListenerAcceptsTheGrantOnTheTwoAdminToolMethodsOnly(t *testing.T) {
	pki := grpcauthtest.NewPKI(t)
	stub := &toolStub{}
	address, _ := startPlatformServer(t, pki, toolService(t, stub))
	client := runtimev1.NewInternalToolServiceClient(platformClient(t, address, pki.ClientTLS(t, "elitea-worker")))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := client.ListAdminTools(withGrant(ctx, assistantguard.MetadataKey, stubGrant), &runtimev1.AdminToolListRequestV1{}); err != nil {
		t.Fatalf("ListAdminTools with the grant: %v", err)
	}
	if _, err := client.CallAdminTool(withGrant(ctx, assistantguard.MetadataKey, stubGrant), &runtimev1.AdminToolCallRequestV1{Name: "whoami"}); err != nil {
		t.Fatalf("CallAdminTool with the grant: %v", err)
	}
	served := stub.reached.Load()

	for name, call := range map[string]func(context.Context) error{
		"ListTools with the grant key": func(c context.Context) error {
			_, err := client.ListTools(withGrant(c, assistantguard.MetadataKey, stubGrant), &runtimev1.InternalToolListRequestV1{})
			return err
		},
		"ListTools with the grant as a bearer": func(c context.Context) error {
			_, err := client.ListTools(withGrant(c, "authorization", "Bearer "+stubGrant), &runtimev1.InternalToolListRequestV1{})
			return err
		},
		"ListAdminTools with the grant as a bearer": func(c context.Context) error {
			_, err := client.ListAdminTools(withGrant(c, "authorization", "Bearer "+stubGrant), &runtimev1.AdminToolListRequestV1{})
			return err
		},
		"CallAdminTool with the grant in another key": func(c context.Context) error {
			_, err := client.CallAdminTool(withGrant(c, "x-elitea-internal-obo", stubGrant), &runtimev1.AdminToolCallRequestV1{Name: "whoami"})
			return err
		},
	} {
		if err := call(ctx); status.Code(err) != codes.PermissionDenied {
			t.Errorf("%s = %v, want PermissionDenied", name, err)
		}
	}
	if got := stub.reached.Load(); got != served {
		t.Fatalf("a refused call reached a handler (%d handler calls, %d expected)", got, served)
	}
}

func TestTheContentListenerAcceptsTheGrantOnNoMethod(t *testing.T) {
	pki := grpcauthtest.NewPKI(t)
	stub := &toolStub{}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// The content listener is built by the function the platform listener is
	// built by, with no method that takes the grant.
	server, _, err := newAuthorizedGRPCServer(pki.ServerTLS(t), DefaultPlatformGRPCPolicy(), []PlatformService{toolService(t, stub)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	client := runtimev1.NewInternalToolServiceClient(platformClient(t, listener.Addr().String(), pki.ClientTLS(t, "elitea-worker")))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := client.ListAdminTools(withGrant(ctx, assistantguard.MetadataKey, stubGrant), &runtimev1.AdminToolListRequestV1{}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("ListAdminTools with the grant on the content listener = %v, want PermissionDenied", err)
	}
	if _, err := client.ListTools(ctx, &runtimev1.InternalToolListRequestV1{}); err != nil {
		t.Fatalf("a call without the grant is served: %v", err)
	}
	if stub.reached.Load() != 1 {
		t.Fatalf("handler calls = %d, want only the call without the grant", stub.reached.Load())
	}
}

// openEgress counts the calls that reach it, with no identity to check: the
// private servers admit by their certificate authority, not by a policy.
type openEgress struct {
	runtimev1.UnimplementedEgressAuditServiceServer
	reached atomic.Int32
}

func (s *openEgress) ReportRunSummary(context.Context, *runtimev1.ReportRunSummaryRequestV1) (*runtimev1.ReportRunSummaryResponseV1, error) {
	s.reached.Add(1)
	return &runtimev1.ReportRunSummaryResponseV1{}, nil
}

func TestThePrivateServersAcceptTheGrantOnNoMethod(t *testing.T) {
	pki := grpcauthtest.NewPKI(t)
	codec, err := NewDirectionalStrictProtoCodec(1<<20, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	stub := &openEgress{}
	server := grpc.NewServer(privateGRPCServerOptions(codec, pki.ServerTLS(t), DefaultPlatformGRPCPolicy())...)
	runtimev1.RegisterEgressAuditServiceServer(server, stub)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	client := runtimev1.NewEgressAuditServiceClient(platformClient(t, listener.Addr().String(), pki.ClientTLS(t, "elitea-worker")))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request := &runtimev1.ReportRunSummaryRequestV1{ReplicaId: "r"}

	if _, err := client.ReportRunSummary(ctx, request); err != nil {
		t.Fatalf("a call without the grant is served: %v", err)
	}
	if _, err := client.ReportRunSummary(withGrant(ctx, assistantguard.MetadataKey, stubGrant), request); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("a call with the grant = %v, want PermissionDenied", err)
	}
	if _, err := client.ReportRunSummary(withGrant(ctx, "authorization", "Bearer "+stubGrant), request); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("a call with the grant as a bearer = %v, want PermissionDenied", err)
	}
	if stub.reached.Load() != 1 {
		t.Fatalf("handler calls = %d, want only the call without the grant", stub.reached.Load())
	}
}
