package middleware_test

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	chimw "github.com/go-chi/chi/v5/middleware"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/ssewriter"
)

func TestOtelMiddleware_SetsStatusCode(t *testing.T) {
	handler := middleware.OtelMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))

	req := httptest.NewRequest("GET", "/test", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Errorf("expected 201, got %d", rec.Code)
	}
}

func TestOtelMiddleware_DefaultStatus200(t *testing.T) {
	handler := middleware.OtelMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))

	req := httptest.NewRequest("GET", "/test", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", rec.Code)
	}
}

// An event stream behind the OTel middleware and chi's Compress (the project
// event stream's chain) reaches the client at its first flush. chi flushes by
// asserting http.Flusher on the writer it wraps, which is the OTel recorder;
// without a Flush there, the stream's frames waited in the server's buffer and
// no client ever received one.
func TestOtelMiddleware_AnEventStreamBehindCompressFlushesAtOnce(t *testing.T) {
	release := make(chan struct{})
	stream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sse, err := ssewriter.New(w)
		if err != nil {
			t.Errorf("ssewriter: %v", err)
			return
		}
		_ = sse.Comment("connected")
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	server := httptest.NewServer(middleware.OtelMiddleware(chimw.Compress(5, "application/json")(stream)))
	defer server.Close()
	defer close(release)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept-Encoding", "gzip")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("no response while the stream is open: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	line, err := bufio.NewReader(response.Body).ReadString('\n')
	if err != nil || line != ": connected\n" {
		t.Fatalf("first frame = %q, %v", line, err)
	}
}

func TestOtelMiddleware_UntrustedCallerCannotDictateTraceParentOrTraceState(t *testing.T) {
	prev := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prev)
	})

	const forgedTraceHex = "4bf92f3577b34da6a3ce929d0e0e4736"
	var seenSC trace.SpanContext
	handler := middleware.OtelMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenSC = trace.SpanContextFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodPost, "/api/v2/elitea_core/predict", nil)
	req.RemoteAddr = "198.51.100.20:42000"
	req.Header.Set("traceparent", "00-"+forgedTraceHex+"-00f067aa0ba902b7-01")
	req.Header.Set("tracestate", "caller=untrusted")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if !seenSC.IsValid() {
		t.Fatal("expected valid root span context")
	}
	if seenSC.TraceID().String() == forgedTraceHex {
		t.Fatalf("untrusted caller trace_id %s leaked into root span", forgedTraceHex)
	}
	if seenSC.TraceState().Len() != 0 {
		t.Fatalf("untrusted caller tracestate %q leaked into span", seenSC.TraceState().String())
	}
}

func TestOtelMiddleware_AcceptsTrustedContextMarkerAndRejectsPublicHeaders(t *testing.T) {
	prev := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prev)
	})

	const wantTraceHex = "4bf92f3577b34da6a3ce929d0e0e4736"
	var seenSC trace.SpanContext
	handler := middleware.OtelMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenSC = trace.SpanContextFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	trustedReq := httptest.NewRequest(http.MethodPost, "/llm/v1/embeddings", nil).
		WithContext(middleware.WithTrustedTraceContext(context.Background()))
	trustedReq.Header.Set("traceparent", "00-"+wantTraceHex+"-00f067aa0ba902b7-01")
	trustedReq.Header.Set("tracestate", "worker=verified")
	handler.ServeHTTP(httptest.NewRecorder(), trustedReq)
	if seenSC.TraceID().String() != wantTraceHex || seenSC.TraceState().String() != "worker=verified" {
		t.Fatalf("trusted internal context span = (%s, %q), want (%s, %q)", seenSC.TraceID(), seenSC.TraceState().String(), wantTraceHex, "worker=verified")
	}

	untrustedReq := httptest.NewRequest(http.MethodPost, "/llm/v1/embeddings", nil)
	untrustedReq.RemoteAddr = "203.0.113.9:51000"
	untrustedReq.Header.Set("traceparent", "00-"+wantTraceHex+"-00f067aa0ba902b7-01")
	untrustedReq.Header.Set("tracestate", "attacker=evil")
	handler.ServeHTTP(httptest.NewRecorder(), untrustedReq)
	if seenSC.TraceID().String() == wantTraceHex || seenSC.TraceState().Len() != 0 {
		t.Fatalf("public ingress inherited traceparent: (%s, %q)", seenSC.TraceID(), seenSC.TraceState().String())
	}
}

