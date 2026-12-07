package grpctrace_test

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthgrpc "google.golang.org/grpc/health"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"
	testgrpc "google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/grpctrace"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/servermetrics"
)

// A server that opts in records the bounded server series (ADR-0058 E8.8)
// from the trace stats handler: by method and status code, a server-side
// code also as an error, health calls not at all, and every method's error
// series at zero before the first call.
func TestServerMetricsRecordEachCallByMethodAndCode(t *testing.T) {
	provider, err := observability.NewLocalMetrics(nil)
	if err != nil {
		t.Fatal(err)
	}
	rpc := servermetrics.NewRPC(provider.MeterProvider())
	server := grpc.NewServer(grpctrace.ServerOption(grpctrace.WithServerMetrics(rpc)))
	testgrpc.RegisterTestServiceServer(server, &testService{})
	healthv1.RegisterHealthServer(server, healthgrpc.NewServer())
	rpc.Precreate(server.GetServiceInfo())
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	text := func() string {
		var body bytes.Buffer
		if err := provider.WriteTextContext(context.Background(), &body); err != nil {
			t.Fatal(err)
		}
		return body.String()
	}
	const zero = `rpc_server_errors_total{rpc_grpc_status_code="UNIMPLEMENTED",rpc_method="grpc.testing.TestService/UnaryCall"} 0`
	if body := text(); !strings.Contains(body, zero+"\n") {
		t.Fatalf("the error series is not there at zero:\n%s", body)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := testgrpc.NewTestServiceClient(conn)
	if _, err := client.EmptyCall(ctx, &testgrpc.Empty{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.UnaryCall(ctx, &testgrpc.SimpleRequest{}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("UnaryCall: %v", err)
	}
	if _, err := healthv1.NewHealthClient(conn).Check(ctx, &healthv1.HealthCheckRequest{}); err != nil {
		t.Fatal(err)
	}

	want := []string{
		`rpc_server_requests_total{rpc_grpc_status_code="OK",rpc_method="grpc.testing.TestService/EmptyCall"} 1`,
		`rpc_server_requests_total{rpc_grpc_status_code="UNIMPLEMENTED",rpc_method="grpc.testing.TestService/UnaryCall"} 1`,
		`rpc_server_errors_total{rpc_grpc_status_code="UNIMPLEMENTED",rpc_method="grpc.testing.TestService/UnaryCall"} 1`,
		`rpc_server_duration_seconds_count{rpc_grpc_status_code="OK",rpc_method="grpc.testing.TestService/EmptyCall"} 1`,
	}
	var body string
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		body = text()
		complete := true
		for _, line := range want {
			complete = complete && strings.Contains(body, line+"\n")
		}
		if complete {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the series lack one of %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "grpc.health.v1") {
		t.Errorf("a health call was recorded:\n%s", body)
	}
	if strings.Contains(body, `rpc_server_errors_total{rpc_grpc_status_code="OK"`) {
		t.Errorf("an OK call counted as an error:\n%s", body)
	}
}

// Without the option the handler records nothing.
func TestServerMetricsAreOffByDefault(t *testing.T) {
	provider, err := observability.NewLocalMetrics(nil)
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(grpctrace.ServerOption())
	testgrpc.RegisterTestServiceServer(server, &testService{})
	servermetrics.NewRPC(provider.MeterProvider()) // instruments exist, nothing feeds them
	listener := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := testgrpc.NewTestServiceClient(conn).EmptyCall(ctx, &testgrpc.Empty{}); err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	if err := provider.WriteTextContext(context.Background(), &body); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body.String(), "rpc_server_requests_total{") {
		t.Fatalf("a server without the option recorded a call:\n%s", body.String())
	}
}
