package main

// ADR-0058 E0.11a (#2338): the main metrics listener serves the security
// signal metrics of the ingester main() installs.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/breaker"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func TestMainMetricsListenerServesTheSignalMetrics(t *testing.T) {
	signals := mustInstallSecuritySignals(t, func(string) (string, bool) { return "", false }, true)
	t.Cleanup(signals.uninstall)
	m := securitySignalMetrics(signals)
	if m == nil {
		t.Fatal("the installed signals give no metrics: the listener would serve none")
	}
	srv := httptest.NewServer(metricsMux(mainMetrics{breaker.NewMetrics(), m}))
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{securitysignal.MetricSignalsTotal, securitysignal.MetricSignalsDropped,
		securitysignal.MetricIngestLag, securitysignal.MetricSignalsReconciled, "elitea_breaker_trips_total"} {
		if !strings.Contains(string(body), "# TYPE "+name+" ") {
			t.Errorf("the main metrics listener does not serve %s", name)
		}
	}
}
