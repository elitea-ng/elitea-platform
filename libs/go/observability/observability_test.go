package observability

// Where the spans actually go.
//
// The defect: this package passed the GENERIC endpoint
// (OTEL_EXPORTER_OTLP_ENDPOINT, "http://otel-collector:4318") to
// `otlptracehttp.WithEndpointURL`, which takes the SIGNAL-SPECIFIC form and
// uses it verbatim — pinning a path-less URL to "/" so the default signal path
// is not appended. Every batch went to the collector's root, the collector
// answered 404, and elitea-main logged
//
//	traces export: failed to send to http://otel-collector:4318/: 404 Not Found
//
// every few seconds for the life of the process, having exported nothing.
//
// The first test asserts the derivation. The second one is the one that would
// have caught it: it stands a real HTTP server up as the collector and reads
// the path the exporter posts to.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

func TestTracesEndpointAppendsTheSignalPathToTheGenericEndpoint(t *testing.T) {
	for name, testCase := range map[string]struct {
		config Config
		want   string
	}{
		"the compose stack's collector": {
			config: Config{OTLPEndpoint: "http://otel-collector:4318"},
			want:   "http://otel-collector:4318/v1/traces",
		},
		"a trailing slash": {
			config: Config{OTLPEndpoint: "http://otel-collector:4318/"},
			want:   "http://otel-collector:4318/v1/traces",
		},
		"a path prefix keeps the signal path under it": {
			config: Config{OTLPEndpoint: "https://gateway.example.com/otlp"},
			want:   "https://gateway.example.com/otlp/v1/traces",
		},
		"the signal-specific endpoint is verbatim": {
			config: Config{OTLPTracesEndpoint: "https://collector.example.com/ingest/traces"},
			want:   "https://collector.example.com/ingest/traces",
		},
		"the signal-specific endpoint wins": {
			config: Config{
				OTLPEndpoint:       "http://otel-collector:4318",
				OTLPTracesEndpoint: "https://collector.example.com/ingest/traces",
			},
			want: "https://collector.example.com/ingest/traces",
		},
		"neither defers to the exporter's own environment handling": {
			config: Config{},
			want:   "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := testCase.config.tracesEndpoint(); got != testCase.want {
				t.Fatalf("tracesEndpoint() = %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestExporterPostsToTheTracesPath(t *testing.T) {
	// The end-to-end check. Nothing about the derivation is asserted here: the
	// server records what the OTLP exporter actually requested.
	paths := make(chan string, 4)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case paths <- r.URL.Path:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	ctx := context.Background()
	provider, err := New(ctx, Config{
		ServiceName:    "observability-test",
		ServiceVersion: "0.0.0-test",
		OTLPEndpoint:   collector.URL,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = provider.Shutdown(shutdownCtx)
	})

	_, span := otel.Tracer("observability-test").Start(ctx, "one-span")
	span.End()

	// Shutdown flushes the batcher, so the export happens before the read.
	flushCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := provider.Shutdown(flushCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	select {
	case path := <-paths:
		if path != tracesPath {
			t.Fatalf("the exporter posted to %q, want %q", path, tracesPath)
		}
	default:
		t.Fatal("the collector received no export")
	}
}

// restoreGlobals puts the process-wide providers and propagator back after a
// test that calls New.
func restoreGlobals(t *testing.T) {
	t.Helper()
	prevTP := otel.GetTracerProvider()
	prevMP := otel.GetMeterProvider()
	prevProp := otel.GetTextMapPropagator()
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetMeterProvider(prevMP)
		otel.SetTextMapPropagator(prevProp)
	})
}

// New installs the W3C trace context propagator and nothing else: no
// baggage, so a caller's key-value baggage is never carried to another hop.
func TestNewInstallsTheTraceContextPropagatorWithoutBaggage(t *testing.T) {
	restoreGlobals(t)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
	provider, err := New(context.Background(), Config{ServiceName: "propagator-test"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	fields := otel.GetTextMapPropagator().Fields()
	if !slices.Equal(fields, []string{"traceparent", "tracestate"}) {
		t.Fatalf("propagator fields = %v, want traceparent and tracestate only", fields)
	}
}

func TestUnsetOTLPEndpointUsesNoOpExportersWithoutDialingLocalhost(t *testing.T) {
	restoreGlobals(t)

	t.Setenv("OTEL_SDK_DISABLED", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")

	cfg := ConfigFromEnv("observability-noop-test", "0.0.0-test")
	provider, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("New with empty endpoint: %v", err)
	}
	if provider.tp != nil {
		t.Fatalf("expected nil sdk TracerProvider (no-op) when endpoint is unset")
	}
	_, span := otel.Tracer("observability-noop-test").Start(context.Background(), "noop-span")
	if span.SpanContext().IsValid() {
		t.Fatalf("expected no-op non-recording span when endpoint is unset")
	}
	span.End()

	if err := provider.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown on no-op provider: %v", err)
	}
}
