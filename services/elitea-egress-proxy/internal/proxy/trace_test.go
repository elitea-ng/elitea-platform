package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

// withTracer makes the harness's server start its spans on tp.
func withTracer(tp *sdktrace.TracerProvider) harnessOption {
	return func(o *Options) { o.TracerProvider = tp }
}

func recordingHarness(t *testing.T, opts ...harnessOption) (*harness, *tracetest.SpanRecorder) {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	return newHarness(t, append(opts, withTracer(tp))...), recorder
}

func endedSpans(t *testing.T, recorder *tracetest.SpanRecorder, want int) []sdktrace.ReadOnlySpan {
	t.Helper()
	waitFor(t, 5*time.Second, "the connection spans", func() bool { return len(recorder.Ended()) >= want })
	return recorder.Ended()
}

// The proxy's connection span reaches an OTLP/HTTP collector.
func TestAConnectionSpanReachesTheCollector(t *testing.T) {
	bodies := make(chan []byte, 8)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/traces" {
			body, _ := io.ReadAll(r.Body)
			select {
			case bodies <- body:
			default:
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	exporter, err := otlptracehttp.New(context.Background(), otlptracehttp.WithEndpointURL(collector.URL+"/v1/traces"))
	if err != nil {
		t.Fatal(err)
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	h := newHarness(t, withTracer(tp))
	tlsDestination(t, h)
	// A refused request is a whole connection too.
	h.expectRefused("example.com:443", "", http.StatusProxyAuthRequired, ReasonTokenMissing)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// The span ends after the response is written; wait for it to export.
	var body []byte
	select {
	case body = <-bodies:
	case <-ctx.Done():
		t.Fatal("the collector received no span")
	}
	_ = tp.Shutdown(ctx)

	var request coltracepb.ExportTraceServiceRequest
	if err := proto.Unmarshal(body, &request); err != nil {
		t.Fatalf("the collector received no OTLP protobuf: %v", err)
	}
	found := false
	for _, resource := range request.GetResourceSpans() {
		for _, scope := range resource.GetScopeSpans() {
			for _, span := range scope.GetSpans() {
				if span.GetName() == ConnectionSpan {
					found = true
				}
			}
		}
	}
	if !found {
		t.Fatalf("the export holds no %s span: %v", ConnectionSpan, &request)
	}
}

func TestTheConnectionSpanCarriesTheBoundedOutcome(t *testing.T) {
	h, recorder := recordingHarness(t)
	roots := tlsDestination(t, h)
	tok := h.token("exec-span", []string{"example.com"}, time.Hour)
	client := clientVia(h, tok, roots)
	resp, err := client.Get("https://example.com/")
	if err != nil {
		t.Fatalf("GET through the proxy: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	client.CloseIdleConnections()

	spans := endedSpans(t, recorder, 1)
	span := spans[0]
	if span.Name() != ConnectionSpan || span.Parent().IsValid() {
		t.Fatalf("span = %q parent %v, want a root %s", span.Name(), span.Parent(), ConnectionSpan)
	}
	got := map[string]string{}
	for _, kv := range span.Attributes() {
		got[string(kv.Key)] = kv.Value.String()
	}
	if got["egress.mode"] != modeConnect || got["egress.outcome"] != OutcomeOK {
		t.Fatalf("span attributes = %v, want mode connect and outcome ok", got)
	}
}

// A sandbox's trace context never parents the proxy's span.
func TestAClientTraceparentNeverParentsTheSpan(t *testing.T) {
	h, recorder := recordingHarness(t)
	req, err := http.NewRequest(http.MethodGet, "http://"+h.addr+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	span := endedSpans(t, recorder, 1)[0]
	if span.Parent().IsValid() || span.SpanContext().TraceID().String() == "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("the client's traceparent parented the span: %v", span.Parent())
	}
}

// No span attribute holds the destination host, a URL, the token, the run id
// or the client's method text.
func TestNoSpanAttributeHoldsAPlantedMarker(t *testing.T) {
	h, recorder := recordingHarness(t)
	roots := tlsDestination(t, h)
	const (
		hostMarker = "marker-host-5e1c.example"
		execMarker = "exec-marker-5e1c"
		pathMarker = "path-marker-5e1c"
	)
	h.resolver.set(hostMarker, []string{"203.0.113.11"})
	tok := h.token(execMarker, []string{"example.com"}, time.Hour)

	// Allowed CONNECT, refused CONNECT to a host off the allowlist, a refused
	// forward with a path, and a method of the client's own.
	client := clientVia(h, tok, roots)
	if resp, err := client.Get("https://example.com/" + pathMarker); err == nil {
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}
	client.CloseIdleConnections()
	h.expectRefused(hostMarker+":443", basic(tok), http.StatusForbidden, ReasonHostNotAllowed)
	if resp, err := clientVia(h, tok, roots).Get("http://" + hostMarker + "/" + pathMarker); err == nil {
		_ = resp.Body.Close()
	}
	req, err := http.NewRequest("MARKERMETHOD", "http://"+h.addr+"/"+pathMarker, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := http.DefaultClient.Do(req); err == nil {
		_ = resp.Body.Close()
	}

	spans := endedSpans(t, recorder, 4)
	markers := []string{hostMarker, "example.com", execMarker, pathMarker, tok, "MARKERMETHOD", "203.0.113"}
	for _, span := range spans {
		for _, kv := range span.Attributes() {
			value := kv.Value.String()
			for _, marker := range markers {
				if strings.Contains(value, marker) {
					t.Fatalf("span attribute %s = %q holds %q", kv.Key, value, marker)
				}
			}
		}
		for _, event := range span.Events() {
			t.Fatalf("span event %q: the connection span records no events", event.Name)
		}
		if span.Name() != ConnectionSpan {
			t.Fatalf("span name %q", span.Name())
		}
	}
}

// With trace export off (the no-op provider observability.New installs
// without an endpoint), the proxy records nothing.
func TestExportOffRecordsNothing(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.TracerProvider = tracenoop.NewTracerProvider() })
	span := h.srv.startConnectionSpan(httptest.NewRequest(http.MethodConnect, "http://example.com:443", nil))
	if span.IsRecording() || span.SpanContext().IsValid() {
		t.Fatal("the no-op provider recorded a connection span")
	}
	endConnectionSpan(span, &record{mode: http.MethodConnect, outcome: OutcomeOK})
}

func TestModeClassIsBounded(t *testing.T) {
	for method, want := range map[string]string{
		http.MethodConnect: modeConnect, http.MethodGet: modeForward, http.MethodPost: modeForward,
		"BREW": modeOther, "": modeOther,
	} {
		if got := modeClass(method); got != want {
			t.Errorf("modeClass(%q) = %q, want %q", method, got, want)
		}
	}
}
