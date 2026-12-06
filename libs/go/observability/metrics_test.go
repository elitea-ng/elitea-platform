package observability

import (
	"bytes"
	"context"
	"errors"
	"math"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/sdk/resource"
)

func scrapeText(t *testing.T, provider *Provider) string {
	t.Helper()
	var body bytes.Buffer
	if err := provider.WriteTextContext(context.Background(), &body); err != nil {
		t.Fatalf("WriteTextContext: %v", err)
	}
	return body.String()
}

func TestMetricsPipelineNamesBucketsAndDrops(t *testing.T) {
	pipeline, err := newMetricsPipeline(resource.Empty(), []string{"test.per_project"})
	if err != nil {
		t.Fatalf("newMetricsPipeline: %v", err)
	}
	provider := &Provider{metrics: pipeline}
	meter := pipeline.provider.Meter("test")
	ctx := context.Background()

	duration, _ := meter.Float64Histogram("http.server.request.duration", metric.WithUnit("s"))
	duration.Record(ctx, 0.2)
	requests, _ := meter.Int64Counter("http.server.requests_total")
	requests.Add(ctx, 1)
	plain, _ := meter.Int64Counter("elitea.credential.redeem")
	plain.Add(ctx, 1)
	bytesIn, _ := meter.Int64Counter("artifact.storage.bytes_in", metric.WithUnit("By"))
	bytesIn.Add(ctx, 10)
	perProject, _ := meter.Int64Gauge("test.per_project")
	perProject.Record(ctx, 1)

	text := scrapeText(t, provider)
	parser := expfmt.NewTextParser(model.LegacyValidation)
	families, err := parser.TextToMetricFamilies(strings.NewReader(text))
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, text)
	}
	for _, want := range []string{
		"http_server_request_duration_seconds",
		"http_server_requests_total",
		"elitea_credential_redeem_total",
		"artifact_storage_bytes_in_total", /* the unit is already in the name */
	} {
		if _, ok := families[want]; !ok {
			t.Errorf("family %s missing from:\n%s", want, text)
		}
	}
	if strings.Contains(text, "_total_total") {
		t.Errorf("a counter got a second _total:\n%s", text)
	}
	if strings.Contains(text, "per_project") {
		t.Errorf("a dropped instrument was exported:\n%s", text)
	}
	if strings.Contains(text, "target_info") || strings.Contains(text, "otel_scope_") {
		t.Errorf("target_info or scope labels were exported:\n%s", text)
	}

	// Fixed buckets: exactly SecondsBuckets plus +Inf.
	histogram := families["http_server_request_duration_seconds"].GetMetric()[0].GetHistogram()
	buckets := histogram.GetBucket()
	if got, want := len(buckets), len(SecondsBuckets)+1; got != want {
		t.Fatalf("buckets = %d, want %d", got, want)
	}
	if !math.IsInf(buckets[len(buckets)-1].GetUpperBound(), 1) {
		t.Fatalf("last bucket = %v, want +Inf", buckets[len(buckets)-1].GetUpperBound())
	}
	for i, bucket := range buckets[:len(SecondsBuckets)] {
		if bucket.GetUpperBound() != SecondsBuckets[i] {
			t.Fatalf("bucket %d = %v, want %v", i, bucket.GetUpperBound(), SecondsBuckets[i])
		}
	}

	// The handler serves the same families.
	recorder := httptest.NewRecorder()
	provider.MetricsHandler().ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(recorder.Body.String(), "http_server_requests_total") {
		t.Fatalf("handler body lacks the counter:\n%s", recorder.Body.String())
	}
}

// Trace export off (the chart's default without a collector) still installs
// the meter provider: the metrics listener keeps its series.
func TestNewInstallsTheMeterProviderWithTraceExportOff(t *testing.T) {
	restoreGlobals(t)
	provider, err := New(context.Background(), Config{ServiceName: "metrics-test", Enabled: false})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if provider.metrics == nil {
		t.Fatal("no meter provider with trace export off")
	}
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	counter, _ := provider.metrics.provider.Meter("t").Int64Counter("metrics.test.calls")
	counter.Add(context.Background(), 1)
	if !strings.Contains(scrapeText(t, provider), "metrics_test_calls_total 1") {
		t.Fatalf("counter not served:\n%s", scrapeText(t, provider))
	}
}

func TestZeroProviderServesNoMetrics(t *testing.T) {
	var provider *Provider
	if text := scrapeText(t, provider); text != "" {
		t.Fatalf("nil provider wrote %q", text)
	}
	recorder := httptest.NewRecorder()
	provider.MetricsHandler().ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
	if recorder.Body.Len() != 0 {
		t.Fatalf("nil provider handler wrote %q", recorder.Body.String())
	}
}

// A New that fails after building the meter pipeline installs nothing: the
// global meter provider is the one before the call.
func TestFailedNewLeavesNoMeterProviderBehind(t *testing.T) {
	restoreGlobals(t)
	previous := newTraceExporter
	newTraceExporter = func(context.Context, ...otlptracehttp.Option) (*otlptrace.Exporter, error) {
		return nil, errors.New("exporter refused")
	}
	t.Cleanup(func() { newTraceExporter = previous })
	before := otel.GetMeterProvider()
	_, err := New(context.Background(), Config{ServiceName: "metrics-test", Enabled: true, OTLPEndpoint: "http://collector:4318"})
	if err == nil {
		t.Fatal("New succeeded with a failing exporter")
	}
	if otel.GetMeterProvider() != before {
		t.Fatal("a failed New installed its meter provider")
	}
}
