package llmproxy

// ADR-0058 E8.20 (#2692): the gateway's error bodies carry the request's
// trace id in error.trace_id beside error.support_ref, for a refused and for
// a failed request, and the response gets no new header for it.

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/trace"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
)

const testTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"

// tracedRequest is req with a valid span context, as the gRPC listener's
// server span gives every call.
func tracedRequest(t *testing.T, req *http.Request) *http.Request {
	t.Helper()
	traceID, err := trace.TraceIDFromHex(testTraceID)
	if err != nil {
		t.Fatal(err)
	}
	spanID, err := trace.SpanIDFromHex("00f067aa0ba902b7")
	if err != nil {
		t.Fatal(err)
	}
	spanContext := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled})
	return req.WithContext(trace.ContextWithSpanContext(req.Context(), spanContext))
}

// withRouterChain mounts handler the way internal/api does: the support
// reference first, then the request log's writer.
func withRouterChain(handler http.Handler) http.Handler {
	return SupportRefScope(requestlog.MiddlewareWithClasses(nil, nil)(handler))
}

type traceErrorBody struct {
	Error struct {
		Type       string `json:"type"`
		SupportRef string `json:"support_ref"`
		TraceID    string `json:"trace_id"`
	} `json:"error"`
}

func decodeTraceErrorBody(t *testing.T, rec *httptest.ResponseRecorder) traceErrorBody {
	t.Helper()
	var body traceErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v (%s)", err, rec.Body.String())
	}
	return body
}

func failingHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusBadGateway, "api_error", "upstream failed", "upstream_error")
	})
}

func guardrailRefusingHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		v := &guardrail.Verdict{Stage: guardrail.StageInput, Outcome: guardrail.OutcomeBlocked}
		writeGuardrailRefusal(w, v, "0123456789abcdef0123456789abcdef")
	})
}

func TestErrorBodiesCarryTheTraceIDBesideTheSupportRef(t *testing.T) {
	cases := map[string]struct {
		handler http.Handler
		status  int
	}{
		"failed":             {failingHandler(), http.StatusBadGateway},
		"refused by policy":  {refusingChat(t, slog.New(slog.DiscardHandler)), http.StatusForbidden},
		"refused by a guard": {guardrailRefusingHandler(), http.StatusBadRequest},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			withRouterChain(tc.handler).ServeHTTP(rec, tracedRequest(t, refusedChatRequest()))
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.status, rec.Body.String())
			}
			body := decodeTraceErrorBody(t, rec)
			if body.Error.TraceID != testTraceID {
				t.Fatalf("error.trace_id = %q, want %q (%s)", body.Error.TraceID, testTraceID, rec.Body.String())
			}
			if !supportRefForm.MatchString(body.Error.SupportRef) || body.Error.SupportRef != rec.Header().Get(SupportRefHeader) {
				t.Fatalf("error.support_ref = %q, header %q", body.Error.SupportRef, rec.Header().Get(SupportRefHeader))
			}
			if strings.Contains(rec.Body.String(), "00f067aa0ba902b7") {
				t.Fatalf("the body carries the span id: %s", rec.Body.String())
			}
			for key := range rec.Header() {
				if strings.Contains(strings.ToLower(key), "trace") {
					t.Fatalf("the response gained a header %q", key)
				}
			}
		})
	}
}

func TestAnUntracedErrorBodyHasNoTraceID(t *testing.T) {
	rec := httptest.NewRecorder()
	withRouterChain(failingHandler()).ServeHTTP(rec, refusedChatRequest())
	if strings.Contains(rec.Body.String(), "trace_id") {
		t.Fatalf("an untraced body carries trace_id: %s", rec.Body.String())
	}
	invalid := refusedChatRequest()
	invalid = invalid.WithContext(trace.ContextWithSpanContext(context.Background(), trace.SpanContext{}))
	rec = httptest.NewRecorder()
	withRouterChain(failingHandler()).ServeHTTP(rec, invalid)
	if strings.Contains(rec.Body.String(), "trace_id") {
		t.Fatalf("a body with an invalid span context carries trace_id: %s", rec.Body.String())
	}
}

// A client header that looks like trace context never becomes the body's
// trace id: the value comes from the span context alone.
func TestAClientTraceparentIsNotEchoed(t *testing.T) {
	req := refusedChatRequest()
	req.Header.Set("traceparent", "00-"+strings.Repeat("ab", 16)+"-"+strings.Repeat("cd", 8)+"-01")
	rec := httptest.NewRecorder()
	withRouterChain(failingHandler()).ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), strings.Repeat("ab", 16)) || strings.Contains(rec.Body.String(), "trace_id") {
		t.Fatalf("the client's traceparent reached the body: %s", rec.Body.String())
	}
}

// unwrappingWriter wraps a writer the way a later middleware would, and
// exposes it through Unwrap only.
type unwrappingWriter struct{ inner http.ResponseWriter }

func (u unwrappingWriter) Header() http.Header         { return u.inner.Header() }
func (u unwrappingWriter) Write(b []byte) (int, error) { return u.inner.Write(b) }
func (u unwrappingWriter) WriteHeader(status int)      { u.inner.WriteHeader(status) }
func (u unwrappingWriter) Unwrap() http.ResponseWriter { return u.inner }

// opaqueWriter wraps a writer and hides it: no Unwrap.
type opaqueWriter struct{ inner http.ResponseWriter }

func (o opaqueWriter) Header() http.Header         { return o.inner.Header() }
func (o opaqueWriter) Write(b []byte) (int, error) { return o.inner.Write(b) }
func (o opaqueWriter) WriteHeader(status int)      { o.inner.WriteHeader(status) }

// A middleware between the request log and the handler that wraps the writer
// keeps the trace id in the body when its wrapper unwraps; one that hides the
// writer drops it, and the body still carries the support reference.
func TestAWrappedWriterKeepsTheTraceIDWhenItUnwraps(t *testing.T) {
	wrap := func(hide bool) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hide {
				failingHandler().ServeHTTP(opaqueWriter{w}, r)
				return
			}
			failingHandler().ServeHTTP(unwrappingWriter{unwrappingWriter{w}}, r)
		})
	}
	rec := httptest.NewRecorder()
	withRouterChain(wrap(false)).ServeHTTP(rec, tracedRequest(t, refusedChatRequest()))
	if body := decodeTraceErrorBody(t, rec); body.Error.TraceID != testTraceID {
		t.Fatalf("through an unwrapping writer error.trace_id = %q, want %q", body.Error.TraceID, testTraceID)
	}
	rec = httptest.NewRecorder()
	withRouterChain(wrap(true)).ServeHTTP(rec, tracedRequest(t, refusedChatRequest()))
	body := decodeTraceErrorBody(t, rec)
	if body.Error.TraceID != "" || !supportRefForm.MatchString(body.Error.SupportRef) {
		t.Fatalf("through an opaque writer error = %+v, want a support_ref and no trace_id", body.Error)
	}
}
