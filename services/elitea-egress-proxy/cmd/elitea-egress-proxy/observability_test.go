package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel"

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
