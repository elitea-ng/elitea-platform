package securitysignal

// The live feed of the ledger (ADR-0058 section 4, story E5.12, issue 2414).
//
// After a signal commits, Main publishes one frame on the core NATS subject
// elitea.events.security.signals (events.SecuritySignalsChannel, the MAIN
// account): the signal id, the project id or null for the platform
// partition, the type and the severity. Ids and enums only, never content.
// Every replica's stream route (internal/api/v2/security, Stream) relays a
// frame to the viewers who may see its project, and the viewer's list then
// reads the signal through the read routes, which check scope again.
//
// # After commit
//
// Ingest runs in the caller's transaction, and there are many callers (the
// request-path buffer, the gateway drain, the admin action hooks, the
// sweepers), each of which commits on its own. The ingester cannot see the
// commit, so it does not publish: it offers the frame of each new row to the
// Feed (Ingester.SetFeed), and the Feed publishes a frame only once its row
// is visible to another connection, which under READ COMMITTED means the
// transaction that wrote it committed. One indexed read per round confirms
// every pending frame (event_id is the ledger's unique key). A frame whose
// row never becomes visible (the transaction rolled back, or a savepoint
// that held it did) is dropped at its deadline and never published.
//
// LISTEN/NOTIFY would also fire at commit, but not through a transaction
// pooler (PgBouncer in transaction mode, which the standalone stack runs),
// so the feed does not depend on it.
//
// # Delivery
//
// Core NATS, at most once: a frame lost to a full queue, a NATS outage or a
// replica stopping only delays the viewer's refresh, which also reads the
// list again when its stream reconnects. Nothing here is evidence: the
// ledger is the authority. What happened to each frame is counted in
// elitea_security_signal_feed_frames_total{outcome} (FeedStats).
//
// # Fairness
//
// A round reads at most feedBatch frames. The frames of a round that are
// still waiting go to the back of the queue, so a long-open transaction's
// frames never hold back the frames behind them.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

// FeedEventType is the one event type the live feed subject carries. The
// stream route drops a frame of any other type on the subject.
const FeedEventType = "security_signal.recorded"

// FeedFrame is one frame of the live feed: ids and enums only.
type FeedFrame struct {
	// SignalID is the signal's event id: the id of the read routes.
	SignalID string `json:"signal_id"`
	// ProjectID is the owning project, nil for the platform partition.
	ProjectID *objectids.ProjectID `json:"project_id"`
	Type      string               `json:"type"`
	Severity  string               `json:"severity"`
}

// FeedDegradedWindow is how long a publish failure keeps the feed reported
// as degraded when no later publish succeeds. A feed with no new signals
// also publishes nothing, so a failure is not forgotten sooner than this: the
// viewer's refresh timer then runs for at most this long after the last
// failure, and the stream's heartbeat repeats the report meanwhile.
const FeedDegradedWindow = 5 * time.Minute

// FeedHealth is what the stream route asks: has this replica's feed failed to
// publish recently, with no success since? The zero value is healthy. It is
// safe for concurrent use; nil reads healthy.
type FeedHealth struct {
	failedAt, okAt atomic.Int64
}

// record notes one publish: err nil is a success.
func (h *FeedHealth) record(err error, now time.Time) {
	if h == nil {
		return
	}
	if err != nil {
		h.failedAt.Store(now.UnixNano())
		return
	}
	h.okAt.Store(now.UnixNano())
}

// PublishFailing reports a publish failure within FeedDegradedWindow with no
// successful publish after it.
func (h *FeedHealth) PublishFailing(now time.Time) bool {
	if h == nil {
		return false
	}
	failed := h.failedAt.Load()
	return failed > 0 && failed > h.okAt.Load() && now.Sub(time.Unix(0, failed)) < FeedDegradedWindow
}

// FeedPublisher publishes one confirmed frame (the live-update bus in
// production).
type FeedPublisher func(ctx context.Context, frame FeedFrame) error

// FeedDB is what CommittedSignals reads.
type FeedDB interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// FeedCommitted answers which of the event ids are stored and visible to a
// new statement (their transaction committed).
type FeedCommitted func(ctx context.Context, eventIDs []string) (map[string]bool, error)

// The Feed's defaults.
const (
	// DefaultFeedInterval is how often pending frames are confirmed.
	DefaultFeedInterval = 250 * time.Millisecond
	// DefaultFeedDeadline is how long a frame waits for its row to commit
	// before it is dropped: longer than any signal-writing transaction
	// should stay open.
	DefaultFeedDeadline = 30 * time.Second
	// DefaultFeedCapacity bounds the frames waiting for their commit; one
	// more is dropped and counted.
	DefaultFeedCapacity = 2048
	// feedBatch is the most frames one confirmation reads.
	feedBatch = 512
)

