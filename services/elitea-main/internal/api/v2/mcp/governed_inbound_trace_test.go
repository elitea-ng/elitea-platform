package mcp

// ADR-0058 E8.1: a caller the governed MCP inbound admits by OAuth continues
// its trace, as on every Auth path; a refused token never does.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
)

func TestGovernedInboundContinuesTheCallersTraceOnlyWhenAdmitted(t *testing.T) {
	provider := sdktrace.NewTracerProvider()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		_ = provider.Shutdown(context.Background())
		otel.SetTracerProvider(previous)
	})
	const callerTrace = "4bf92f3577b34da6a3ce929d0e0e4736"

	h := newInboundHarness(t, false)
	router := apimw.OtelMiddleware(h.router(true))
	for name, bearer := range map[string]string{"admitted": h.token(t, nil), "refused": h.token(t, map[string]any{"aud": "https://other.example/app/00000000-0000-0000-0000-000000000007/mcp"})} {
		t.Run(name, func(t *testing.T) {
			h.reached = nil
			request := httptest.NewRequest(http.MethodPost, "/app/00000000-0000-0000-0000-000000000007/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer "+bearer)
			request.Header.Set("traceparent", "00-"+callerTrace+"-00f067aa0ba902b7-01")
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, request)
			if name == "refused" {
				if len(h.reached) != 0 {
					t.Fatal("a refused token reached the handler")
				}
				return
			}
			if recorder.Code != http.StatusOK || len(h.reached) != 1 {
				t.Fatalf("%d, reached %d", recorder.Code, len(h.reached))
			}
			if got := trace.SpanContextFromContext(h.reached[0].Context()).TraceID().String(); got != callerTrace {
				t.Fatalf("handler trace = %s, want the caller's %s", got, callerTrace)
			}
		})
	}
}
