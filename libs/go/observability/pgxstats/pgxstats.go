// Package pgxstats exports the statistics of a PostgreSQL connection pool
// as observable instruments (ADR-0058 section 11, E8.23): the series of the
// NATS and Postgres connection budget dashboard. The chart's connection
// budget is arithmetic on configured maxima; these series show how close a
// running service is to it.
//
// The families, as the Prometheus export of package observability names
// them:
//
//	db_pool_acquired_connections{pool}     gauge: connections in use
//	db_pool_idle_connections{pool}         gauge: idle connections
//	db_pool_total_connections{pool}        gauge: open connections (acquired, idle and being opened)
//	db_pool_max_connections{pool}          gauge: the pool's configured maximum
//	db_pool_acquire_waits_total{pool}      counter: acquires that waited for a connection
//	db_pool_acquire_wait_seconds_total{pool} counter: total time acquires waited
//	db_pool_canceled_acquires_total{pool}  counter: acquires canceled while they waited
//
// The only label is pool, a fixed role name the service chooses (main,
// runtime_control, scheduler, gateway, ...). No series names the DSN, the
// database role, the database or the host.
//
// The instruments are observable: the callback reads the pool's statistics
// when the reader collects (a scrape), so the request path pays nothing.
//
// The package does not import pgx. A *pgxpool.Stat satisfies Stat, so a
// service passes func() pgxstats.Stat { return pool.Stat() }.
package pgxstats

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// The instrument names. The Prometheus export turns dots into underscores;
// none has a unit, so no suffix is added, and the counters already end in
// _total.
const (
	AcquiredConnections = "db.pool.acquired_connections"
	IdleConnections     = "db.pool.idle_connections"
	TotalConnections    = "db.pool.total_connections"
	MaxConnections      = "db.pool.max_connections"
	AcquireWaits        = "db.pool.acquire_waits_total"
	AcquireWaitSeconds  = "db.pool.acquire_wait_seconds_total"
	CanceledAcquires    = "db.pool.canceled_acquires_total"
)

// Families are the Prometheus family names of the instruments, in the
// order of the package comment.
var Families = []string{
	"db_pool_acquired_connections",
	"db_pool_idle_connections",
	"db_pool_total_connections",
	"db_pool_max_connections",
	"db_pool_acquire_waits_total",
	"db_pool_acquire_wait_seconds_total",
	"db_pool_canceled_acquires_total",
}

// PoolLabel is the one label of every family.
const PoolLabel = "pool"

// meterName is the instrumentation scope of the instruments.
const meterName = "github.com/elitea-ng/elitea-platform/libs/go/observability/pgxstats"

// Stat is the part of *pgxpool.Stat the instruments read.
type Stat interface {
	AcquiredConns() int32
	IdleConns() int32
	TotalConns() int32
	MaxConns() int32
	EmptyAcquireCount() int64
	EmptyAcquireWaitTime() time.Duration
	CanceledAcquireCount() int64
}

// Pool is one named pool.
type Pool struct {
	// Name is the pool label value: a fixed role name, lower case letters,
	// digits and underscores, starting with a letter, at most 48 bytes.
	Name string
	// Stat reads the pool's statistics. A nil result records nothing for
	// the pool on that collection.
	Stat func() Stat
}

var poolName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)

// ValidName reports whether name is a valid pool label value.
func ValidName(name string) bool { return poolName.MatchString(name) }

// Register creates the instruments on mp and observes pools on every
// collection. Unregister the returned registration when the pools close.
// A name that is not ValidName, a repeated name or a nil Stat function
// refuses the whole call, so a label value never comes from anywhere but
// the caller's code.
func Register(mp metric.MeterProvider, pools ...Pool) (metric.Registration, error) {
	if mp == nil {
		return nil, errors.New("pgxstats: the meter provider is required")
	}
	if len(pools) == 0 {
		return nil, errors.New("pgxstats: no pool to register")
	}
	seen := make(map[string]bool, len(pools))
	for _, p := range pools {
		if !ValidName(p.Name) {
			return nil, fmt.Errorf("pgxstats: pool name %q is not a fixed role name", p.Name)
		}
		if seen[p.Name] {
			return nil, fmt.Errorf("pgxstats: pool name %q is registered twice", p.Name)
		}
		if p.Stat == nil {
			return nil, fmt.Errorf("pgxstats: pool %q has no Stat function", p.Name)
		}
		seen[p.Name] = true
	}
	pools = append([]Pool(nil), pools...)

	meter := mp.Meter(meterName)
	acquired, err1 := meter.Int64ObservableGauge(AcquiredConnections,
		metric.WithDescription("Connections of the pool in use."))
	idle, err2 := meter.Int64ObservableGauge(IdleConnections,
		metric.WithDescription("Idle connections of the pool."))
	total, err3 := meter.Int64ObservableGauge(TotalConnections,
		metric.WithDescription("Open connections of the pool: acquired, idle and being opened."))
	maxConns, err4 := meter.Int64ObservableGauge(MaxConnections,
		metric.WithDescription("The configured maximum of connections of the pool."))
	waits, err5 := meter.Int64ObservableCounter(AcquireWaits,
		metric.WithDescription("Acquires that waited for a connection because none was idle."))
	waitSeconds, err6 := meter.Float64ObservableCounter(AcquireWaitSeconds,
		metric.WithDescription("Total time, in seconds, that acquires waited for a connection."))
	canceled, err7 := meter.Int64ObservableCounter(CanceledAcquires,
		metric.WithDescription("Acquires canceled by their context while they waited for a connection."))
	if err := errors.Join(err1, err2, err3, err4, err5, err6, err7); err != nil {
		return nil, fmt.Errorf("pgxstats: create instruments: %w", err)
	}

	return meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		for _, p := range pools {
			stat := p.Stat()
			if stat == nil {
				continue
			}
			set := metric.WithAttributeSet(attribute.NewSet(attribute.String(PoolLabel, p.Name)))
			o.ObserveInt64(acquired, int64(stat.AcquiredConns()), set)
			o.ObserveInt64(idle, int64(stat.IdleConns()), set)
			o.ObserveInt64(total, int64(stat.TotalConns()), set)
			o.ObserveInt64(maxConns, int64(stat.MaxConns()), set)
			o.ObserveInt64(waits, stat.EmptyAcquireCount(), set)
			o.ObserveFloat64(waitSeconds, stat.EmptyAcquireWaitTime().Seconds(), set)
			o.ObserveInt64(canceled, stat.CanceledAcquireCount(), set)
		}
		return nil
	}, acquired, idle, total, maxConns, waits, waitSeconds, canceled)
}
