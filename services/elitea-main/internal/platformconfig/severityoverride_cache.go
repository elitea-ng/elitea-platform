package platformconfig

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// ProjectOverrideLoader reads every row of the project override store
// (repos.ListSecuritySignalProjectOverridesVia).
type ProjectOverrideLoader func(ctx context.Context, query QueryFunc) ([]ProjectSeverityOverride, error)

// SeverityOverrideCache is the per-replica copy of the platform's and every
// project's severity overrides that ingest applies (securitysignal
// .SeverityOverrides). No signal reads the database for its severity: the
// set is read at most once per TTL, on the transaction of the signal that
// finds it stale (or by Prime at start-up). A save of the section on this
// replica drops it at once (Invalidate); other replicas see a save within
// the TTL, as for the other live sections (CachedSection).
//
// A failed refresh keeps the last good set, logs and counts it, and is not
// tried again for overrideRefreshBackoff. Only when no set was ever read
// does a signal get ErrSeverityOverridesUnavailable, which ingest refuses
// with a counted reason rather than silently using registry severities.
type SeverityOverrideCache struct {
	registry *securitysignal.Registry
	projects ProjectOverrideLoader
	ttl      time.Duration
	now      func() time.Time
	logger   *slog.Logger
	failures metric.Int64Counter

	mu         sync.Mutex
	set        *SeverityOverrideSet
	freshUntil time.Time
	refreshing bool
	generation uint64
}

var (
	_ securitysignal.SeverityOverrides       = (*SeverityOverrideCache)(nil)
	_ securitysignal.CachedSeverityOverrides = (*SeverityOverrideCache)(nil)
)

// overrideRefreshBackoff is the wait after a failed refresh while a good
// set is held.
const overrideRefreshBackoff = 5 * time.Second

// metricOverrideLoadFailures counts failed reads of the override set. The
// Prometheus exporter writes it as
// elitea_security_signal_severity_overrides_load_failures_total. The label
// held is "true" when a last good set was kept, "false" before the first.
const metricOverrideLoadFailures = "elitea.security_signal.severity_overrides.load_failures"

// SeverityOverrideCacheConfig builds a SeverityOverrideCache.
type SeverityOverrideCacheConfig struct {
	// Registry defaults to securitysignal.Builtin().
	Registry *securitysignal.Registry
	// Projects reads the project store; nil means no project overrides.
	Projects ProjectOverrideLoader
	// TTL defaults to DefaultSectionTTL.
	TTL    time.Duration
	Now    func() time.Time
	Logger *slog.Logger
	Meter  metric.Meter
}

// NewSeverityOverrideCache builds the cache, empty until the first read.
func NewSeverityOverrideCache(cfg SeverityOverrideCacheConfig) *SeverityOverrideCache {
	if cfg.Registry == nil {
		cfg.Registry = securitysignal.Builtin()
	}
	if cfg.TTL <= 0 {
		cfg.TTL = DefaultSectionTTL
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Meter == nil {
		cfg.Meter = otel.Meter("elitea-main")
	}
	c := &SeverityOverrideCache{
		registry: cfg.Registry, projects: cfg.Projects, ttl: cfg.TTL, now: cfg.Now, logger: cfg.Logger,
	}
	if counter, err := cfg.Meter.Int64Counter(metricOverrideLoadFailures,
		metric.WithDescription("Failed reads of the security signal severity overrides, by whether a last good set was kept.")); err == nil {
		c.failures = counter
	}
	return c
}

// runner runs fn on one query executor, each call under its own savepoint
// when it is a transaction's, so a failed read leaves that transaction
// usable.
type runner func(ctx context.Context, fn func(QueryFunc) error) error

func poolRunner(pool *pgxpool.Pool) runner {
	return func(ctx context.Context, fn func(QueryFunc) error) error {
		return fn(func(ctx context.Context, sql string, args ...any) (Rows, error) {
			return pool.Query(ctx, sql, args...)
		})
	}
}

func txRunner(tx pgx.Tx) runner {
	return func(ctx context.Context, fn func(QueryFunc) error) error {
		return pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
			return fn(func(ctx context.Context, sql string, args ...any) (Rows, error) {
				return sp.Query(ctx, sql, args...)
			})
		})
	}
}

// Prime reads the set once, before the server serves. Its error is the
// first read's; a later signal tries again on its own transaction.
func (c *SeverityOverrideCache) Prime(ctx context.Context, pool *pgxpool.Pool) error {
	if pool == nil {
		return fmt.Errorf("severity overrides: no database pool")
	}
	_, err := c.get(ctx, poolRunner(pool))
	return err
}

