package httperr

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/trace"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// C2: the body is the sentence, the code and the support reference only.
// The cause, a panic value or a stack never reach the client; the log line
// carries them.
func TestTheBodyCarriesTheSentenceCodeAndSupportRefOnly(t *testing.T) {
	cases := map[string]struct {
		status int
		fault  *faults.Error
	}{
		"expected":   {http.StatusServiceUnavailable, faults.New(faults.ToolkitSettingsUnresolved, errors.New("secret-cause: dsn postgres://u:pw@h/db"))},
		"unexpected": {http.StatusInternalServerError, faults.Unexpected(errors.New("secret-cause: nil map in resolver"))},
		"panic":      {http.StatusInternalServerError, faults.Panic("secret-cause: token=abc")},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			request := httptest.NewRequest(http.MethodGet, "/x", nil)
			request = request.WithContext(faults.WithSupportRef(request.Context(), "sr-00112233445566ff"))
			recorder := httptest.NewRecorder()
			Write(recorder, request, logger, tc.status, tc.fault)

			if recorder.Code != tc.status || recorder.Header().Get(SupportRefHeader) != "sr-00112233445566ff" {
				t.Fatalf("status %d header %q", recorder.Code, recorder.Header().Get(SupportRefHeader))
			}
			var body map[string]any
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if len(body) != 3 || body["error"] != tc.fault.Code().Sentence() || body["code"] != tc.fault.Code().String() || body["support_ref"] != "sr-00112233445566ff" {
				t.Fatalf("body = %v", body)
			}
			for _, leak := range []string{"secret-cause", "goroutine", ".go:", "postgres://"} {
				if strings.Contains(recorder.Body.String(), leak) {
					t.Fatalf("the body carries %q: %s", leak, recorder.Body.String())
				}
			}
			if !strings.Contains(logs.String(), tc.fault.Code().String()) {
				t.Fatalf("nothing was logged: %q", logs.String())
			}
		})
	}
}

// ADR-0058 E8.20: inside a traced request the body carries the server span's
// trace id beside the support reference, and no span id.
func TestATracedErrorBodyCarriesTheServerSpansTraceID(t *testing.T) {
	traceID, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	spanID, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	spanContext := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled})
	request := httptest.NewRequest(http.MethodGet, "/x", nil)
	ctx := faults.WithSupportRef(trace.ContextWithSpanContext(request.Context(), spanContext), "sr-00112233445566ff")
	recorder := httptest.NewRecorder()
	Write(recorder, request.WithContext(ctx), slog.New(slog.DiscardHandler), http.StatusInternalServerError, faults.Unexpected(errors.New("boom")))

	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["trace_id"] != "4bf92f3577b34da6a3ce929d0e0e4736" || body["support_ref"] != "sr-00112233445566ff" {
		t.Fatalf("body = %v, want the span's trace id beside the support reference", body)
	}
	if strings.Contains(recorder.Body.String(), "00f067aa0ba902b7") {
		t.Fatalf("the body carries the span id: %s", recorder.Body.String())
	}
	if len(recorder.Header().Values("traceparent")) != 0 {
		t.Fatalf("the answer gained a traceparent header: %v", recorder.Header())
	}
}

// The trace id goes only beside a support reference: a traced request
// answered with none carries neither.
func TestATracedErrorBodyWithoutASupportRefHasNoTraceID(t *testing.T) {
	traceID, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	spanID, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	spanContext := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled})
	request := httptest.NewRequest(http.MethodGet, "/x", nil)
	request = request.WithContext(trace.ContextWithSpanContext(request.Context(), spanContext))
	recorder := httptest.NewRecorder()
	Write(recorder, request, slog.New(slog.DiscardHandler), http.StatusInternalServerError, faults.Unexpected(errors.New("boom")))
	if strings.Contains(recorder.Body.String(), "trace_id") || strings.Contains(recorder.Body.String(), "support_ref") {
		t.Fatalf("body = %s, want neither a support reference nor a trace id", recorder.Body.String())
	}
}

// With no valid span context the body is byte-identical to the body before
// the field existed: the golden below is today's encoding.
func TestAnUntracedErrorBodyIsByteIdenticalToToday(t *testing.T) {
	fault := faults.Unexpected(errors.New("boom"))
	want := `{"error":` + mustJSON(t, fault.Code().Sentence()) + `,"code":` + mustJSON(t, fault.Code().String()) + `,"support_ref":"sr-00112233445566ff"}` + "\n"
	for name, ctx := range map[string]func(*http.Request) *http.Request{
		"no span": func(r *http.Request) *http.Request { return r },
		"invalid span": func(r *http.Request) *http.Request {
			return r.WithContext(trace.ContextWithSpanContext(r.Context(), trace.SpanContext{}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/x", nil)
			request = ctx(request.WithContext(faults.WithSupportRef(request.Context(), "sr-00112233445566ff")))
			recorder := httptest.NewRecorder()
			Write(recorder, request, slog.New(slog.DiscardHandler), http.StatusInternalServerError, fault)
			if got := recorder.Body.String(); got != want {
				t.Fatalf("body = %q, want %q", got, want)
			}
		})
	}
}

func mustJSON(t *testing.T, value string) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
