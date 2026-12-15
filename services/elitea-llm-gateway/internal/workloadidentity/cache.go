package workloadidentity

import (
	"context"
	"sync"
	"time"
)

// cache.go — exchanged credentials, in memory, per provider credential.
//
// An entry is served until RefreshBefore ahead of its expiry, then exchanged
// again; one exchange runs per key at a time, and the other callers wait for
// it. A failed exchange is NOT cached: the next request tries again. The
// material is held as byte slices and zeroed when an entry is replaced or
// evicted. Go strings cannot be zeroed, so the copies handed to bifrost live
// until the garbage collector frees them; the cache does not add to that.

// RefreshBefore is how long before expiry a cached credential is exchanged
// again. A request that starts with a credential this close to expiry could
// see it expire on the provider's side mid-stream.
const RefreshBefore = 5 * time.Minute

// maxCacheEntries bounds the cache. Entries come from platform credential
// rows, which an operator authors, so the real count is small.
const maxCacheEntries = 256

// material is one exchanged credential: one or more secret parts (an access
// token; or an AWS key id, secret and session token) and its expiry.
type material struct {
	parts  [][]byte
	expiry time.Time
}

func newMaterial(expiry time.Time, parts ...string) *material {
	m := &material{expiry: expiry, parts: make([][]byte, len(parts))}
	for i, p := range parts {
		m.parts[i] = []byte(p)
	}
	return m
}

func (m *material) strings() []string {
	out := make([]string, len(m.parts))
	for i, p := range m.parts {
		out[i] = string(p)
	}
	return out
}

func (m *material) zero() {
	for _, p := range m.parts {
		clear(p)
	}
}

type inflight struct {
	done chan struct{}
	val  []string
	exp  time.Time
	err  error
}

type credentialCache struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]*material
	calls   map[string]*inflight
}

func newCredentialCache(now func() time.Time) *credentialCache {
	return &credentialCache{now: now, entries: map[string]*material{}, calls: map[string]*inflight{}}
}

// get returns the cached parts for key, or runs exchange once for every
// concurrent caller of key and caches its result.
//
// The exchange runs on a context detached from the caller that started it,
// bounded by sharedExchangeTimeout: one caller's disconnect must not fail
// the other callers that wait on the same exchange. Every caller, the first
// one included, still stops waiting when its own context ends.
//
// A refresh that fails while the cached entry has not yet expired serves the
// cached entry: it is the same identity's still-valid credential, not a
// fallback. The next request tries the refresh again.
func (c *credentialCache) get(
	ctx context.Context, key string, exchange func(context.Context) (*material, error),
) ([]string, time.Time, error) {
	c.mu.Lock()
	if m, ok := c.entries[key]; ok && c.now().Before(m.expiry.Add(-RefreshBefore)) {
		out, exp := m.strings(), m.expiry
		c.mu.Unlock()
		return out, exp, nil
	}
	call, running := c.calls[key]
	if !running {
		call = &inflight{done: make(chan struct{})}
		c.calls[key] = call
		go c.run(context.WithoutCancel(ctx), key, call, exchange)
	}
	c.mu.Unlock()
	select {
	case <-call.done:
		return call.val, call.exp, call.err
	case <-ctx.Done():
		return nil, time.Time{}, ctx.Err()
	}
}

// sharedExchangeTimeout bounds one shared exchange: up to two round trips
// (an exchange and a chained AssumeRole or impersonation).
const sharedExchangeTimeout = 2 * exchangeTimeout

func (c *credentialCache) run(
	ctx context.Context, key string, call *inflight, exchange func(context.Context) (*material, error),
) {
	ctx, cancel := context.WithTimeout(ctx, sharedExchangeTimeout)
	defer cancel()
	m, err := exchange(ctx)

	c.mu.Lock()
	delete(c.calls, key)
	switch {
	case err == nil:
		call.val, call.exp = m.strings(), m.expiry
		c.store(key, m)
	default:
		if old, ok := c.entries[key]; ok && c.now().Before(old.expiry) {
			call.val, call.exp = old.strings(), old.expiry
		} else {
			call.err = err
		}
	}
	c.mu.Unlock()
	close(call.done)
}

// store keeps m under key, zeroing the entry it replaces. When the cache is
// full it drops expired entries, then the entry that expires first, so a
// burst of probe keys cannot keep a credential row out. Called with mu held.
func (c *credentialCache) store(key string, m *material) {
	if old, ok := c.entries[key]; ok {
		old.zero()
		delete(c.entries, key)
	}
	if len(c.entries) >= maxCacheEntries {
		now := c.now()
		for k, e := range c.entries {
			if !now.Before(e.expiry) {
				e.zero()
				delete(c.entries, k)
			}
		}
	}
	for len(c.entries) >= maxCacheEntries {
		var first string
		var firstExp time.Time
		for k, e := range c.entries {
			if first == "" || e.expiry.Before(firstExp) {
				first, firstExp = k, e.expiry
			}
		}
		c.entries[first].zero()
		delete(c.entries, first)
	}
	c.entries[key] = m
}
