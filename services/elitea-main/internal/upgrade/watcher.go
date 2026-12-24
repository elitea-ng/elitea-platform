package upgrade

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Watch proves the fence every Bounds.WatchEvery until stop is called or ctx
// ends. A writer that is found, or a proof that the extra function fails, goes
// to alarm at once and ends the watch. A proof that cannot be made (the API of
// the platform does not answer) is tolerated a few times in a row, because a
// blink must not return a platform; it is not tolerated for long, because an
// unproven fence is an open fence.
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
			blind = 0
			if extra != nil {
				if err := extra(wctx); err != nil {
					if wctx.Err() != nil {
						return
					}
					alarm(err)
					return
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
