package main

import (
	"expvar"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// gatewayPoolName is the pool label of the gateway's PostgreSQL pool
// (ADR-0058 E8.23).
const gatewayPoolName = "gateway"

// The pool families: the names, types and meaning of package
// libs/go/observability/pgxstats, which elitea-main and the scheduler
// export, so one dashboard reads every service's pool. This module serves a
// hand-written /metrics, so it writes them itself from pgxpool.Stat; the
// names must not drift from pgxstats.Families
// (TestMetricsRoute_ServesThePoolStatistics in metrics_test.go holds that).
const (
	metricPoolAcquired     = "db_pool_acquired_connections"
	metricPoolIdle         = "db_pool_idle_connections"
	metricPoolTotal        = "db_pool_total_connections"
	metricPoolMax          = "db_pool_max_connections"
	metricPoolAcquireWaits = "db_pool_acquire_waits_total"
	metricPoolWaitSeconds  = "db_pool_acquire_wait_seconds_total"
	metricPoolCanceled     = "db_pool_canceled_acquires_total"
)

// poolStat is the part of *pgxpool.Stat the families read.
type poolStat interface {
	AcquiredConns() int32
	IdleConns() int32
	TotalConns() int32
	MaxConns() int32
	EmptyAcquireCount() int64
	EmptyAcquireWaitTime() time.Duration
	CanceledAcquireCount() int64
}

// poolMetrics are the pool families of pool, read at scrape time: no cost
// on the request path. The only label is pool="gateway"; no DSN, role,
// database or host is ever a label. A gateway with no database pool lists
// none.
func poolMetrics(pool *pgxpool.Pool) []gatewayMetric {
	if pool == nil {
		return nil
	}
	return poolStatMetrics(func() poolStat { return pool.Stat() })
}

func poolStatMetrics(stat func() poolStat) []gatewayMetric {
	label := `pool="` + gatewayPoolName + `"`
	family := func(name, kind, help string, value func(poolStat) float64) gatewayMetric {
		read := func() float64 { return value(stat()) }
		return gatewayMetric{
			name: name,
			kind: kind,
			help: help,
			v:    expvar.Func(func() any { return read() }),
			floatSamples: func() []floatSample {
				return []floatSample{{labels: label, value: read()}}
			},
		}
	}
	return []gatewayMetric{
		family(metricPoolAcquired, "gauge", "Connections of the pool in use.",
			func(s poolStat) float64 { return float64(s.AcquiredConns()) }),
		family(metricPoolIdle, "gauge", "Idle connections of the pool.",
			func(s poolStat) float64 { return float64(s.IdleConns()) }),
		family(metricPoolTotal, "gauge", "Open connections of the pool: acquired, idle and being opened.",
			func(s poolStat) float64 { return float64(s.TotalConns()) }),
		family(metricPoolMax, "gauge", "The configured maximum of connections of the pool.",
			func(s poolStat) float64 { return float64(s.MaxConns()) }),
		family(metricPoolAcquireWaits, "counter", "Acquires that waited for a connection because none was idle.",
			func(s poolStat) float64 { return float64(s.EmptyAcquireCount()) }),
		family(metricPoolWaitSeconds, "counter", "Total time, in seconds, that acquires waited for a connection.",
			func(s poolStat) float64 { return s.EmptyAcquireWaitTime().Seconds() }),
		family(metricPoolCanceled, "counter", "Acquires canceled by their context while they waited for a connection.",
			func(s poolStat) float64 { return float64(s.CanceledAcquireCount()) }),
	}
}