// FeedConfig builds a Feed.
type FeedConfig struct {
	// Committed confirms commits: CommittedSignals(pool) in production.
	Committed FeedCommitted
	Publish   FeedPublisher
	Logger    *slog.Logger
	// Interval, Deadline and Capacity default to the constants above.
	Interval time.Duration
	Deadline time.Duration
	Capacity int
	// Health, when set, is told of each publish (the stream route reads it to
	// tell its viewers when the feed cannot publish).
	Health *FeedHealth
	// Now is the clock of the deadlines; nil means time.Now.
	Now func() time.Time
}

// Feed confirms that offered rows committed and publishes their frames.
type Feed struct {
	cfg     FeedConfig
	mu      sync.Mutex
	pending []pendingFrame
	// queued holds the signal ids in pending: an id offered again while it
	// waits is not queued twice.
	queued map[string]struct{}
	wake   chan struct{}
	// dropped counts frames dropped for a full queue; expired counts frames
	// whose row never became visible; published counts what reached the bus;
	// failed counts the frames the bus refused.
	dropped, expired, published, failed atomic.Int64
	// warnedAt rate-limits the warnings of a failing commit check or bus
	// (unix nanoseconds of the last one).
	warnedAt atomic.Int64
}

// FeedStats is what happened to the frames offered to a Feed, by outcome.
type FeedStats struct {
	// Published reached the bus; PublishFailed were refused by it (not
	// retried); Dropped did not fit the queue; Expired never became visible
	// before the deadline (a rolled-back write, or a transaction open too
	// long).
	Published, PublishFailed, Dropped, Expired int64
}

// feedWarnEvery is the least time between two warnings of the feed.
const feedWarnEvery = time.Minute

type pendingFrame struct {
	frame FeedFrame
	at    time.Time
}

// ErrFeedIncomplete refuses a Feed without a commit check or a publisher.
var ErrFeedIncomplete = errors.New("security signal feed: a commit check and a publisher are required")

