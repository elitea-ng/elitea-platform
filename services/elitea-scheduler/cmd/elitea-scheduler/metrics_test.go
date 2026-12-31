package main

// ADR-0058 E8.8 (#2442): the scheduler's health port exposes the request,
// 5xx and duration series of package servermetrics beside the hand-written
// write-back families, under names that alerts read.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/servermetrics"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/budgetwriteback"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/processedevents"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/securitysignalretention"
)

// The hand-written families of the health port: a rename is a breaking
// change for the chart's PrometheusRule and every dashboard.
var schedulerHandWrittenGolden = map[string]string{
	"budget_writeback_dropped_total": "counter",
	// ADR-0078 (issue 4874): written once the consumer is configured.
	"budget_writeback_detached_seconds": "gauge",
	"budget_writeback_num_ack_pending":  "gauge",
	"budget_writeback_num_redelivered":  "gauge",
	// ADR-0058 E0.16b (issue 2642).
	"elitea_security_signal_partition_delete_unconfirmed_total": "counter",
	// ADR-0078 (issue 4872): the dedup ledger's retention.
	"elitea_processed_events_deleted_total":          "counter",
	"elitea_processed_events_oldest_row_age_seconds": "gauge",
	"elitea_processed_events_sweep_refused_total":    "counter",
}

// The server series, the same names as every other Go service's HTTP port.
var schedulerServerFamilies = map[string]string{
	"http_server_requests_total":           "counter",
	"http_server_errors_total":             "counter",
	"http_server_request_duration_seconds": "histogram",
}

// switchable answers 200 or 503.
type switchable struct{ fail atomic.Bool }

func (s *switchable) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	if s.fail.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

// families parses a text exposition: family name to type, and family name
// to the label names its samples carry.
func families(t *testing.T, body string) (map[string]string, map[string]map[string]bool) {
	t.Helper()
	types := map[string]string{}
	labels := map[string]map[string]bool{}
	lines := strings.Split(body, "\n")
	for _, line := range lines {
		if rest, ok := strings.CutPrefix(line, "# TYPE "); ok {
			name, kind, _ := strings.Cut(rest, " ")
			if _, twice := types[name]; twice {
				t.Fatalf("%s is declared twice: Prometheus would refuse the scrape", name)
			}
			types[name] = kind
			labels[name] = map[string]bool{}
		}
	}
	for _, line := range lines {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		series, _, _ := strings.Cut(line, " ")
		metric, set, _ := strings.Cut(series, "{")
		family := metric
		for _, suffix := range []string{"_bucket", "_sum", "_count"} {
			if base, ok := strings.CutSuffix(metric, suffix); ok && types[base] == "histogram" {
				family = base
			}
		}
		if _, ok := types[family]; !ok {
			t.Fatalf("sample %q has no TYPE line", line)
		}
		for _, pair := range strings.Split(strings.TrimSuffix(set, "}"), ",") {
			if name, _, ok := strings.Cut(pair, "="); ok && name != "le" {
				labels[family][name] = true
			}
		}
	}
	return types, labels
}

func TestTheHealthPortServesTheServerSeries(t *testing.T) {
	provider, err := observability.NewLocalMetrics(nil)
	if err != nil {
		t.Fatal(err)
	}
	healthz := &switchable{}
	srv := httptest.NewServer(newHealthMux(healthz, budgetwriteback.NewStatus(), provider))
	defer srv.Close()

	// The error series exists before the first error.
	if _, body := get(t, srv.URL+"/metrics"); !strings.Contains(body, `http_server_errors_total{http_route="/healthz"} 0`+"\n") {
		t.Fatalf("the first scrape lacks the /healthz error series at zero:\n%s", body)
	}

	if code, _ := get(t, srv.URL+"/healthz"); code != http.StatusOK {
		t.Fatalf("healthz: %d", code)
	}
	healthz.fail.Store(true)
	if code, _ := get(t, srv.URL+"/healthz"); code != http.StatusServiceUnavailable {
		t.Fatalf("failing healthz: %d", code)
	}
	if code, _ := get(t, srv.URL+"/no-such-route"); code != http.StatusNotFound {
		t.Fatalf("an unknown path: %d", code)
	}

	code, body := get(t, srv.URL+"/metrics")
	if code != http.StatusOK {
		t.Fatalf("/metrics: %d", code)
	}
	for _, line := range []string{
		`http_server_requests_total{http_method="GET",http_route="/healthz",http_status_code="200"} 1`,
		`http_server_requests_total{http_method="GET",http_route="/healthz",http_status_code="503"} 1`,
		`http_server_requests_total{http_method="GET",http_route="unmatched",http_status_code="404"} 1`,
		`http_server_errors_total{http_route="/healthz"} 1`,
		`http_server_request_duration_seconds_count{http_method="GET",http_route="/healthz",http_status_code="503"} 1`,
	} {
		if !strings.Contains(body, line+"\n") {
			t.Errorf("/metrics lacks %q", line)
		}
	}
	if strings.Contains(body, "no-such-route") {
		t.Error("a path the mux does not serve became a label value")
	}

	types, labels := families(t, body)
	for name, kind := range schedulerServerFamilies {
		if types[name] != kind {
			t.Errorf("%s is %q, want %q", name, types[name], kind)
		}
	}
	// The golden list: every hand-written family the scheduler writes, and
	// what this scrape shows of it (the gauges only once a consumer is seen).
	handWritten := map[string]string{}
	for name, kind := range budgetwriteback.MetricFamilies {
		handWritten[name] = kind
	}
	for name, kind := range securitysignalretention.MetricFamilies {
		handWritten[name] = kind
	}
	for name, kind := range processedevents.MetricFamilies {
		handWritten[name] = kind
	}
	if len(handWritten) != len(schedulerHandWrittenGolden) {
		t.Fatalf("the hand-written families are %v, the golden list %v", handWritten, schedulerHandWrittenGolden)
	}
	for name, kind := range schedulerHandWrittenGolden {
		if handWritten[name] != kind {
			t.Errorf("hand-written %s: %q, golden %q", name, handWritten[name], kind)
		}
	}
	if types["budget_writeback_dropped_total"] != "counter" {
		t.Error("the scrape lacks budget_writeback_dropped_total")
	}
	if types["elitea_security_signal_partition_delete_unconfirmed_total"] != "counter" {
		t.Error("the scrape lacks elitea_security_signal_partition_delete_unconfirmed_total")
	}
	for name := range types {
		if (strings.HasPrefix(name, "budget_writeback_") || strings.HasPrefix(name, "elitea_security_signal_") ||
			strings.HasPrefix(name, "elitea_processed_events_")) &&
			schedulerHandWrittenGolden[name] == "" {
			t.Errorf("%s is not in the golden list", name)
		}
	}
	for family, names := range labels {
		if _, server := schedulerServerFamilies[family]; !server {
			continue
		}
		for name := range names {
			for _, forbidden := range servermetrics.ForbiddenLabels {
				if name == forbidden || strings.HasPrefix(name, forbidden+"_") {
					t.Errorf("%s carries the label %s", family, name)
				}
			}
		}
	}
}
