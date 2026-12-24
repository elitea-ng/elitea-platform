package upgrade

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Watch proves the fence every Bounds.WatchEvery until stop is called or ctx
// ends. A writer that is found, or an extra proof that reads a broken guard
// (ErrGuardBroken), goes to alarm at once and ends the watch. A proof that cannot
// be made (the API of the platform does not answer, the database blinks) is
// tolerated a few times in a row, because a blink must not return a platform; it
// is not tolerated for long, because an unproven fence is an open fence.
func (f *fence) Watch(ctx context.Context, env Env, extra ProofFunc, alarm func(error)) (stop func()) {
	wctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	every := env.Bounds.WatchEvery
	if every <= 0 {
		every = 15 * time.Second
	}
	go func() {
		defer close(done)
		blind := 0
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-wctx.Done():
				return
			case <-t.C:
			}
			err := f.Prove(wctx, env)
			if err != nil {
				var w errWriter
				if errors.As(err, &w) {
					alarm(err)
					return
				}
				if wctx.Err() != nil {
					return
				}
				blind++
				env.Log.WarnContext(wctx, "the fence could not be proven", "in_a_row", blind, "err", err)
				if blind >= f.transientLimit {
					alarm(fmt.Errorf("the fence could not be proven %d times in a row: %w", blind, err))
					return
				}
				continue
			}
			if extra != nil {
				if err := extra(wctx); err != nil {
					if wctx.Err() != nil {
						return
					}
					// A guard that was read and is broken is an alarm at once. A guard
					// that could not be read (the database blinked, a failover) is
					// counted like an API that does not answer: the cause is not a
					// writer, and a return would throw away every hour of work.
					if errors.Is(err, ErrGuardBroken) {
						alarm(err)
						return
					}
					blind++
					env.Log.WarnContext(wctx, "the guard of the databases could not be proven", "in_a_row", blind, "err", err)
					if blind >= f.transientLimit {
						alarm(fmt.Errorf("the guard of the databases could not be proven %d times in a row: %w", blind, err))
						return
					}
					continue
				}
			}
			blind = 0
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
