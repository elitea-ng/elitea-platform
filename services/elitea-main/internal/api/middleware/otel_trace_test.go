package middleware_test

// ADR-0058 E8.1: a signed-in caller's traceparent continues the caller's
// trace; an anonymous caller's is a link on a new root and never a parent.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
)

const (
	callerTraceHex = "4bf92f3577b34da6a3ce929d0e0e4736"
	callerSpanHex  = "00f067aa0ba902b7"
	callerHeader   = "00-" + callerTraceHex + "-" + callerSpanHex + "-01"
)

// recordSpans installs an in-memory recorder as the tracer provider for one
// test.
func recordSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		_ = provider.Shutdown(context.Background())
		otel.SetTracerProvider(previous)
	})
	return recorder
}

// tracedRoute is OtelMiddleware in front of a route that authenticates
// itself (the router's shape: OtelMiddleware at the root, Auth per group).
// It returns the span context the handler saw.
func tracedRoute(t *testing.T, request *http.Request) (trace.SpanContext, int) {
	t.Helper()
	var seen trace.SpanContext
	handler := apimw.OtelMiddleware(apimw.Auth(afterAuthConfig)(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = trace.SpanContextFromContext(r.Context())
			w.WriteHeader(http.StatusNoContent)
		})))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return seen, recorder.Code
}

func spanNamed(t *testing.T, spans []sdktrace.ReadOnlySpan, traceID string) sdktrace.ReadOnlySpan {
	t.Helper()
	for _, span := range spans {
		if span.SpanContext().TraceID().String() == traceID {
			return span
		}
	}
	t.Fatalf("no span in trace %s among %d spans", traceID, len(spans))
	return nil
}

func TestSignedInCallerContinuesTheCallersTrace(t *testing.T) {
	spans := recordSpans(t)
	request := afterAuthRequest("good")
	request.Header.Set("traceparent", callerHeader)
	request.Header.Set("tracestate", "vendor=caller-chosen")

	seen, status := tracedRoute(t, request)
	if status != http.StatusNoContent {
		t.Fatalf("status = %d", status)
	}
	if seen.TraceID().String() != callerTraceHex {
		t.Fatalf("handler trace id = %s, want the caller's %s", seen.TraceID(), callerTraceHex)
	}
	if seen.TraceState().Len() != 0 {
		t.Fatalf("a public caller's tracestate %q reached the span", seen.TraceState())
	}

	ended := spans.Ended()
	if len(ended) != 2 {
		t.Fatalf("ended spans = %d, want the request span and the authenticated span", len(ended))
	}
	server := spanNamed(t, ended, callerTraceHex)
	if server.Parent().SpanID().String() != callerSpanHex || !server.Parent().IsRemote() {
		t.Fatalf("server span parent = %s (remote %v), want the caller's span %s as remote parent",
			server.Parent().SpanID(), server.Parent().IsRemote(), callerSpanHex)
	}
	if server.SpanKind() != trace.SpanKindServer || server.Name() != "GET unmatched" {
		t.Fatalf("server span = %s %q, want a server span with the bounded route name", server.SpanKind(), server.Name())
	}
	// It links back to the request span, which stays a root of its own.
	var request0 sdktrace.ReadOnlySpan
	for _, span := range ended {
		if span != server {
			request0 = span
		}
	}
	if request0.Parent().IsValid() {
		t.Fatal("the request span has a parent")
	}
	if len(server.Links()) != 1 || server.Links()[0].SpanContext.SpanID() != request0.SpanContext().SpanID() {
		t.Fatalf("server span links = %v, want the request span", server.Links())
	}
}

func TestAnonymousCallerStartsANewTraceWithTheHeaderAsALink(t *testing.T) {
	spans := recordSpans(t)
	request := afterAuthRequest("") // no credential: Auth refuses it
	request.Header.Set("traceparent", callerHeader)
	request.Header.Set("tracestate", "vendor=caller-chosen")

	_, status := tracedRoute(t, request)
	if status != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", status)
	}
	ended := spans.Ended()
	if len(ended) != 1 {
		t.Fatalf("ended spans = %d, want the request span alone", len(ended))
	}
	span := ended[0]
	if span.SpanContext().TraceID().String() == callerTraceHex {
		t.Fatal("an anonymous caller chose the trace id")
	}
	if span.Parent().IsValid() {
		t.Fatalf("an anonymous request has parent %s", span.Parent().SpanID())
	}
	links := span.Links()
	if len(links) != 1 {
		t.Fatalf("links = %d, want the caller's span context", len(links))
	}
	link := links[0].SpanContext
	if link.TraceID().String() != callerTraceHex || link.SpanID().String() != callerSpanHex || link.TraceState().Len() != 0 {
		t.Fatalf("link = %s/%s %q, want the caller's ids without tracestate", link.TraceID(), link.SpanID(), link.TraceState())
	}
}

