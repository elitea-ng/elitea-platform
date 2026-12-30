package main

// ADR-0058 E8.16c (#2690): the names on the scheduler's health port are a
// contract. The chart's dashboards read them (scripts/ci/metric-names.mjs
// reads testdata/metrics-names.txt), so a rename must fail here first.
//
// The test composes the port the way production does (the hand-written
// write-back and retention families, then the meter pipeline with the pool
// statistics registered), records one request, scrapes, and compares the
// family names and types with the golden file.
//
// Regenerate after a deliberate change:
//
//	go test ./cmd/elitea-scheduler -run TestHealthPortMetricNames -update-metrics-names

import (
	"context"
	"flag"
	"fmt"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/budgetwriteback"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/processedevents"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/securitysignalretention"
)

var updateMetricsNames = flag.Bool("update-metrics-names", false, "rewrite testdata/metrics-names.txt from the composed scrape")

const metricsNamesGolden = "testdata/metrics-names.txt"

const metricsNamesHeader = `# Families served on the scheduler's health port (GET /metrics), one
# "name type" per line: the hand-written write-back and retention families
# (with the gauges that appear once a consumer is seen) and the meter
# pipeline's (the server series and the pool statistics).
# Dashboards read these names (scripts/ci/metric-names.mjs): a rename is a
# breaking change.
# Regenerate: go test ./cmd/elitea-scheduler -run TestHealthPortMetricNames -update-metrics-names
`

func TestHealthPortMetricNames(t *testing.T) {
	provider, err := observability.NewLocalMetrics(nil)
	if err != nil {
		t.Fatal(err)
	}
	// pgxpool connects on demand: this pool never dials.
	config, err := pgxpool.ParseConfig("postgres://scheduler@127.0.0.1:1/scheduler?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	defer registerPoolMetrics(provider, pool)()

	srv := httptest.NewServer(newHealthMux(&switchable{}, budgetwriteback.NewStatus(), provider))
	defer srv.Close()
	get(t, srv.URL+"/healthz")
	_, body := get(t, srv.URL+"/metrics")
	types, _ := families(t, body)
	// The hand-written gauges appear once a consumer is seen: the declared
	// lists add them, and a scraped family must match its declared type.
	for _, declared := range []map[string]string{budgetwriteback.MetricFamilies, securitysignalretention.MetricFamilies, processedevents.MetricFamilies} {
		for name, kind := range declared {
			if scraped, ok := types[name]; ok && scraped != kind {
				t.Errorf("%s is scraped as %s and declared as %s", name, scraped, kind)
			}
			types[name] = kind
		}
	}

	names := make([]string, 0, len(types))
	for name := range types {
		names = append(names, name)
	}
	slices.Sort(names)
	var got strings.Builder
	got.WriteString(metricsNamesHeader)
	for _, name := range names {
		fmt.Fprintf(&got, "%s %s\n", name, types[name])
	}

	if *updateMetricsNames {
		if err := os.WriteFile(metricsNamesGolden, []byte(got.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(metricsNamesGolden)
	if err != nil {
		t.Fatalf("read %s: %v (regenerate with -update-metrics-names)", metricsNamesGolden, err)
	}
	if got.String() != string(want) {
		t.Fatalf("the health port's families changed; dashboards read these names. Regenerate %s with -update-metrics-names after a deliberate change.\ngot:\n%s\nwant:\n%s", metricsNamesGolden, got.String(), want)
	}
}
