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
// list again when its stream reconnects and on a timer. Nothing here is
// evidence: the ledger is the authority.

import (
	"context"
	"errors"
	"fmt"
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
	ProjectID *int64 `json:"project_id"`
	Type      string `json:"type"`
	Severity  string `json:"severity"`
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
	// Now is the clock of the deadlines; nil means time.Now.
	Now func() time.Time
}

// Feed confirms that offered rows committed and publishes their frames.
type Feed struct {
	cfg     FeedConfig
	mu      sync.Mutex
	pending []pendingFrame
	wake    chan struct{}
	// dropped counts frames dropped for a full queue; expired counts frames
	// whose row never became visible; published counts what reached the bus.
	dropped, expired, published atomic.Int64
}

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
	return &Feed{cfg: cfg, wake: make(chan struct{}, 1)}, nil
}

// Offer queues the frames of rows a transaction wrote. It never blocks and
// never fails: a frame that does not fit is dropped and counted.
func (f *Feed) Offer(frames ...FeedFrame) {
	if f == nil || len(frames) == 0 {
		return
	}
	now := f.cfg.Now()
	f.mu.Lock()
	for _, frame := range frames {
		if len(f.pending) >= f.cfg.Capacity {
			f.dropped.Add(1)
			continue
		}
		f.pending = append(f.pending, pendingFrame{frame: frame, at: now})
	}
	f.mu.Unlock()
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// Stats answers how many frames were published, dropped for a full queue,
// and expired without a commit.
func (f *Feed) Stats() (published, dropped, expired int64) {
	return f.published.Load(), f.dropped.Load(), f.expired.Load()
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

// Round confirms the pending frames once: a frame whose row is visible is
// published, one past its deadline is dropped, the others wait.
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
		f.cfg.Logger.DebugContext(ctx, "security signal feed: commit check failed", "err", err)
		visible = nil
	}
	now := f.cfg.Now()
	done := make(map[string]bool, len(batch))
	for _, p := range batch {
		switch {
		case visible[p.frame.SignalID]:
			done[p.frame.SignalID] = true
			if err := f.cfg.Publish(ctx, p.frame); err != nil {
				// At most once: a frame the bus refused is not retried.
				f.cfg.Logger.DebugContext(ctx, "security signal feed: publish failed", "err", err)
				continue
			}
			f.published.Add(1)
		case now.Sub(p.at) >= f.cfg.Deadline:
			done[p.frame.SignalID] = true
			f.expired.Add(1)
		}
	}
	f.mu.Lock()
	kept := f.pending[:0]
	for i, p := range f.pending {
		if i < len(batch) && done[p.frame.SignalID] {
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
	if p.projectID > 0 {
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
