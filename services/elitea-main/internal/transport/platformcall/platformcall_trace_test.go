package platformcall_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/metadata"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/platformcall"
)

// A platform-listener RPC runs its route in the caller's trace: the request
// span is the child of the RPC's server span, not a new root, and no trace
// metadata the peer sent is copied onto the request (ADR-0058 section 11,
// E8.6a1).
func TestARouteRunsUnderTheRPCServerSpan(t *testing.T) {
	tp := sdktrace.NewTracerProvider()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(previous)
	})

	// What the server option leaves on the call's context: a server span,
	// and the peer's own metadata.
	ctx, server := tp.Tracer("test").Start(context.Background(), "rpc", trace.WithSpanKind(trace.SpanKindServer))
	defer server.End()
	ctx = metadata.NewIncomingContext(ctx, metadata.Pairs(
		"traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"authorization", "Bearer token"))

	request, err := platformcall.NewRequest(ctx, http.MethodGet, "/api/v2/artifacts", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if request.Header.Get("traceparent") != "" || request.Header.Get("tracestate") != "" {
		t.Fatalf("the peer's trace metadata reached the request: %v", request.Header)
	}
	var seen trace.SpanContext
	apimw.OtelMiddlewareWithTrust(nil)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = trace.SpanContextFromContext(r.Context())
	})).ServeHTTP(httptest.NewRecorder(), request)

	if seen.TraceID() != server.SpanContext().TraceID() || seen.SpanID() == server.SpanContext().SpanID() {
		t.Fatalf("route trace = %s, want a child of the RPC's server span in %s", seen.TraceID(), server.SpanContext().TraceID())
	}
}