// A refused credential is anonymous too: the request never joins the caller's
// trace, whatever the handler behind Auth would have done.
func TestRefusedCredentialNeverParentsOntoTheCallersTrace(t *testing.T) {
	spans := recordSpans(t)
	request := afterAuthRequest("forged")
	request.Header.Set("traceparent", callerHeader)

	_, status := tracedRoute(t, request)
	if status != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", status)
	}
	for _, span := range spans.Ended() {
		if span.SpanContext().TraceID().String() == callerTraceHex || span.Parent().IsValid() {
			t.Fatalf("span %q joined the caller's trace (parent %s)", span.Name(), span.Parent().SpanID())
		}
	}
}

// A public route with no authentication at all keeps the new root.
func TestUnauthenticatedRouteNeverParentsOntoTheCallersTrace(t *testing.T) {
	spans := recordSpans(t)
	var seen trace.SpanContext
	handler := apimw.OtelMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = trace.SpanContextFromContext(r.Context())
	}))
	request := httptest.NewRequest(http.MethodGet, "/api/v2/public", nil)
	request.Header.Set("traceparent", callerHeader)
	handler.ServeHTTP(httptest.NewRecorder(), request)

	if seen.TraceID().String() == callerTraceHex {
		t.Fatal("an unauthenticated route joined the caller's trace")
	}
	if ended := spans.Ended(); len(ended) != 1 || ended[0].Parent().IsValid() {
		t.Fatalf("spans = %d, want one root", len(ended))
	}
}

// A signed-in request with no traceparent runs in the request span, with no
// second span.
func TestSignedInCallerWithoutTraceparentKeepsOneSpan(t *testing.T) {
	spans := recordSpans(t)
	seen, _ := tracedRoute(t, afterAuthRequest("good"))
	ended := spans.Ended()
	if len(ended) != 1 || ended[0].SpanContext().SpanID() != seen.SpanID() || len(ended[0].Links()) != 0 {
		t.Fatalf("spans = %d, want the request span alone with no link", len(ended))
	}
}

func TestMalformedTraceparentStartsANewTraceAndNeverFailsTheRequest(t *testing.T) {
	for name, header := range map[string]string{
		"garbage":          "not-a-traceparent",
		"zero trace id":    "00-00000000000000000000000000000000-" + callerSpanHex + "-01",
		"zero span id":     "00-" + callerTraceHex + "-0000000000000000-01",
		"short":            "00-" + callerTraceHex[:10] + "-" + callerSpanHex + "-01",
		"version ff":       "ff-" + callerTraceHex + "-" + callerSpanHex + "-01",
		"upper-case hex":   "00-" + "4BF92F3577B34DA6A3CE929D0E0E4736" + "-" + callerSpanHex + "-01",
		"oversized header": "00-" + callerTraceHex + "-" + callerSpanHex + "-01" + string(make([]byte, 4096)),
	} {
		t.Run(name, func(t *testing.T) {
			spans := recordSpans(t)
			request := afterAuthRequest("good")
			request.Header.Set("traceparent", header)

			seen, status := tracedRoute(t, request)
			if status != http.StatusNoContent {
				t.Fatalf("status = %d, want the handler's 204", status)
			}
			if !seen.IsValid() || seen.TraceID().String() == callerTraceHex {
				t.Fatalf("handler span = %s, want a new valid trace", seen.TraceID())
			}
			for _, span := range spans.Ended() {
				if span.Parent().IsValid() || len(span.Links()) != 0 {
					t.Fatalf("span %q has a parent or a link from a malformed header", span.Name())
				}
			}
		})
	}
}

// An authenticator outside Auth (the governed MCP inbound) continues the
// caller's trace through ContinueClientTrace, once.
func TestContinueClientTraceServesAnAuthenticatorOutsideAuth(t *testing.T) {
	spans := recordSpans(t)
	var seen trace.SpanContext
	handler := apimw.OtelMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ctx := apimw.ContinueClientTrace(r.Context())
		ctx = apimw.ContinueClientTrace(ctx) // a second call starts no third span
		seen = trace.SpanContextFromContext(ctx)
	}))
	request := httptest.NewRequest(http.MethodPost, "/app/1/mcp", nil)
	request.Header.Set("traceparent", callerHeader)
	handler.ServeHTTP(httptest.NewRecorder(), request)

	if seen.TraceID().String() != callerTraceHex {
		t.Fatalf("handler trace = %s, want the caller's", seen.TraceID())
	}
	if ended := spans.Ended(); len(ended) != 2 {
		t.Fatalf("spans = %d, want the request span and one authenticated span", len(ended))
	}
}
