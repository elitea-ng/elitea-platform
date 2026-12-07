package main

// ADR-0058 E8.23 (#2695): Main exports the statistics of every pool it
// builds, under a fixed pool name.

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/pgxstats"
)

// staticPoolStat is a pool's statistics with fixed values.
type staticPoolStat struct{}

func (staticPoolStat) AcquiredConns() int32                { return 1 }
func (staticPoolStat) IdleConns() int32                    { return 1 }
func (staticPoolStat) TotalConns() int32                   { return 2 }
func (staticPoolStat) MaxConns() int32                     { return 8 }
func (staticPoolStat) EmptyAcquireCount() int64            { return 0 }
func (staticPoolStat) EmptyAcquireWaitTime() time.Duration { return 0 }
func (staticPoolStat) CanceledAcquireCount() int64         { return 0 }

// lazyPool is a pool that never connected: pgxpool opens connections on
// demand, so its statistics read zero and its maximum is the configured one.
func lazyPool(t *testing.T, maxConns int32) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig("postgres://metrics:secret@127.0.0.1:1/elitea_metrics?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = maxConns
	config.MinConns = 0
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func scrapeLocal(t *testing.T, p *observability.Provider) string {
	t.Helper()
	var body bytes.Buffer
	if err := p.WriteTextContext(context.Background(), &body); err != nil {
		t.Fatal(err)
	}
	return body.String()
}

func TestMainAndRuntimePoolsAreRegistered(t *testing.T) {
	otel, err := observability.NewLocalMetrics(droppedInstruments)
	if err != nil {
		t.Fatal(err)
	}
	stopMain := registerPoolMetrics(otel.MeterProvider(), mainPoolName, lazyPool(t, 16))
	defer stopMain()

	runtime := lazyPool(t, 4)
	closed := false
	resource := withPoolMetrics(otel.MeterProvider(), "sse-replay", runtimePoolResource{pool: runtime, close: func() { closed = true }})

	body := scrapeLocal(t, otel)
	for _, family := range pgxstats.Families {
		for _, pool := range []string{"main", "runtime_sse_replay"} {
			if !strings.Contains(body, family+`{pool="`+pool+`"}`) {
				t.Errorf("scrape lacks %s for pool %s:\n%s", family, pool, body)
			}
		}
	}
	if !strings.Contains(body, `db_pool_max_connections{pool="main"} 16`) || !strings.Contains(body, `db_pool_max_connections{pool="runtime_sse_replay"} 4`) {
		t.Errorf("the configured maxima are not exported:\n%s", body)
	}
	for _, leak := range []string{"metrics", "secret", "elitea_metrics", "127.0.0.1"} {
		if strings.Contains(body, `"`+leak+`"`) {
			t.Errorf("the scrape names the connection detail %q", leak)
		}
	}

	resource.close()
	if !closed {
		t.Fatal("closing the resource did not close the pool")
	}
	if after := scrapeLocal(t, otel); strings.Contains(after, `pool="runtime_sse_replay"`) {
		t.Errorf("a closed runtime pool is still exported:\n%s", after)
	}
}

func TestEveryRuntimePoolNameIsAValidLabel(t *testing.T) {
	for _, role := range []string{"admission-publisher", "control", "output", "sse-replay", "terminal-effects", "content",
		"vector-introspection", "code-debug-agentstate", "compiled-snapshot-agentstate"} {
		if name := runtimePoolName(role); !pgxstats.ValidName(name) {
			t.Errorf("runtime pool %q gets the label %q, which pgxstats refuses", role, name)
		}
	}
	if !pgxstats.ValidName(mainPoolName) {
		t.Errorf("the main pool label %q is refused", mainPoolName)
	}
}
