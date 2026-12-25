package upgrade

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrWaitBound is the cause of a wait that ran out of time. The platform has not
// changed except for the fence, so the run returns.
var ErrWaitBound = errors.New("upgrade: a wait ran out of time")

// Waiter polls a check until it holds, and keeps to a bound. Drainer parts use
// it, so the waits of B1 and B3 have one rule and one test.
type Waiter struct {
	// Clock is the time of the run. The bound and the quiet time count on it.
	Clock Clock
	// Every is the pause between two checks. 0 means 5 s.
	Every time.Duration
	// Sleep waits d, or returns the error of ctx. nil means a real timer. A test
	// sets one that moves its clock.
	Sleep func(ctx context.Context, d time.Duration) error
}

const defaultWaitEvery = 5 * time.Second

func (w Waiter) sleep(ctx context.Context, d time.Duration) error {
	if w.Sleep != nil {
		return w.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Until runs check until it says ok for quiet in a row (quiet 0: once is
// enough), and returns nil. check returns ok, a short note for the log (what is
// still left), and an error. An error from check ends the wait at once: it is
// not "not yet". When bound has passed, Until returns ErrWaitBound with the last
// note. A context that ends returns its cause.
func (w Waiter) Until(ctx context.Context, what string, bound, quiet time.Duration,
	check func(ctx context.Context) (ok bool, note string, err error)) error {
	every := w.Every
	if every <= 0 {
		every = defaultWaitEvery
	}
	start := w.Clock.Now()
	var okSince time.Time
	last := "no check finished"
	for {
		if err := ctx.Err(); err != nil {
			return context.Cause(ctx)
		}
		ok, note, err := check(ctx)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		now := w.Clock.Now()
		switch {
		case ok && okSince.IsZero():
			okSince = now
		case !ok:
			okSince, last = time.Time{}, note
		}
		if ok && now.Sub(okSince) >= quiet {
			return nil
		}
		left := bound - now.Sub(start)
		if left <= 0 {
			if ok {
				last = fmt.Sprintf("clean for %s, %s needed", now.Sub(okSince).Round(time.Second), quiet)
			}
			return fmt.Errorf("%w: %s: bound %s: %s", ErrWaitBound, what, bound, last)
		}
		if err := w.sleep(ctx, min(every, left)); err != nil {
			return context.Cause(ctx)
		}
	}
}
