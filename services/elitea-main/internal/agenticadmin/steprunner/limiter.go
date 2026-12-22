package steprunner

import (
	"sync"
	"time"
)

// maxLimiterKeys bounds the memory of the limiter. A person and client pair
// that finds the table full and nothing to expire is refused: the limiter
// fails closed.
const maxLimiterKeys = 50_000

// ReadLimiter counts the read calls of each person and client in memory, in
// one sliding window. It is per replica: the real ceiling of a deployment is
// the limit times the replicas (ADR-0064 decision 5, "Rate limits").
type ReadLimiter struct {
	mu      sync.Mutex
	window  time.Duration
	now     func() time.Time
	calls   map[limiterKey][]time.Time
	lastGC  time.Time
	maxKeys int
}

type limiterKey struct {
	person int64
	client string
}

// NewReadLimiter counts over window (an hour in production). now is the clock;
// nil is time.Now.
func NewReadLimiter(window time.Duration, now func() time.Time) *ReadLimiter {
	if now == nil {
		now = time.Now
	}
	return &ReadLimiter{window: window, now: now, calls: map[limiterKey][]time.Time{}, maxKeys: maxLimiterKeys}
}

// Allow counts one call of the person through the client, or says when the
// next call is admitted. A limit of zero or less admits nothing.
func (l *ReadLimiter) Allow(person int64, client string, limit int) (retryAfter time.Duration, ok bool) {
	if l == nil || limit <= 0 {
		return l.windowOrZero(), false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.collect(now)
	key := limiterKey{person, client}
	recent := l.calls[key]
	// Drop what left the window; the slice is in time order.
	start := 0
	for start < len(recent) && !recent[start].After(now.Add(-l.window)) {
		start++
	}
	recent = recent[start:]
	if len(recent) >= limit {
		l.calls[key] = recent
		// The call that is limit calls back leaves the window first.
		return max(recent[len(recent)-limit].Add(l.window).Sub(now), time.Second), false
	}
	if _, known := l.calls[key]; !known && len(l.calls) >= l.maxKeys {
		return l.window, false
	}
	l.calls[key] = append(recent, now)
	return 0, true
}

func (l *ReadLimiter) windowOrZero() time.Duration {
	if l == nil {
		return 0
	}
	return l.window
}

// collect forgets the keys whose calls all left the window, at most once per
// tenth of a window.
func (l *ReadLimiter) collect(now time.Time) {
	if now.Sub(l.lastGC) < l.window/10 {
		return
	}
	l.lastGC = now
	for key, times := range l.calls {
		if len(times) == 0 || !times[len(times)-1].After(now.Add(-l.window)) {
			delete(l.calls, key)
		}
	}
}
