package steprunner

import (
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The limiter's bounds. A key holds at most the limit's worth of call times
// (an int64 each), so 10,000 keys at the ceiling of 2,400 reads are about
// 190 MB, and at the default of 600 about 48 MB. A pair that finds the table
// full collects the expired keys first, and is refused only when none expired:
// the limiter fails closed.
const (
	maxLimiterKeys = 10_000
	// noticeEvery is how often a client over its limit raises its signals.
	noticeEvery = time.Minute
)

// ReadLimiter counts the read calls of each person and client in memory, in
// one sliding window. It is per replica: the real ceiling of a deployment is
// the limit times the replicas (ADR-0064 decision 5, "Rate limits").
type ReadLimiter struct {
	mu      sync.Mutex
	window  time.Duration
	now     func() time.Time
	calls   map[limiterKey][]int64
	noticed map[limiterKey]time.Time
	lastGC  time.Time
	maxKeys int
}

type limiterKey struct {
	person objectids.UserID
	client string
}

// NewReadLimiter counts over window (an hour in production). now is the clock;
// nil is time.Now.
func NewReadLimiter(window time.Duration, now func() time.Time) *ReadLimiter {
	if now == nil {
		now = time.Now
	}
	return &ReadLimiter{
		window: window, now: now, calls: map[limiterKey][]int64{}, noticed: map[limiterKey]time.Time{},
		maxKeys: maxLimiterKeys,
	}
}

// Allow counts one call of the person through the client, or says when the
// next call is admitted. A limit of zero or less admits nothing.
func (l *ReadLimiter) Allow(person objectids.UserID, client string, limit int) (retryAfter time.Duration, ok bool) {
	if l == nil || limit <= 0 {
		return l.windowOrZero(), false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.collect(now, false)
	key := limiterKey{person, client}
	cutoff := now.Add(-l.window).UnixNano()
	recent := l.calls[key]
	// Drop what left the window; the slice is in time order.
	start := 0
	for start < len(recent) && recent[start] <= cutoff {
		start++
	}
	recent = recent[start:]
	if len(recent) >= limit {
		l.calls[key] = recent
		// The call that is `limit` calls back leaves the window first.
		leaves := time.Unix(0, recent[len(recent)-limit]).Add(l.window)
		return max(leaves.Sub(now), time.Second), false
	}
	if _, known := l.calls[key]; !known && len(l.calls) >= l.maxKeys {
		if l.collect(now, true); len(l.calls) >= l.maxKeys {
			return l.window, false
		}
	}
	l.calls[key] = append(recent, now.UnixNano())
	return 0, true
}

// NoticeDue reports whether a client over its limit may raise its security
// signals now: once per minute per person and client, so a looping agent
// cannot flood the signal ledger. Every refused call still answers, and still
// leaves its audit row.
func (l *ReadLimiter) NoticeDue(person objectids.UserID, client string) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	key := limiterKey{person, client}
	if last, ok := l.noticed[key]; ok && now.Sub(last) < noticeEvery {
		return false
	}
	l.noticed[key] = now
	return true
}

func (l *ReadLimiter) windowOrZero() time.Duration {
	if l == nil {
		return 0
	}
	return l.window
}

// collect forgets the keys whose calls all left the window, at most once per
// tenth of a window unless forced.
func (l *ReadLimiter) collect(now time.Time, force bool) {
	if !force && now.Sub(l.lastGC) < l.window/10 {
		return
	}
	l.lastGC = now
	cutoff := now.Add(-l.window).UnixNano()
	for key, times := range l.calls {
		if len(times) == 0 || times[len(times)-1] <= cutoff {
			delete(l.calls, key)
		}
	}
	for key, at := range l.noticed {
		if now.Sub(at) >= noticeEvery {
			delete(l.noticed, key)
		}
	}
}
