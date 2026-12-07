package pgxstats_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/pgxstats"
)

// TestScrapeShowsTheGaugesOfANamedPool opens a pool against the test
// database, holds one connection and reads the gauges from the metrics
// body (ADR-0058 E8.23).
func TestScrapeShowsTheGaugesOfANamedPool(t *testing.T) {
	dsn := os.Getenv("ELITEA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the pool statistics integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	p, err := observability.NewLocalMetrics(nil)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := pgxstats.Register(p.MeterProvider(),
		pgxstats.Pool{Name: "integration", Stat: func() pgxstats.Stat { return pool.Stat() }})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reg.Unregister() }()

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	held := scrape(t, p)
	conn.Release()

	for _, want := range []string{
		`db_pool_acquired_connections{pool="integration"} 1`,
		`db_pool_max_connections{pool="integration"} 4`,
		`db_pool_total_connections{pool="integration"} 1`,
	} {
		if !strings.Contains(held, want) {
			t.Errorf("scrape with one held connection lacks %q:\n%s", want, held)
		}
	}
	for _, name := range pgxstats.Families {
		if !strings.Contains(held, name+`{pool="integration"}`) {
			t.Errorf("scrape lacks family %s", name)
		}
	}
	for _, leak := range []string{config.ConnConfig.Host, config.ConnConfig.Database, config.ConnConfig.User} {
		if leak != "" && strings.Contains(held, `"`+leak+`"`) {
			t.Errorf("scrape names the connection detail %q", leak)
		}
	}

	released := scrape(t, p)
	if !strings.Contains(released, `db_pool_acquired_connections{pool="integration"} 0`) ||
		!strings.Contains(released, `db_pool_idle_connections{pool="integration"} 1`) {
		t.Errorf("scrape after release does not show the idle connection:\n%s", released)
	}
}
