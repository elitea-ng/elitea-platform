package middleware_test

// ADR-0058 E8.7: the HTTP server instruments, created in init() against the
// global meter provider, are exported on the metrics listener once the
// process installs the Prometheus pipeline.

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
)

// The init()-time instruments bind to the FIRST meter provider the process
// sets (the otel global delegates once), so this package installs it once
// for every test, as main() does through observability.New.
var (
	meterOnce    sync.Once
	meterMetrics *observability.Provider
)

func installedMeterMetrics(t *testing.T) *observability.Provider {
	t.Helper()
	meterOnce.Do(func() {
		provider, err := observability.NewLocalMetrics(nil)
		if err != nil {
			t.Fatalf("NewLocalMetrics: %v", err)
		}
		otel.SetMeterProvider(provider.MeterProvider())
		meterMetrics = provider
	})
	if meterMetrics == nil {
		t.Fatal("the meter provider was not installed")
	}
	return meterMetrics
}

func TestRequestDurationHistogramIsScrapedWithBoundedLabels(t *testing.T) {
	metrics := installedMeterMetrics(t)
	router := chi.NewRouter()
	router.Use(apimw.OtelMiddleware)
	router.Get("/api/v2/projects/{projectID}/things", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v2/projects/4242/things", nil))

	listener := httptest.NewServer(metrics.MetricsHandler())
	t.Cleanup(listener.Close)
	response, err := http.Get(listener.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var body bytes.Buffer
	if _, err := body.ReadFrom(response.Body); err != nil {
		t.Fatal(err)
	}
	text := body.String()

	const wantBucket = `http_server_request_duration_seconds_bucket{http_method="GET",http_route="/api/v2/projects/{projectID}/things",http_status_code="202",le="0.005"}`
	if !strings.Contains(text, wantBucket) {
		t.Fatalf("the scrape lacks %s:\n%s", wantBucket, text)
	}
	if !strings.Contains(text, `http_server_requests_total{http_method="GET",http_route="/api/v2/projects/{projectID}/things",http_status_code="202"} `) {
		t.Fatalf("the scrape lacks the request counter:\n%s", text)
	}
	// The route is the registered pattern: the raw path's id never becomes a
	// label value.
	if strings.Contains(text, "4242") {
		t.Fatalf("a raw path id reached a label:\n%s", text)
	}

	// The composed form the listener writes after the hand-written families.
	var composed bytes.Buffer
	if err := metrics.WriteTextContext(context.Background(), &composed); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(composed.String(), wantBucket) {
		t.Fatal("WriteTextContext lacks the histogram MetricsHandler serves")
	}
}
