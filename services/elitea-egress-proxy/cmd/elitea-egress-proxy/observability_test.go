package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
)

func TestEgressProxyObservabilityInitAndShutdown(t *testing.T) {
	paths := make(chan string, 2)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case paths <- r.URL.Path:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	prev := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	t.Setenv("OTEL_SDK_DISABLED", "false")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", collector.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")

	provider, err := observability.New(context.Background(), observability.ConfigFromEnv("elitea-egress-proxy", ""))
	if err != nil {
		t.Fatalf("observability.New: %v", err)
	}
	_, span := otel.Tracer("elitea-egress-proxy").Start(context.Background(), "test-span")
	span.End()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := provider.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	select {
	case p := <-paths:
		if p != "/v1/traces" {
			t.Fatalf("collector path = %q, want /v1/traces", p)
		}
	default:
		t.Fatal("expected span flush to collector")
	}
}

// Without an endpoint, and with OTEL_SDK_DISABLED=true even with one, the
// service creates no exporter and opens no connection: the tracer provider
// is the no-op one and the collector receives nothing (ADR-0058 section 11,
// E8.5).
func TestEgressProxyExportsNothingWithoutAnEndpointOrWhenDisabled(t *testing.T) {
	requests := make(chan string, 4)
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case requests <- r.URL.Path:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	prev := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	for name, env := range map[string][3]string{
		"no endpoint": {"false", "", ""},
		"disabled":    {"true", collector.URL, collector.URL + "/v1/traces"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("OTEL_SDK_DISABLED", env[0])
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", env[1])
			t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", env[2])
			provider, err := observability.New(context.Background(), observability.ConfigFromEnv("elitea-egress-proxy", ""))
			if err != nil {
				t.Fatalf("observability.New: %v", err)
			}
			if _, ok := otel.GetTracerProvider().(tracenoop.TracerProvider); !ok {
				t.Fatalf("tracer provider = %T, want the no-op one", otel.GetTracerProvider())
			}
			_, span := otel.Tracer("elitea-egress-proxy").Start(context.Background(), "test-span")
			if span.IsRecording() {
				t.Fatal("a span records with trace export off")
			}
			span.End()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := provider.Shutdown(ctx); err != nil {
				t.Fatalf("Shutdown: %v", err)
			}
		})
	}
	select {
	case p := <-requests:
		t.Fatalf("the collector received %q with trace export off", p)
	default:
	}
}
