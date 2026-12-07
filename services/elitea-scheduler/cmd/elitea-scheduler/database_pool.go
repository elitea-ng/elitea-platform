package main

import (
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/pgxstats"
)

// databaseMaxConnsEnv sizes the scheduler's PostgreSQL pool, under the name
// elitea-main reads for its own primary pool. Unset keeps the pgx default,
// max(4, numCPU), which depends on the node the pod lands on; the chart sets
// it, so the release's connection use is computable.
const databaseMaxConnsEnv = "ELITEA_DATABASE_MAX_CONNS"

var errDatabaseMaxConns = errors.New(databaseMaxConnsEnv + " must be a canonical integer between 1 and 64")

// databasePoolConfig parses dsn and applies databaseMaxConnsEnv.
func databasePoolConfig(dsn string, lookup func(string) (string, bool)) (*pgxpool.Config, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse the database pool configuration: %w", err)
	}
	raw, set := lookup(databaseMaxConnsEnv)
	if !set || raw == "" {
		return config, nil
	}
	parsed, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || strconv.FormatInt(parsed, 10) != raw || parsed < 1 || parsed > 64 {
		return nil, errDatabaseMaxConns
	}
	config.MaxConns = int32(parsed)
	return config, nil
}

// schedulerPoolName is the pool label of the scheduler's pool (ADR-0058
// E8.23).
const schedulerPoolName = "scheduler"

// registerPoolMetrics exports the pool's statistics (the db_pool_* families
// of package pgxstats) on the provider's meter, which the health port's
// /metrics serves. It returns the function that stops the export. A failure
// is logged and exports nothing: the pool still serves.
func registerPoolMetrics(metrics *observability.Provider, pool *pgxpool.Pool) func() {
	mp := metrics.MeterProvider()
	if mp == nil || pool == nil {
		return func() {}
	}
	reg, err := pgxstats.Register(mp, pgxstats.Pool{Name: schedulerPoolName, Stat: func() pgxstats.Stat { return pool.Stat() }})
	if err != nil {
		slog.Warn("database pool statistics are not exported", "pool", schedulerPoolName, "err", err)
		return func() {}
	}
	return func() { _ = reg.Unregister() }
}
