package runtimegrpc

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth/grpcauthtest"
)

// traceStub records the span context its handler runs under.
type traceStub struct {
	runtimev1.UnimplementedEgressAuditServiceServer
	seen trace.SpanContext
}

func (s *traceStub) ReportRunSummary(ctx context.Context, _ *runtimev1.ReportRunSummaryRequestV1) (*runtimev1.ReportRunSummaryResponseV1, error) {
	s.seen = trace.SpanContextFromContext(ctx)
	return &runtimev1.ReportRunSummaryResponseV1{}, nil
}

// The platform listener continues the trace a verified peer sends: the
// handler runs under a server span whose parent is the caller's span
// (ADR-0058 section 11, E8.6a1).
func TestPlatformServerContinuesTheTraceAVerifiedPeerSends(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(previous)
	})

	pki := grpcauthtest.NewPKI(t)
	worker, err := grpcauth.NewAllowlist([]string{"dns:elitea-worker"})
	if err != nil {
		t.Fatal(err)
	}
	stub := &traceStub{}
	address, _ := startPlatformServer(t, pki, PlatformService{
		Name:    runtimev1.EgressAuditService_ServiceDesc.ServiceName,
		Clients: worker,
		Register: func(registrar grpc.ServiceRegistrar) {
			runtimev1.RegisterEgressAuditServiceServer(registrar, stub)
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const (
		traceHex = "4bf92f3577b34da6a3ce929d0e0e4736"
		spanHex  = "00f067aa0ba902b7"
	)
	// The worker writes the W3C headers itself (its client is not Go).
	ctx = metadata.AppendToOutgoingContext(ctx,
		"traceparent", "00-"+traceHex+"-"+spanHex+"-01",
		"tracestate", "worker=1")
	connection := platformClient(t, address, pki.ClientTLS(t, "elitea-worker"))
	if _, err := runtimev1.NewEgressAuditServiceClient(connection).ReportRunSummary(ctx, &runtimev1.ReportRunSummaryRequestV1{ReplicaId: "r"}); err != nil {
		t.Fatal(err)
	}

	if stub.seen.TraceID().String() != traceHex || !stub.seen.IsSampled() || stub.seen.TraceState().String() != "worker=1" {
		t.Fatalf("handler span = %s (sampled %v, state %q), want the worker's trace %s", stub.seen.TraceID(), stub.seen.IsSampled(), stub.seen.TraceState(), traceHex)
	}
	var server sdktrace.ReadOnlySpan
	for _, span := range endedWithServerSpan(t, recorder) {
		if span.SpanKind() == trace.SpanKindServer {
			server = span
		}
	}
	if server == nil {
		t.Fatal("the platform listener recorded no server span")
	}
	if server.Parent().SpanID().String() != spanHex || server.SpanContext().SpanID() != stub.seen.SpanID() {
		t.Fatalf("server span parent = %s, want the worker's span %s; handler under it: %v", server.Parent().SpanID(), spanHex, server.SpanContext().SpanID() == stub.seen.SpanID())
	}
	if server.Name() != "elitea.runtime.v1.EgressAuditService/ReportRunSummary" {
		t.Fatalf("server span name = %q", server.Name())
	}
}

// endedWithServerSpan waits, up to 5 s, for a server span to end, then answers every
// ended span. The stats handler ends the call's server span after the
// response is written, so the client can return before the span is
// recorded; reading right after the call is a race.
func endedWithServerSpan(t *testing.T, recorder *tracetest.SpanRecorder) []sdktrace.ReadOnlySpan {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		spans := recorder.Ended()
		for _, span := range spans {
			if span.SpanKind() == trace.SpanKindServer {
				return spans
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("no server span ended within 5 s")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
