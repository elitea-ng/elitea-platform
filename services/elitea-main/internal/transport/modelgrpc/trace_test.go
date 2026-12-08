package modelgrpc_test

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/metadata"

	llmv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/llm/v1"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth/grpcauthtest"
)

// The model service continues the worker's trace through the platform
// listener's server span: worker span -> gRPC server span -> /llm request
// span, one trace (ADR-0058 section 11, E8.6a1). The request span is the
// server span's child, not a second child of the worker's span.
func TestModelServiceRequestSpanIsTheGRPCServerSpansChild(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(previous)
	})

	pki := grpcauthtest.NewPKI(t)
	var requestSpan trace.SpanContext
	router := apimw.OtelMiddlewareWithTrust(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestSpan = trace.SpanContextFromContext(r.Context())
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	address := start(t, pki, router)

	const (
		traceHex = "4bf92f3577b34da6a3ce929d0e0e4736"
		spanHex  = "00f067aa0ba902b7"
	)
	ctx := metadata.AppendToOutgoingContext(bearer(context.Background(), goodToken),
		"traceparent", "00-"+traceHex+"-"+spanHex+"-01")
	if _, err := client(t, address, pki.ClientTLS(t, workerName)).Embeddings(ctx, &llmv1.EmbeddingsRequest{
		Call: &llmv1.ModelCall{ProjectId: "7", ExecutionId: "exec-model-trace"},
		Body: []byte(`{"input":"hi"}`),
	}); err != nil {
		t.Fatal(err)
	}

	var grpcServer, httpRequest sdktrace.ReadOnlySpan
	for _, span := range endedWithServerSpan(t, recorder) {
		switch {
		case span.Name() == "elitea.llm.v1.ModelService/Embeddings":
			grpcServer = span
		case span.SpanContext().SpanID() == requestSpan.SpanID():
			httpRequest = span
		}
	}
	if grpcServer == nil || httpRequest == nil {
		t.Fatalf("spans: gRPC server %v, request %v", grpcServer != nil, httpRequest != nil)
	}
	if grpcServer.SpanContext().TraceID().String() != traceHex || grpcServer.Parent().SpanID().String() != spanHex {
		t.Fatalf("gRPC server span parent = %v, want the worker's span", grpcServer.Parent())
	}
	if httpRequest.Parent().SpanID() != grpcServer.SpanContext().SpanID() || httpRequest.SpanContext().TraceID().String() != traceHex {
		t.Fatalf("request span parent = %s, want the gRPC server span %s", httpRequest.Parent().SpanID(), grpcServer.SpanContext().SpanID())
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
