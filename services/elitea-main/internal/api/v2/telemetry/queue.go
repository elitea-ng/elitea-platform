package telemetry

import (
	"context"
	"sync"
)

// sinkQueue is the bounded queue and the one goroutine behind each sink
// (ADR-0058 E9.1c): Accept never waits on the collector or the database.
//
// offer holds the read lock while it checks and sends, and run takes the
// write lock to stop accepting, so once run has stopped no report can enter
// the queue unseen: every report is handled, or dropped and counted.
type sinkQueue struct {
	mu            sync.RWMutex
	stopped       bool
	queue         chan Received
	done          chan struct{}
	stats         *sinkStats
	fullReason    string
	stoppedReason string
}

func newSinkQueue(size int, stats *sinkStats, fullReason, stoppedReason string) *sinkQueue {
	return &sinkQueue{
		queue: make(chan Received, size), done: make(chan struct{}),
		stats: stats, fullReason: fullReason, stoppedReason: stoppedReason,
	}
}

// offer queues a report without waiting; a full or stopped queue drops it
// and counts it.
func (q *sinkQueue) offer(ctx context.Context, received Received) {
	q.mu.RLock()
	defer q.mu.RUnlock()
	if q.stopped {
		q.stats.drop(ctx, q.stoppedReason, 1)
		return
	}
	select {
	case q.queue <- received:
	default:
		q.stats.drop(ctx, q.fullReason, 1)
	}
}

// run hands handle batches of up to batch reports until ctx ends. It then
// stops accepting, hands handle everything still queued, calls finish and
// closes done.
func (q *sinkQueue) run(ctx context.Context, batch int, handle func([]Received), finish func()) {
	defer close(q.done)
	for {
		select {
		case <-ctx.Done():
			q.mu.Lock()
			q.stopped = true
			q.mu.Unlock()
			for rest := q.take(nil, batch); len(rest) > 0; rest = q.take(nil, batch) {
				handle(rest)
			}
			if finish != nil {
				finish()
			}
			return
		case received := <-q.queue:
			handle(q.take([]Received{received}, batch))
		}
	}
}

// take adds queued reports to batch, without waiting, up to limit reports.
func (q *sinkQueue) take(batch []Received, limit int) []Received {
	for len(batch) < limit {
		select {
		case received := <-q.queue:
			batch = append(batch, received)
		default:
			return batch
		}
	}
	return batch
}