// NewFeed builds the Feed; Run starts it.
func NewFeed(cfg FeedConfig) (*Feed, error) {
	if cfg.Committed == nil || cfg.Publish == nil {
		return nil, ErrFeedIncomplete
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultFeedInterval
	}
	if cfg.Deadline <= 0 {
		cfg.Deadline = DefaultFeedDeadline
	}
	if cfg.Capacity <= 0 {
		cfg.Capacity = DefaultFeedCapacity
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Feed{cfg: cfg, queued: map[string]struct{}{}, wake: make(chan struct{}, 1)}, nil
}

// Offer queues the frames of rows a transaction wrote. It never blocks and
// never fails: a frame that does not fit is dropped and counted, and a frame
// whose signal is already waiting is not queued again.
func (f *Feed) Offer(frames ...FeedFrame) {
	if f == nil || len(frames) == 0 {
		return
	}
	now := f.cfg.Now()
	f.mu.Lock()
	for _, frame := range frames {
		if _, ok := f.queued[frame.SignalID]; ok {
			continue
		}
		if len(f.pending) >= f.cfg.Capacity {
			f.dropped.Add(1)
			continue
		}
		f.queued[frame.SignalID] = struct{}{}
		f.pending = append(f.pending, pendingFrame{frame: frame, at: now})
	}
	f.mu.Unlock()
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// Stats answers what happened to the frames so far (SignalMetrics
// exports it).
func (f *Feed) Stats() FeedStats {
	if f == nil {
		return FeedStats{}
	}
	return FeedStats{
		Published: f.published.Load(), PublishFailed: f.failed.Load(),
		Dropped: f.dropped.Load(), Expired: f.expired.Load(),
	}
}

// warn logs a failure of the commit check or the bus at most once per
// feedWarnEvery; the others go to the debug log.
func (f *Feed) warn(ctx context.Context, msg string, err error) {
	now := f.cfg.Now().UnixNano()
	last := f.warnedAt.Load()
	if now-last >= int64(feedWarnEvery) && f.warnedAt.CompareAndSwap(last, now) {
		f.cfg.Logger.WarnContext(ctx, msg, "err", err)
		return
	}
	f.cfg.Logger.DebugContext(ctx, msg, "err", err)
}

// Run confirms and publishes pending frames until ctx ends.
func (f *Feed) Run(ctx context.Context) {
	ticker := time.NewTicker(f.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-f.wake:
			// A short pause lets the offering transaction commit before the
			// first read; the ticker covers a slower one.
			select {
			case <-ctx.Done():
				return
			case <-time.After(f.cfg.Interval / 5):
			}
		}
		f.Round(ctx)
	}
}

// Round confirms the frames at the front of the queue once: a frame whose
// row is visible is published, one past its deadline is dropped, and the
// others go to the back of the queue to wait.
func (f *Feed) Round(ctx context.Context) {
	f.mu.Lock()
	if len(f.pending) == 0 {
		f.mu.Unlock()
		return
	}
	batch := f.pending[:min(len(f.pending), feedBatch)]
	batch = append([]pendingFrame(nil), batch...)
	f.mu.Unlock()

	ids := make([]string, 0, len(batch))
	for _, p := range batch {
		ids = append(ids, p.frame.SignalID)
	}
	visible, err := f.cfg.Committed(ctx, ids)
	if err != nil {
		// The frames wait for the next round (or their deadline).
		f.warn(ctx, "security signal feed: commit check failed", err)
		visible = nil
	}
	now := f.cfg.Now()
	done := make(map[string]bool, len(batch))
	for _, p := range batch {
		switch {
		case visible[p.frame.SignalID]:
			done[p.frame.SignalID] = true
			err := f.cfg.Publish(ctx, p.frame)
			f.cfg.Health.record(err, now)
			if err != nil {
				// At most once: a frame the bus refused is not retried.
				f.failed.Add(1)
				f.warn(ctx, "security signal feed: publish failed", err)
				continue
			}
			f.published.Add(1)
		case now.Sub(p.at) >= f.cfg.Deadline:
			done[p.frame.SignalID] = true
			f.expired.Add(1)
		}
	}
	// The batch is still the front of the queue (Offer only appends): what
	// waits of it goes behind the frames offered since.
	f.mu.Lock()
	rest := f.pending[len(batch):]
	kept := make([]pendingFrame, 0, len(f.pending))
	kept = append(kept, rest...)
	for _, p := range batch {
		if done[p.frame.SignalID] {
			delete(f.queued, p.frame.SignalID)
			continue
		}
		kept = append(kept, p)
	}
	f.pending = kept
	f.mu.Unlock()
}

// feedCommittedSQL reads which of the event ids are stored and visible. A
// chain.epoch_link row is never offered, and never confirmed.
const feedCommittedSQL = `SELECT event_id::text FROM elitea_runtime.security_signals
 WHERE event_id = ANY($1::uuid[]) AND signal_type <> 'chain.epoch_link'`

// CommittedSignals is the production commit check: one read by the
// ledger's unique event_id key, on a pool connection (never the writer's
// transaction).
func CommittedSignals(db FeedDB) FeedCommitted {
	return func(ctx context.Context, eventIDs []string) (map[string]bool, error) {
		rows, err := db.Query(ctx, feedCommittedSQL, eventIDs)
		if err != nil {
			return nil, fmt.Errorf("read committed signals: %w", err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("read committed signals: %w", err)
		}
		out := make(map[string]bool, len(found))
		for _, id := range found {
			out[id] = true
		}
		return out, nil
	}
}

// feedFrameOf is the frame of a new row: the owning project (nil for the
// platform partition), the type and the stored severity.
func feedFrameOf(p prepared, row Row) FeedFrame {
	frame := FeedFrame{SignalID: row.EventID, Type: p.in.Type, Severity: string(p.severity)}
	if !p.projectID.IsZero() {
		id := p.projectID
		frame.ProjectID = &id
	}
	return frame
}

// newRow reports whether an outcome wrote a new ledger row: not a
// duplicate, not folded into a window, not refused by a row cap.
func newRow(row Row, out Outcome) bool {
	return row.EventID != "" && !out.Duplicate && !out.Coalesced && out.Capped == ""
}

// SetFeed gives ingest the live feed: each new row's frame is offered to it
// (published once the row's transaction commits). Nil, the default, offers
// nothing.
func (i *Ingester) SetFeed(f *Feed) {
	if i != nil {
		i.feed.Store(f)
	}
}

// offerFeed offers the frame of a new row.
func (i *Ingester) offerFeed(p prepared, row Row, out Outcome) {
	if f := i.feed.Load(); f != nil && newRow(row, out) {
		f.Offer(feedFrameOf(p, row))
	}
}
