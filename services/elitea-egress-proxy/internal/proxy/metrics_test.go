package proxy

// ADR-0058 E8.8 (#2442): the proxy's connection handling exposes the server
// series every Go service shares (proxy_server_*: connections by outcome,
// errors by reason, duration by outcome) beside the hand-written
// egress_proxy_* families, whose names alerts read.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/servermetrics"
)

// The hand-written families and their types: a rename breaks every
// dashboard and alert that reads them.
var handWrittenGolden = map[string]string{
	"egress_proxy_connections_total":       "counter",
	"egress_proxy_refusals_total":          "counter",
	"egress_proxy_bytes_total":             "counter",
	"egress_proxy_client_connections":      "gauge",
	"egress_proxy_active_upstreams":        "gauge",
	"egress_proxy_key_reload_errors_total": "counter",
	// Registered by New (Server.runs), read at scrape time.
	"egress_proxy_runs": "gauge",
}

var proxyServerFamilies = map[string]string{
	"proxy_server_connections_total":           "counter",
	"proxy_server_errors_total":                "counter",
	"proxy_server_connection_duration_seconds": "histogram",
}

// parseFamilies reads a text exposition: family name to type, and family
// name to the label names its samples carry.
func parseFamilies(t *testing.T, body string) (map[string]string, map[string]map[string]bool) {
	t.Helper()
	types := map[string]string{}
	labels := map[string]map[string]bool{}
	lines := strings.Split(body, "\n")
	for _, line := range lines {
		if rest, ok := strings.CutPrefix(line, "# TYPE "); ok {
			name, kind, _ := strings.Cut(rest, " ")
			if _, twice := types[name]; twice {
				t.Fatalf("%s is declared twice", name)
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

func TestTheAdminPortServesTheConnectionSeries(t *testing.T) {
	provider, err := observability.NewLocalMetrics(nil)
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, func(o *Options) { o.Metrics.UseProvider(provider) })
	admin := httptest.NewServer(AdminHandler(func() bool { return true }, h.metrics))
	defer admin.Close()
	scrape := func() string {
		t.Helper()
		resp, err := http.Get(admin.URL + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("/metrics: %d %s", resp.StatusCode, body)
		}
		return string(body)
	}

	// Every error series exists before the first error.
	if body := scrape(); !strings.Contains(body, `proxy_server_errors_total{reason="host-not-allowed"} 0`+"\n") ||
		!strings.Contains(body, `proxy_server_errors_total{reason="upstream-error"} 0`+"\n") {
		t.Fatalf("the first scrape lacks the error series at zero:\n%s", body)
	}

	// One connection that succeeds, one that is refused.
	roots := tlsDestination(t, h)
	tok := h.token("exec-metrics", []string{"example.com"}, time.Hour)
	client := clientVia(h, tok, roots)
	resp, err := client.Get("https://example.com/")
	if err != nil {
		t.Fatalf("GET through the proxy: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	client.CloseIdleConnections()
	h.expectRefused("not-allowed.example:443", basic(tok), http.StatusForbidden, ReasonHostNotAllowed)

	want := []string{
		`proxy_server_connections_total{outcome="ok"} 1`,
		`proxy_server_connections_total{outcome="refused"} 1`,
		`proxy_server_errors_total{reason="host-not-allowed"} 1`,
		`proxy_server_connection_duration_seconds_count{outcome="ok"} 1`,
		`proxy_server_connection_duration_seconds_count{outcome="refused"} 1`,
	}
	var body string
	waitFor(t, 5*time.Second, "the connection series", func() bool {
		body = scrape()
		for _, line := range want {
			if !strings.Contains(body, line+"\n") {
				return false
			}
		}
		return true
	})

	types, labels := parseFamilies(t, body)
	for name, kind := range handWrittenGolden {
		if types[name] != kind {
			t.Errorf("hand-written %s is %q, want %q", name, types[name], kind)
		}
	}
	for name := range types {
		if strings.HasPrefix(name, "egress_proxy_") && handWrittenGolden[name] == "" {
			t.Errorf("%s is not in the golden list", name)
		}
	}
	for name, kind := range proxyServerFamilies {
		if types[name] != kind {
			t.Errorf("server family %s is %q, want %q", name, types[name], kind)
		}
	}
	for family, names := range labels {
		for name := range names {
			for _, forbidden := range servermetrics.ForbiddenLabels {
				if name == forbidden || strings.HasPrefix(name, forbidden+"_") {
					t.Errorf("%s carries the label %s", family, name)
				}
			}
		}
	}
}

// Without a provider the admin port serves the hand-written families alone,
// and recording costs nothing.
func TestMetricsWithoutAProviderServeTheHandWrittenFamiliesOnly(t *testing.T) {
	m := NewMetrics()
	m.refusal(ReasonHostNotAllowed)
	m.outcome(OutcomeUpstreamError)
	m.finished(OutcomeOK, time.Second)
	recorder := httptest.NewRecorder()
	m.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("/metrics: %d", recorder.Code)
	}
	if strings.Contains(recorder.Body.String(), "proxy_server_") {
		t.Fatalf("server series without a provider:\n%s", recorder.Body)
	}
}
