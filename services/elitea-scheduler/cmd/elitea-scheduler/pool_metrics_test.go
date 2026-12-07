package main

// ADR-0058 E8.23 (#2695): the scheduler's pool statistics on the health
// port's /metrics.

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/pgxstats"
	"github.com/elitea-ng/elitea-platform/services/elitea-scheduler/internal/budgetwriteback"
)

func TestTheHealthPortServesThePoolStatistics(t *testing.T) {
	provider, err := observability.NewLocalMetrics(nil)
	if err != nil {
		t.Fatal(err)
	}
	// pgxpool connects on demand: this pool never dials.
	config, err := pgxpool.ParseConfig("postgres://scheduler:secret@127.0.0.1:1/elitea_scheduler?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = 6
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	stop := registerPoolMetrics(provider, pool)
	defer stop()

	srv := httptest.NewServer(newHealthMux(&switchable{}, budgetwriteback.NewStatus(), provider))
	defer srv.Close()
	_, body := get(t, srv.URL+"/metrics")

	types, labels := families(t, body)
	for _, family := range pgxstats.Families {
		if _, ok := types[family]; !ok {
			t.Errorf("/metrics lacks %s:\n%s", family, body)
			continue
		}
		if len(labels[family]) != 1 || !labels[family][pgxstats.PoolLabel] {
			t.Errorf("%s labels = %v, want only %q", family, labels[family], pgxstats.PoolLabel)
		}
	}
	if !strings.Contains(body, `db_pool_max_connections{pool="scheduler"} 6`) {
		t.Errorf("/metrics lacks the scheduler pool's maximum:\n%s", body)
	}
	for _, leak := range []string{"secret", "elitea_scheduler", "127.0.0.1"} {
		if strings.Contains(body, leak) {
			t.Errorf("/metrics names the connection detail %q", leak)
		}
	}
}
