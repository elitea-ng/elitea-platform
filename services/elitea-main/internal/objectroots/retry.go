package objectroots

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"
)

// The bounds of a call to a root. With the defaults a call that always fails
// takes at most 3 x 5 s plus two waits of under 1 s.
const (
	DefaultAttemptTimeout = 5 * time.Second
	DefaultAttempts       = 3
	DefaultBaseBackoff    = 150 * time.Millisecond
	DefaultMaxBackoff     = time.Second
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
}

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
	var err error
	for attempt := 1; ; attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, p.AttemptTimeout)
		err = op(attemptCtx)
		cancel()
		if err == nil || !errors.Is(err, ErrUnreachable) || attempt >= p.Attempts || ctx.Err() != nil {
			return err
		}
		wait := p.BaseBackoff << (attempt - 1)
		if wait > p.MaxBackoff || wait <= 0 {
			wait = p.MaxBackoff
		}
		// Full jitter, so replicas that failed together do not return together.
		wait = time.Duration(rand.Int64N(int64(wait)) + 1) // #nosec G404 -- jitter, not a secret.
		if sleepErr := p.Sleep(ctx, wait); sleepErr != nil {
			return err
		}
	}
}