// A trusted in-process hop with no trace header (a platform-listener RPC
// served through the public handler, internal/transport/platformcall)
// parents the request span on the span already on the context: the gRPC
// server span the shared trace option started for the verified peer
// (ADR-0058 section 11, E8.6a1). Without the marker the same context gets a
// new root.
func TestOtelMiddleware_TrustedContextWithoutHeaderParentsOnTheContextSpan(t *testing.T) {
	prev := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prev)
	})

	rpcCtx, rpc := tp.Tracer("test").Start(context.Background(), "rpc", trace.WithSpanKind(trace.SpanKindServer))
	defer rpc.End()
	var seenSC trace.SpanContext
	handler := middleware.OtelMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenSC = trace.SpanContextFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	trusted := httptest.NewRequest(http.MethodGet, "/api/v2/artifacts", nil).
		WithContext(middleware.WithTrustedTraceContext(rpcCtx))
	handler.ServeHTTP(httptest.NewRecorder(), trusted)
	if seenSC.TraceID() != rpc.SpanContext().TraceID() || seenSC.SpanID() == rpc.SpanContext().SpanID() {
		t.Fatalf("trusted hop span = %s, want a child of the RPC span in %s", seenSC.TraceID(), rpc.SpanContext().TraceID())
	}

	unmarked := httptest.NewRequest(http.MethodGet, "/api/v2/artifacts", nil).WithContext(rpcCtx)
	handler.ServeHTTP(httptest.NewRecorder(), unmarked)
	if seenSC.TraceID() == rpc.SpanContext().TraceID() {
		t.Fatal("an unmarked request joined the context's trace instead of starting a new root")
	}
}

func TestOtelMiddlewareWithTrust_AcceptsTrustedProxyAndRejectsUntrustedPeer(t *testing.T) {
	prev := otel.GetTracerProvider()
	tp := sdktrace.NewTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prev)
	})

	const wantTraceHex = "4bf92f3577b34da6a3ce929d0e0e4736"
	var seenSC trace.SpanContext
	handler := middleware.OtelMiddlewareWithTrust(func(r *http.Request) bool {
		return r.RemoteAddr == "10.10.1.5:51000"
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenSC = trace.SpanContextFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	trustedReq := httptest.NewRequest(http.MethodGet, "/test", nil)
	trustedReq.RemoteAddr = "10.10.1.5:51000"
	trustedReq.Header.Set("traceparent", "00-"+wantTraceHex+"-00f067aa0ba902b7-01")
	trustedReq.Header.Set("tracestate", "edge=verified")
	handler.ServeHTTP(httptest.NewRecorder(), trustedReq)
	if seenSC.TraceID().String() != wantTraceHex || seenSC.TraceState().String() != "edge=verified" {
		t.Fatalf("trusted proxy span = (%s, %q), want (%s, %q)", seenSC.TraceID(), seenSC.TraceState().String(), wantTraceHex, "edge=verified")
	}

	untrustedReq := httptest.NewRequest(http.MethodGet, "/test", nil)
	untrustedReq.RemoteAddr = "203.0.113.9:51000"
	untrustedReq.Header.Set("traceparent", "00-"+wantTraceHex+"-00f067aa0ba902b7-01")
	untrustedReq.Header.Set("tracestate", "attacker=evil")
	handler.ServeHTTP(httptest.NewRecorder(), untrustedReq)
	if seenSC.TraceID().String() == wantTraceHex || seenSC.TraceState().Len() != 0 {
		t.Fatalf("untrusted peer inherited traceparent: (%s, %q)", seenSC.TraceID(), seenSC.TraceState().String())
	}
}
