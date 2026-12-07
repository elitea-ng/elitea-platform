package grpcapi

// ADR-0058 E8.4 (#2437): the trace context of a GatewayService call.

import (
	"context"
	"net/http"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc/metadata"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
)

const (
	testTraceID    = "4bf92f3577b34da6a3ce929d0e0e4736"
	testParentSpan = "00f067aa0ba902b7"
)

// seenContext records what the /llm handler saw on its request context.
type seenContext struct {
	spanContext trace.SpanContext
	recording   bool
	baggage     baggage.Baggage
}

func recordingHandler(seen *seenContext) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		span := trace.SpanFromContext(r.Context())
		seen.spanContext = span.SpanContext()
		seen.recording = span.IsRecording()
		seen.baggage = baggage.FromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	})
}

func callListModelsWithTrace(t *testing.T, srv *Server, pki *testPKI) {
	t.Helper()
	client := dialTestClient(t, srv, pki.clientTLS(t, "elitea-main"))
	ctx := metadata.AppendToOutgoingContext(testContext(t),
		"traceparent", "00-"+testTraceID+"-"+testParentSpan+"-01",
		"baggage", "tenant=planted-baggage-marker",
	)
	if _, err := client.ListModels(ctx, &gatewayv1.ListModelsRequest{Request: &gatewayv1.HttpRequest{
		Head: head(http.MethodGet, "/llm/v1/models"),
	}}); err != nil {
		t.Fatal(err)
	}
}

// TestIncomingTraceparentMakesTheGatewaySpanItsChild: the gateway's server
// span is a child of the caller's span, the handler runs inside it, and an
// incoming baggage header is not propagated.
func TestIncomingTraceparentMakesTheGatewaySpanItsChild(t *testing.T) {
	sr := installTestTracer(t)
	var seen seenContext
	pki := newTestPKI(t)
	srv := startTestServer(t, pki, recordingHandler(&seen), http.NotFoundHandler())

	callListModelsWithTrace(t, srv, pki)

	if got := seen.spanContext.TraceID().String(); got != testTraceID {
		t.Fatalf("handler trace id = %s, want %s", got, testTraceID)
	}
	if !seen.recording {
		t.Fatal("the handler does not run inside a recording gateway span")
	}
	if seen.baggage.Len() != 0 {
		t.Fatalf("incoming baggage reached the handler: %v", seen.baggage)
	}

	var server []string
	wantParent, _ := trace.SpanIDFromHex(testParentSpan)
	for _, span := range endedWithServerSpan(t, sr) {
		if span.SpanKind() != trace.SpanKindServer {
			continue
		}
		server = append(server, span.Name())
		if span.SpanContext().TraceID().String() != testTraceID {
			t.Errorf("server span %q trace id = %s, want %s", span.Name(), span.SpanContext().TraceID(), testTraceID)
		}
		if span.Parent().SpanID() != wantParent {
			t.Errorf("server span %q parent = %s, want %s", span.Name(), span.Parent().SpanID(), wantParent)
		}
		if seen.spanContext.SpanID() != span.SpanContext().SpanID() {
			t.Errorf("the handler ran in span %s, not in the server span %s", seen.spanContext.SpanID(), span.SpanContext().SpanID())
		}
		if _, ok := spanAttr(span, "elitea.support_ref"); !ok {
			t.Errorf("server span %q has no elitea.support_ref", span.Name())
		}
		for _, kv := range span.Attributes() {
			if kv.Value.String() == "tenant=planted-baggage-marker" || kv.Value.String() == "planted-baggage-marker" {
				t.Errorf("baggage value reached span attribute %s", kv.Key)
			}
		}
	}
	if len(server) != 1 {
		t.Fatalf("server spans = %v, want exactly one gateway span per call", server)
	}
}

// TestNoEndpointNoTracerAndNothingExported: with no OTLP endpoint the
// gateway installs the no-op tracer provider. A call records no span and
// exports nothing, and the caller's trace context still passes through.
func TestNoEndpointNoTracerAndNothingExported(t *testing.T) {
	prevTP := otel.GetTracerProvider()
	prevProp := otel.GetTextMapPropagator()
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
	})
	otel.SetTextMapPropagator(propagation.TraceContext{})

	provider, err := observability.New(context.Background(), observability.Config{
		ServiceName: "elitea-llm-gateway",
		Enabled:     true,
	})
	if err != nil {
		t.Fatalf("observability.New: %v", err)
	}
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })

	if _, ok := otel.GetTracerProvider().(tracenoop.TracerProvider); !ok {
		t.Fatalf("tracer provider = %T, want the no-op provider when no endpoint is set", otel.GetTracerProvider())
	}

	var seen seenContext
	pki := newTestPKI(t)
	srv := startTestServer(t, pki, recordingHandler(&seen), http.NotFoundHandler())
	callListModelsWithTrace(t, srv, pki)

	if seen.recording {
		t.Fatal("a span records with no endpoint configured")
	}
	if got := seen.spanContext.TraceID().String(); got != testTraceID {
		t.Fatalf("handler trace id = %s, want %s (the trace context must still pass through)", got, testTraceID)
	}
}
