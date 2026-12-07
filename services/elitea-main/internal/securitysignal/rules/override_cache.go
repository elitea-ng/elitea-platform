package rules

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// OverrideCache is the per-replica copy of the rules table that the
// evaluator reads (Overrides): a signal never reads the table.
//
// Prime reads the table before the server serves and keeps the pool. A copy
// older than the TTL is read again in the background while the signals use
// the held copy, the way the platform configuration sections are cached
// (platformconfig.CachedSection). A save on this replica calls Reload, so
// it applies here at once; the other replicas see it within the TTL.
//
// A failed read keeps the last good copy and logs; before the first good
// read every rule runs with its code defaults.
type OverrideCache struct {
	ttl    time.Duration
	now    func() time.Time
	logger *slog.Logger

	mu         sync.RWMutex
	rows       map[string]StoredOverride
	freshUntil time.Time
	refreshing bool
	pool       Querier
	// started numbers each read at its start; applied is the number of the
	// read whose rows are held. A read that started before the held one
	// (a background read in flight while a save reloaded) is dropped, so
	// it never puts back the rows from before the save.
	started, applied uint64
}

var _ Overrides = (*OverrideCache)(nil)

// DefaultOverrideTTL is how long another replica's save can take to apply
// here: the TTL of the live platform configuration sections.
const DefaultOverrideTTL = 15 * time.Second

// overrideRefreshTimeout bounds one background read.
const overrideRefreshTimeout = 5 * time.Second

// overrideRefreshBackoff is the wait after a failed read.
const overrideRefreshBackoff = 5 * time.Second

// OverrideCacheConfig builds an OverrideCache.
type OverrideCacheConfig struct {
	// TTL defaults to DefaultOverrideTTL.
	TTL    time.Duration
	Now    func() time.Time
	Logger *slog.Logger
}

// NewOverrideCache builds the cache, empty (code defaults) until a read.
func NewOverrideCache(cfg OverrideCacheConfig) *OverrideCache {
	if cfg.TTL <= 0 {
		cfg.TTL = DefaultOverrideTTL
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &OverrideCache{ttl: cfg.TTL, now: cfg.Now, logger: cfg.Logger, rows: map[string]StoredOverride{}}
}

// Prime reads the table once and keeps pool for the refreshes.
func (c *OverrideCache) Prime(ctx context.Context, pool Querier) error {
	c.mu.Lock()
	c.pool = pool
	c.mu.Unlock()
	return c.Reload(ctx)
}

// Reload reads the table now (a save on this replica). On failure the held
// copy stays and is read again at the next signal.
func (c *OverrideCache) Reload(ctx context.Context) error { return c.load(ctx, false) }

// load reads the table; background marks the read refreshInBackground
// started, which alone clears refreshing.
func (c *OverrideCache) load(ctx context.Context, background bool) error {
	c.mu.Lock()
	pool := c.pool
	c.started++
	read := c.started
	c.mu.Unlock()
	if pool == nil {
		return nil
	}
	rows, err := LoadOverrides(ctx, pool)
	c.mu.Lock()
	defer c.mu.Unlock()
	if background {
		c.refreshing = false
	}
	if read < c.applied {
		// A newer read already applied its rows.
		return nil
	}
	if err != nil {
		// Tried again after a short wait, not by every signal.
		c.freshUntil = c.now().Add(overrideRefreshBackoff)
		c.logger.Warn("security signal rule overrides: read failed; the last good copy stays in force", "err", err)
		return err
	}
	c.rows, c.freshUntil, c.applied = rows, c.now().Add(c.ttl), read
	return nil
}

// Set replaces the held copy (tests, and a composition without a pool).
func (c *OverrideCache) Set(rows map[string]StoredOverride) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rows = make(map[string]StoredOverride, len(rows))
	for id, row := range rows {
		c.rows[id] = row
	}
	c.freshUntil = c.now().Add(c.ttl)
}

// RuleOverride implements Overrides from the held copy, starting a
// background read when it is older than the TTL.
func (c *OverrideCache) RuleOverride(ruleID string) (Override, bool) {
	c.mu.RLock()
	row, ok := c.rows[ruleID]
	stale := c.pool != nil && !c.refreshing && !c.now().Before(c.freshUntil)
	c.mu.RUnlock()
	if stale {
		c.refreshInBackground()
	}
	if !ok {
		return Override{}, false
	}
	return row.Override(), true
}

// Stored answers the held row of a rule.
func (c *OverrideCache) Stored(ruleID string) (StoredOverride, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	row, ok := c.rows[ruleID]
	return row, ok
}

func (c *OverrideCache) refreshInBackground() {
	c.mu.Lock()
	if c.refreshing || c.pool == nil {
		c.mu.Unlock()
		return
	}
	c.refreshing = true
	c.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), overrideRefreshTimeout)
		defer cancel()
		_ = c.load(ctx, true)
	}()
}
