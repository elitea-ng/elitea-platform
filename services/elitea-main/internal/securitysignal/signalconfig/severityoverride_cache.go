package signalconfig

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// ProjectOverrideLoader reads every row of the project override store
// (ListSecuritySignalProjectOverridesVia).
type ProjectOverrideLoader func(ctx context.Context, query platformconfig.QueryFunc) ([]ProjectSeverityOverride, error)

// SeverityOverrideCache is the per-replica copy of the platform's and every
// project's severity overrides that ingest applies (securitysignal
// .SeverityOverrides). A signal reads its severity from memory.
//
// Reads: Prime reads the set at start-up and keeps the pool. With the pool,
// a set older than the TTL is read again in the background, never in a
// signal's transaction, and the signals meanwhile use the held set. Without
// a pool (an operator command), the first signal that finds the set stale
// reads it on its own transaction, under a savepoint, at most once per TTL.
//
// Invalidate (a save on this replica) makes the held set outdated: the next
// signal waits for a read that starts after the save, so the save applies
// at once here. Other replicas see it within the TTL, as for the other live
// sections (CachedSection).
//
// A failed read keeps the last good set, logs and counts it, and is not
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

	mu  sync.Mutex
	set *SeverityOverrideSet
	// setGeneration is the generation the held set was read under; the set
	// is current while it equals generation.
	setGeneration uint64
	generation    uint64
	freshUntil    time.Time
	retryAt       time.Time
	refreshing    bool
	// background reads the set off any signal's transaction: the pool
	// Prime was given.
	background runner
}

var (
	_ securitysignal.SeverityOverrides       = (*SeverityOverrideCache)(nil)
	_ securitysignal.CachedSeverityOverrides = (*SeverityOverrideCache)(nil)
	_ securitysignal.SectionSettings         = (*SeverityOverrideCache)(nil)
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
		cfg.TTL = platformconfig.DefaultSectionTTL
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
type runner func(ctx context.Context, fn func(platformconfig.QueryFunc) error) error

func poolRunner(pool *pgxpool.Pool) runner {
	return func(ctx context.Context, fn func(platformconfig.QueryFunc) error) error {
		return fn(func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
			return pool.Query(ctx, sql, args...)
		})
	}
}

func txRunner(tx pgx.Tx) runner {
	return func(ctx context.Context, fn func(platformconfig.QueryFunc) error) error {
		return pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
			return fn(func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
				return sp.Query(ctx, sql, args...)
			})
		})
	}
}

// Prime reads the set once, before the server serves, and keeps pool for
// the background refreshes. Its error is the first read's; a later signal
// tries again.
func (c *SeverityOverrideCache) Prime(ctx context.Context, pool *pgxpool.Pool) error {
	if pool == nil {
		return fmt.Errorf("severity overrides: no database pool")
	}
	c.mu.Lock()
	c.background = poolRunner(pool)
	generation, background := c.generation, c.background
	c.mu.Unlock()
	_, err := c.refresh(ctx, background, generation)
	return err
}

// Invalidate makes the held set outdated: a save on this replica.
func (c *SeverityOverrideCache) Invalidate() {
	c.mu.Lock()
	c.generation++
	c.freshUntil, c.retryAt = time.Time{}, time.Time{}
	c.mu.Unlock()
}

// SeverityOverride is securitysignal.SeverityOverrides: the effective
// severity of one event, and whether it differs from the registry value.
func (c *SeverityOverrideCache) SeverityOverride(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, signalType string, disposition securitysignal.Disposition, value string) (securitysignal.Severity, bool, error) {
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
// answer from the held set while it is current and fresh, while another
// read refreshes it, or (with a pool) while a background read starts; hit
// false sends the signal to SeverityOverride.
func (c *SeverityOverrideCache) CachedSeverityOverride(projectID objectids.ProjectID, signalType string, disposition securitysignal.Disposition, value string) (securitysignal.Severity, bool, bool) {
	c.mu.Lock()
	set, usable := c.servableLocked()
	c.mu.Unlock()
	if !usable {
		return "", false, false
	}
	return answer(set, projectID, signalType, disposition, value)
}

func answer(set *SeverityOverrideSet, projectID objectids.ProjectID, signalType string, disposition securitysignal.Disposition, value string) (securitysignal.Severity, bool, bool) {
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

// servableLocked answers the held set when a signal may use it without a
// read of its own, starting a background refresh when one is due.
func (c *SeverityOverrideCache) servableLocked() (*SeverityOverrideSet, bool) {
	now := c.now()
	switch {
	case c.set == nil:
		return nil, false
	case c.setGeneration != c.generation:
		// Outdated by a save: served only while a read after it fails.
		return c.set, now.Before(c.retryAt)
	case now.Before(c.freshUntil), c.refreshing, now.Before(c.retryAt):
		return c.set, true
	case c.background != nil:
		c.refreshing = true
		generation, background := c.generation, c.background
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), overrideRefreshTimeout)
			defer cancel()
			_, _ = c.refresh(ctx, background, generation)
		}()
		return c.set, true
	}
	return nil, false
}

