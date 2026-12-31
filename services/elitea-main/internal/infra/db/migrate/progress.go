package migrate

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"
)

// ProgressEvery is how often a long pass says how far it has come.
const ProgressEvery = time.Minute

// Progress logs "done of total" at a fixed interval while a long pass runs, so a
// person who watches the log of an upgrade of a large installation sees that it
// goes on and how far it is. The line comes on the clock and not at a count: one
// project that takes ten minutes does not make the log silent.
type Progress struct {
	done atomic.Int64
	stop context.CancelFunc
	end  chan struct{}
}

// StartProgress begins to log the message msg, with the attributes attrs, done
// and total, and the time that has passed. A total of zero logs nothing. Stop
// must be called when the pass ends.
func StartProgress(ctx context.Context, log *slog.Logger, msg string, total int, every time.Duration, attrs ...any) *Progress {
	p := &Progress{end: make(chan struct{})}
	if total <= 0 || log == nil {
		close(p.end)
		p.stop = func() {}
		return p
	}
	if every <= 0 {
		every = ProgressEvery
	}
	ctx, p.stop = context.WithCancel(ctx)
	started := time.Now()
	go func() {
		defer close(p.end)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				log.InfoContext(ctx, msg, append(attrs, "done", p.done.Load(), "total", total, "elapsed", time.Since(started).Round(time.Second).String())...)
			}
		}
	}()
	return p
}

// Add counts n more units as done. It is safe to call from many goroutines.
func (p *Progress) Add(n int) { p.done.Add(int64(n)) }

// Stop ends the logging and waits for the last line to be written.
func (p *Progress) Stop() {
	p.stop()
	<-p.end
}
