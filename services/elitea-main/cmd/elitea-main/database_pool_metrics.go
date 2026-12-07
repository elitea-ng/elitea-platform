package main

import (
	"log/slog"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/libs/go/observability/pgxstats"
)

// mainPoolName is the pool label of Main's main pool (ADR-0058 E8.23).
const mainPoolName = "main"

// runtimePoolName is the pool label of a runtime pool: "runtime_" and the
// pool's role, hyphens as underscores ("runtime_sse_replay"). The roles are
// constants of this package, so the label is a closed set.
func runtimePoolName(role string) string {
	return "runtime_" + strings.ReplaceAll(role, "-", "_")
}

// registerMainPoolMetrics exports the main pool's statistics on the
// process-wide meter provider newMainObservability installed. main() calls
// it once, right after the pool opens.
func registerMainPoolMetrics(pool *pgxpool.Pool) func() {
	return registerPoolMetrics(otel.GetMeterProvider(), mainPoolName, pool)
}

// poolRegistrations holds the live registration of each pool name, so one
// name is observed by one callback only: a pool that is opened again under
// the same name (a runtime pool rebuilt after a failure) replaces the
// earlier export instead of adding a second series source.
var poolRegistrations = struct {
	sync.Mutex
	byName map[string]*poolRegistration
}{byName: map[string]*poolRegistration{}}

type poolRegistration struct {
	reg interface{ Unregister() error }
}

// registerPoolMetrics exports the statistics of pool under name on mp: the
// db_pool_* families of package pgxstats, on Main's metrics listener. It
// returns the function that stops the export (call it when the pool
// closes). Registering a name again stops the earlier export of that name
// first. A failure is logged and exports nothing: the pool still serves.
func registerPoolMetrics(mp metric.MeterProvider, name string, pool *pgxpool.Pool) func() {
	if mp == nil || pool == nil {
		return func() {}
	}
	poolRegistrations.Lock()
	defer poolRegistrations.Unlock()
	if old, ok := poolRegistrations.byName[name]; ok {
		_ = old.reg.Unregister()
		delete(poolRegistrations.byName, name)
	}
	reg, err := pgxstats.Register(mp, pgxstats.Pool{Name: name, Stat: func() pgxstats.Stat { return pool.Stat() }})
	if err != nil {
		slog.Warn("database pool statistics are not exported", "pool", name, "err", err)
		return func() {}
	}
	current := &poolRegistration{reg: reg}
	poolRegistrations.byName[name] = current
	return func() {
		poolRegistrations.Lock()
		defer poolRegistrations.Unlock()
		// Only the export this call made: a later registration of the
		// same name replaced it and stays.
		if poolRegistrations.byName[name] == current {
			_ = current.reg.Unregister()
			delete(poolRegistrations.byName, name)
		}
	}
}

// withPoolMetrics exports the statistics of a runtime pool and stops the
// export before the pool closes.
func withPoolMetrics(mp metric.MeterProvider, role string, resource runtimePoolResource) runtimePoolResource {
	if resource.pool == nil || resource.close == nil {
		return resource
	}
	stop := registerPoolMetrics(mp, runtimePoolName(role), resource.pool)
	closePool := resource.close
	resource.close = func() {
		stop()
		closePool()
	}
	return resource
}