// overrideRefreshTimeout bounds one background read.
const overrideRefreshTimeout = 5 * time.Second

// get answers the set for a signal: from memory when servableLocked allows,
// else read now, through the pool when Prime gave one, otherwise through
// run (the signal's transaction).
func (c *SeverityOverrideCache) get(ctx context.Context, run runner) (*SeverityOverrideSet, error) {
	c.mu.Lock()
	if set, ok := c.servableLocked(); ok {
		c.mu.Unlock()
		return set, nil
	}
	if c.background != nil {
		run = c.background
	}
	if run == nil {
		set := c.set
		c.mu.Unlock()
		if set != nil {
			return set, nil
		}
		return nil, fmt.Errorf("severity overrides: not read yet")
	}
	if c.set != nil && c.setGeneration == c.generation {
		// One stale read at a time; the others use the held set.
		c.refreshing = true
	}
	generation := c.generation
	c.mu.Unlock()
	return c.refresh(ctx, run, generation)
}

// refresh reads the set under generation and records the outcome. A read
// that started before a later one stored its set never replaces it.
func (c *SeverityOverrideCache) refresh(ctx context.Context, run runner, generation uint64) (*SeverityOverrideSet, error) {
	set, err := c.load(ctx, run)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refreshing = false
	now := c.now()
	if err != nil {
		kept := c.set != nil
		c.countFailure(ctx, kept)
		c.retryAt = now.Add(overrideRefreshBackoff)
		if kept {
			c.logger.Warn("security signal severity overrides: read failed; the last good set stays in force", "err", err)
			return c.set, nil
		}
		c.logger.Warn("security signal severity overrides: first read failed", "err", err)
		return nil, err
	}
	if c.set == nil || generation >= c.setGeneration {
		c.set, c.setGeneration = set, generation
	}
	if generation == c.generation {
		c.freshUntil, c.retryAt = now.Add(c.ttl), time.Time{}
	}
	return c.set, nil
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
	var values platformconfig.Values
	err := run(ctx, func(query platformconfig.QueryFunc) error {
		var err error
		values, err = platformconfig.LoadVia(ctx, query, SectionSecuritySignals)
		return err
	})
	if err != nil && !platformconfig.UndefinedTable(err) {
		return nil, fmt.Errorf("severity overrides: read the platform section: %w", err)
	}
	var projects []ProjectSeverityOverride
	if c.projects != nil {
		err = run(ctx, func(query platformconfig.QueryFunc) error {
			var err error
			projects, err = c.projects(ctx, query)
			return err
		})
		if err != nil && !platformconfig.UndefinedTable(err) {
			return nil, fmt.Errorf("severity overrides: read the project store: %w", err)
		}
	}
	settings := SecuritySignalSettingsFromValues(values)
	set := NewSeverityOverrideSet(c.registry, settings.SeverityOverrides, projects)
	set.recording = RecordingSettingsOf(c.registry, settings)
	return set, nil
}

// RecordingSettings is securitysignal.SectionSettings: the categories
// switched off and the coalescing window of the held set, read with its
// severity overrides. held false before the first read.
func (c *SeverityOverrideCache) RecordingSettings() (securitysignal.RecordingSettings, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.set == nil {
		return securitysignal.RecordingSettings{}, false
	}
	return c.set.recording, true
}

// RecordingSettingsOf is what ingest applies of a read section: the
// switchable categories the section does not enable, and its window. A
// section never saved enables every category.
func RecordingSettingsOf(_ *securitysignal.Registry, s SecuritySignalSettings) securitysignal.RecordingSettings {
	var off []string
	for _, c := range securitysignal.SwitchableCategories {
		if c != requiredSignalCategory && !slices.Contains(s.EnabledCategories, c) {
			off = append(off, c)
		}
	}
	return securitysignal.RecordingSettings{DisabledCategories: off, Window: s.CoalescingWindow}
}