// Invalidate makes the next signal read the set again: a save on this
// replica.
func (c *SeverityOverrideCache) Invalidate() {
	c.mu.Lock()
	c.freshUntil = time.Time{}
	c.generation++
	c.mu.Unlock()
}

// SeverityOverride is securitysignal.SeverityOverrides: the effective
// severity of one event, and whether it differs from the registry value.
func (c *SeverityOverrideCache) SeverityOverride(ctx context.Context, tx pgx.Tx, projectID int64, signalType string, disposition securitysignal.Disposition, value string) (securitysignal.Severity, bool, error) {
	var run runner
	if tx != nil {
		run = txRunner(tx)
	}
	set, err := c.get(ctx, run)
	if err != nil {
		return "", false, fmt.Errorf("%w: %w", securitysignal.ErrSeverityOverridesUnavailable, err)
	}
	sev, ok, _ := answer(set, projectID, signalType, disposition, value)
	return sev, ok, nil
}

// CachedSeverityOverride is securitysignal.CachedSeverityOverrides: the
// answer from the held set while it is fresh (or another signal refreshes
// it), with no statement; hit false sends the signal to SeverityOverride.
func (c *SeverityOverrideCache) CachedSeverityOverride(projectID int64, signalType string, disposition securitysignal.Disposition, value string) (securitysignal.Severity, bool, bool) {
	c.mu.Lock()
	set := c.set
	usable := set != nil && (c.now().Before(c.freshUntil) || c.refreshing)
	c.mu.Unlock()
	if !usable {
		return "", false, false
	}
	return answer(set, projectID, signalType, disposition, value)
}

func answer(set *SeverityOverrideSet, projectID int64, signalType string, disposition securitysignal.Disposition, value string) (securitysignal.Severity, bool, bool) {
	def, _, err := set.PlatformSeverity(signalType, disposition, value)
	if err != nil {
		// Ingest refuses the type, disposition or value itself.
		return "", false, true
	}
	effective, err := set.EffectiveSeverity(signalType, disposition, value, projectID)
	if err != nil {
		return "", false, true
	}
	return effective, effective != def, true
}

// get answers the cached set, reading it through run when it is stale. One
// refresh runs at a time while a set is held; callers meanwhile get the held
// set.
func (c *SeverityOverrideCache) get(ctx context.Context, run runner) (*SeverityOverrideSet, error) {
	c.mu.Lock()
	held := c.set
	switch {
	case held != nil && c.now().Before(c.freshUntil):
		c.mu.Unlock()
		return held, nil
	case held != nil && (c.refreshing || run == nil):
		c.mu.Unlock()
		return held, nil
	case run == nil:
		c.mu.Unlock()
		return nil, fmt.Errorf("severity overrides: not read yet")
	}
	if held != nil {
		c.refreshing = true
	}
	generation := c.generation
	c.mu.Unlock()

	set, err := c.load(ctx, run)

	c.mu.Lock()
	defer c.mu.Unlock()
	if held != nil {
		c.refreshing = false
	}
	if err != nil {
		kept := c.set != nil
		c.countFailure(ctx, kept)
		if kept {
			c.logger.Warn("security signal severity overrides: refresh failed; the last good set stays in force", "err", err)
			c.freshUntil = c.now().Add(overrideRefreshBackoff)
			return c.set, nil
		}
		c.logger.Warn("security signal severity overrides: first read failed", "err", err)
		return nil, err
	}
	c.set = set
	if generation == c.generation {
		c.freshUntil = c.now().Add(c.ttl)
	}
	return set, nil
}

func (c *SeverityOverrideCache) countFailure(ctx context.Context, kept bool) {
	if c.failures == nil {
		return
	}
	held := "false"
	if kept {
		held = "true"
	}
	c.failures.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(attribute.String("held", held)))
}

// load reads the platform section and the project store. A table that does
// not exist yet (a database without the migration) reads as empty.
func (c *SeverityOverrideCache) load(ctx context.Context, run runner) (*SeverityOverrideSet, error) {
	var values Values
	err := run(ctx, func(query QueryFunc) error {
		var err error
		values, err = LoadVia(ctx, query, SectionSecuritySignals)
		return err
	})
	if err != nil && !UndefinedTable(err) {
		return nil, fmt.Errorf("severity overrides: read the platform section: %w", err)
	}
	var projects []ProjectSeverityOverride
	if c.projects != nil {
		err = run(ctx, func(query QueryFunc) error {
			var err error
			projects, err = c.projects(ctx, query)
			return err
		})
		if err != nil && !UndefinedTable(err) {
			return nil, fmt.Errorf("severity overrides: read the project store: %w", err)
		}
	}
	return NewSeverityOverrideSet(c.registry, SecuritySignalSettingsFromValues(values).SeverityOverrides, projects), nil
}
