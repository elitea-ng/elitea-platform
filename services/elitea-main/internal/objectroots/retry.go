package objectroots

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"time"
)

// The bounds of a call to a root. With the defaults a call that always fails
// takes at most 3 x 5 s plus two waits of under 1 s.
const (
	DefaultAttemptTimeout = 5 * time.Second
	DefaultAttempts       = 3
	DefaultBaseBackoff    = 150 * time.Millisecond
	DefaultMaxBackoff     = time.Second
	// MaxRetryAfter is the longest pause a root can ask for that we wait for.
	// A root that asks for more is left alone: the call ends as not reachable.
	MaxRetryAfter = 3 * time.Second
	// DefaultDownAfter and DefaultDownFor: after this many calls in a row that
	// ended as not reachable, calls fail at once for this long, so an outage
	// does not hold a goroutine (and the lock of a project) for the whole
	// retry bound at every read.
	DefaultDownAfter = 2
	DefaultDownFor   = 10 * time.Second
)

// Policy bounds the retries of one call. A zero value takes the defaults.
type Policy struct {
	// Attempts is the number of tries, the first one included.
	Attempts int
	// AttemptTimeout bounds one try.
	AttemptTimeout time.Duration
	BaseBackoff    time.Duration
	MaxBackoff     time.Duration
	// Sleep waits between two tries; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
	// Breaker, when set, fails calls at once for a short time after repeated
	// calls that ended as not reachable. One Breaker belongs to one root.
	Breaker *Breaker
}

// Breaker is the short "down" state of a root. It is safe for concurrent use.
type Breaker struct {
	// After is the number of calls in a row that ended as not reachable.
	After int
	// For is how long calls fail at once.
	For time.Duration
	// Now is the clock; tests replace it.
	Now func() time.Time

	mu        sync.Mutex
	failures  int
	downUntil time.Time
}

// NewBreaker returns a Breaker with the defaults.
func NewBreaker() *Breaker { return &Breaker{After: DefaultDownAfter, For: DefaultDownFor} }

func (b *Breaker) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// down reports whether calls fail at once. The first call after the pause is
// let through, as a probe: if it fails the pause starts again.
func (b *Breaker) down() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.now().Before(b.downUntil)
}

// record notes how a call ended. An answer of any kind, a refusal included,
// shows that the root is there; only "not reachable" counts.
func (b *Breaker) record(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err == nil || !errors.Is(err, ErrUnreachable) {
		b.failures = 0
		return
	}
	b.failures++
	if b.failures >= b.After {
		b.downUntil = b.now().Add(b.For)
	}
}

// ErrDown is the failure of a call that was not tried because the root is in
// the short "down" state. It is a case of ErrUnreachable.
var ErrDown = NewError(ErrUnreachable, "root", "call", "the root is marked down for a short time after repeated failures", 0, "")

func (p Policy) withDefaults() Policy {
	if p.Attempts <= 0 {
		p.Attempts = DefaultAttempts
	}
	if p.AttemptTimeout <= 0 {
		p.AttemptTimeout = DefaultAttemptTimeout
	}
	if p.BaseBackoff <= 0 {
		p.BaseBackoff = DefaultBaseBackoff
	}
	if p.MaxBackoff <= 0 {
		p.MaxBackoff = DefaultMaxBackoff
	}
	if p.Sleep == nil {
		p.Sleep = sleep
	}
	return p
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Retry runs op until it succeeds, fails with anything but ErrUnreachable, the
// tries are used up or ctx ends. Each try gets its own timeout. A refusal is
// returned at once: asking again gives the same answer.
func Retry(ctx context.Context, p Policy, op func(ctx context.Context) error) error {
	p = p.withDefaults()
	if p.Breaker != nil && p.Breaker.down() {
		return ErrDown
	}
	err := retry(ctx, p, op)
	if p.Breaker != nil && ctx.Err() == nil {
		p.Breaker.record(err)
	}
	return err
}

func retry(ctx context.Context, p Policy, op func(ctx context.Context) error) error {
	var err error
	notUnderstood := 0
	for attempt := 1; ; attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, p.AttemptTimeout)
		err = op(attemptCtx)
		cancel()
		if err == nil || !errors.Is(err, ErrUnreachable) || attempt >= p.Attempts || ctx.Err() != nil {
			return err
		}
		if errors.Is(err, ErrNotUnderstood) {
			// A proxy page is not going to turn into an answer: once more, then report it.
			if notUnderstood++; notUnderstood >= 2 {
				return err
			}
		}
		wait := p.BaseBackoff << (attempt - 1)
		if wait > p.MaxBackoff || wait <= 0 {
			wait = p.MaxBackoff
		}
		// Full jitter, so replicas that failed together do not return together.
		wait = time.Duration(rand.Int64N(int64(wait)) + 1) // #nosec G404 -- jitter, not a secret.
		var failure *Error
		if errors.As(err, &failure) && failure.RetryAfter > 0 {
			if failure.RetryAfter > MaxRetryAfter {
				return err
			}
			wait = max(wait, failure.RetryAfter)
		}
		if sleepErr := p.Sleep(ctx, wait); sleepErr != nil {
			return err
		}
	}
}
