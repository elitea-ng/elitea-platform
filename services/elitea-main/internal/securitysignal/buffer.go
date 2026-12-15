package securitysignal

// The request-path buffer (ADR-0058 decision 4, "The request path of Main",
// story E0.6a, issue #2330).
//
// A refused request must never become a synchronous database write, and a
// request must never wait for a signal. A producer on Main's request path
// hands its signal to Buffer.Offer, which never blocks, never allocates
// beyond a fixed amount and never touches the database: the signal is put on
// a bounded in-process queue, or dropped and counted when the queue is full.
// One background goroutine (Buffer.Run, started by the composition root)
// drains the queue through Ingester.IngestBatch, one transaction per batch.
// Off the request path a producer calls Ingest directly in its own
// transaction; only the request path uses the buffer.
//
// Two budgets. The queue is two queues: one for signals before
// authentication and one for signals of an authenticated caller. The caller
// says which (an explicit parameter, never guessed), so a flood of
// unauthenticated refusals can fill its own budget and never the one that
// carries an authenticated access.cross_tenant. The drain takes the
// authenticated queue first, so such a flood never delays a detection
// either, and the two budgets never share a batch, so a batch of
// pre-authentication signals whose transaction fails never takes an
// authenticated signal with it. A Budget value other than the two is
// treated as pre-authentication.
//
// Owner decisions (2026-12-04, reversible):
//   - budgets: authenticated 4096 entries, pre-authentication 1024, lower
//     bound 64 each (a smaller option is raised to it). Constructor options
//     only; the chart keys are E0.10b's (#2635), no environment variable is
//     read here;
//   - a full budget drops the NEW entry (reason buffer_full_authed or
//     buffer_full_preauth); an accepted entry is never evicted;
//   - the drain wakes on an offer or every 250 ms and takes up to 256
//     entries per transaction;
//   - a batch whose transaction fails is dropped and counted per entry
//     (ingest_error), never retried: a retry would let a database that is
//     down keep the buffer full and drop the newer signals instead. A single
//     entry ingest refuses is counted by ingest (result rejected) and is not
//     counted again here;
//   - on shutdown the buffer stops accepting (reason closed) and drains what
//     it accepted within a deadline (5 s in Main). At the deadline the
//     entries still queued are counted with reason shutdown_deadline and
//     the batch being written is cancelled, so its transaction ends and
//     returns its connection before the pool closes; that batch is counted
//     (shutdown_deadline) only if its write then fails, so a batch that
//     commits is never reported lost.
//
// The loss bound: the buffer lives in the memory of one replica. A replica
// killed without a shutdown (an out-of-memory kill) loses what it held, at
// most the two budgets (5 120 entries with the defaults) plus one batch in
// flight. That loss is not counted, because the process that would count it
// is gone; the pod restart is the visible trace. Each replica has its own
// buffer and its own counter, which Prometheus sums.
//
// No entry's content, user id or client address is ever logged or used as a
// metric label: logs and labels carry counts and bounded reasons only.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Budget names the queue a request-path signal goes to: the caller decides.
type Budget uint8

// resolved is the queue of b: any value other than BudgetAuthenticated is
// pre-authentication, the budget a caller of unknown standing belongs to.
func (b Budget) resolved() Budget {
	if b == BudgetAuthenticated {
		return BudgetAuthenticated
	}
	return BudgetPreAuth
}

// The two budgets.
const (
	// BudgetPreAuth is for a signal raised before the caller was
	// authenticated (a refused credential, a failed sign-in).
	BudgetPreAuth Budget = iota
	// BudgetAuthenticated is for a signal of an authenticated caller.
	BudgetAuthenticated
)

// Buffer defaults and bounds (owner decisions of 2026-12-04).
const (
	DefaultAuthenticatedBudget = 4096
	DefaultPreAuthBudget       = 1024
	MinBufferBudget            = 64
	DefaultBufferBatch         = 256
	DefaultBufferInterval      = 250 * time.Millisecond
	MinBufferInterval          = 10 * time.Millisecond
	// DefaultBufferShutdown is the deadline Main gives the final drain.
	DefaultBufferShutdown = 5 * time.Second
)

// Reasons of the dropped counter (elitea_security_signals_dropped_total).
const (
	DropBufferFullPreAuth = "buffer_full_preauth"
	DropBufferFullAuthed  = "buffer_full_authed"
	DropIngestError       = "ingest_error"
	DropClosed            = "closed"
	DropShutdownDeadline  = "shutdown_deadline"
)

// metricDropped counts the signals lost before the ledger: a full buffer
// budget, a failed drain or derive transaction, an offer after shutdown and
// what a shutdown deadline left; the label reason is one of the Drop*
// constants. The Prometheus exporter writes it as
// elitea_security_signal_buffer_dropped_total (ADR-0058 E8.7). The alerted
// series is the hand-written elitea_security_signals_dropped_total
// (metrics_export.go, E0.11a #2338); this instrument was named
// elitea.security_signals.dropped until its first export and was renamed so
// the two never share a family name in one scrape.
const metricDropped = "elitea.security_signal.buffer_dropped"

// InstrumentDropped is metricDropped, for tests outside the package that
// read the counter through their own meter (a literal there went stale when
// the instrument was renamed).
const InstrumentDropped = metricDropped

// droppedCounter is the dropped counter with its label sets prepared, so
// counting allocates nothing.
type droppedCounter struct {
	counter metric.Int64Counter
	options map[string][]metric.AddOption
}

func newDroppedCounter(meter metric.Meter) droppedCounter {
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	counter, err := meter.Int64Counter(metricDropped,
		metric.WithDescription("Security signals lost before the ledger, by reason (buffer_full_preauth, buffer_full_authed, ingest_error, closed, shutdown_deadline)."))
	if err != nil {
		// Counting is evidence, never a reason to refuse a signal.
		return droppedCounter{}
	}
	options := map[string][]metric.AddOption{}
	for _, reason := range []string{DropBufferFullPreAuth, DropBufferFullAuthed, DropIngestError, DropClosed, DropShutdownDeadline} {
		options[reason] = []metric.AddOption{metric.WithAttributeSet(attribute.NewSet(attribute.String("reason", reason)))}
	}
	return droppedCounter{counter: counter, options: options}
}

func (c droppedCounter) add(n int64, reason string) {
	if c.counter == nil || n <= 0 {
		return
	}
	// A background context: a count is never cancelled with its request.
	c.counter.Add(context.Background(), n, c.options[reason]...)
}

// BatchIngester stores a batch of signals in a transaction:
// Ingester.IngestBatch.
type BatchIngester interface {
	IngestBatch(ctx context.Context, tx pgx.Tx, inputs []Input) ([]BatchResult, error)
}

// BufferConfig builds a Buffer.
type BufferConfig struct {
	Ingester BatchIngester
	DB       TxBeginner
	// AuthenticatedBudget and PreAuthBudget are the entries each queue
	// holds; 0 means the default, a value below MinBufferBudget is raised to
	// it.
	AuthenticatedBudget int
	PreAuthBudget       int
	// Batch is the most entries one transaction takes; 0 means the default.
	Batch int
	// Interval is how often the drain looks without an offer waking it; 0
	// means the default, a smaller value than MinBufferInterval is raised.
	Interval time.Duration
	// Ticker is the clock seam: it returns a ticker channel and its stop
	// function. nil means time.NewTicker. Tests set it.
	Ticker func(time.Duration) (<-chan time.Time, func())
	// Now is the clock of the lag gauge; nil means time.Now. Tests set it.
	Now func() time.Time
	// Metrics receive the drops and the buffer's lag report; nil means the
	// ingester's (Ingester.Metrics), else none.
	Metrics *SignalMetrics
	// PreAuthAggregation sizes the aggregation table in front of the
	// pre-authentication budget (preauth.go); the zero value is the
	// defaults.
	PreAuthAggregation PreAuthAggregation
	Meter              metric.Meter
	Logger             *slog.Logger
}

// Buffer is the bounded request-path queue with two budgets.
type Buffer struct {
	ingester BatchIngester
	db       TxBeginner
	queues   [2]chan bufferEntry
	batch    int
	interval time.Duration
	ticker   func(time.Duration) (<-chan time.Time, func())
	dropped  droppedCounter
	signals  *SignalMetrics
	now      func() time.Time
	logger   *slog.Logger

	// pending is, per budget, the enqueue time (unix nanoseconds) of the
	// oldest entry not yet taken, or a slightly older bound; 0 when the
	// queue is empty. inflight is the oldest entry of the batch being
	// written. They make the lag gauge (lag).
	pending  [2]atomic.Int64
	inflight atomic.Int64

	// wake has room for one pending wake-up: an offer never waits on it.
	wake chan struct{}
	// closing refuses new offers; offering counts the offers past that
	// check, which Shutdown waits out before its last drain.
	closing  atomic.Bool
	offering atomic.Int64
	// abort ends the transaction of the batch being written when Shutdown
	// reaches its deadline.
	abort       context.Context
	abortWrites context.CancelFunc
	// stop ends Run's loop; done is closed when Run returned.
	stop     chan struct{}
	stopOnce sync.Once
	done     chan struct{}
	started  atomic.Bool

	// mu guards abandoned: whether Shutdown reached its deadline and counted
	// the queued entries.
	mu        sync.Mutex
	abandoned bool

	// candidates suppresses repeated cross-tenant candidates
	// (cross_tenant_signals.go).
	candidates *candidateRepeats
	// preauth aggregates the pre-authentication offers per reason and
	// client key per second before they take a budget entry (preauth.go).
	preauth *preAuthTable
}

// ErrBufferConfig reports a Buffer built without an ingester or a database.
var ErrBufferConfig = errors.New("security signal buffer needs an ingester and a database")

// NewBuffer builds the buffer; Run drains it.
func NewBuffer(cfg BufferConfig) (*Buffer, error) {
	if cfg.Ingester == nil || cfg.DB == nil {
		return nil, ErrBufferConfig
	}
	budget := func(v, def int) int {
		if v == 0 {
			return def
		}
		return max(v, MinBufferBudget)
	}
	if cfg.Batch <= 0 {
		cfg.Batch = DefaultBufferBatch
	}
	if cfg.Interval == 0 {
		cfg.Interval = DefaultBufferInterval
	}
	cfg.Interval = max(cfg.Interval, MinBufferInterval)
	if cfg.Ticker == nil {
		cfg.Ticker = func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTicker(d)
			return t.C, t.Stop
		}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Metrics == nil {
		if src, ok := cfg.Ingester.(interface{ Metrics() *SignalMetrics }); ok {
			cfg.Metrics = src.Metrics()
		}
	}
	b := &Buffer{
		signals: cfg.Metrics, now: cfg.Now,
		ingester: cfg.Ingester, db: cfg.DB, batch: cfg.Batch, interval: cfg.Interval,
		ticker: cfg.Ticker, dropped: newDroppedCounter(cfg.Meter), logger: cfg.Logger,
		wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}),
		candidates: newCandidateRepeats(),
		preauth:    newPreAuthTable(cfg.PreAuthAggregation, cfg.Meter, cfg.Metrics),
	}
	b.abort, b.abortWrites = context.WithCancel(context.Background())
	b.queues[BudgetPreAuth] = make(chan bufferEntry, budget(cfg.PreAuthBudget, DefaultPreAuthBudget))
	b.queues[BudgetAuthenticated] = make(chan bufferEntry, budget(cfg.AuthenticatedBudget, DefaultAuthenticatedBudget))
	b.signals.SetLagSource(LagSourceBuffer, b.lag)
	return b, nil
}

// bufferEntry is a queued signal and when it was accepted (unix
// nanoseconds).
type bufferEntry struct {
	in Input
	at int64
}

// countDropped counts n entries lost for reason, on both counters.
func (b *Buffer) countDropped(n int64, reason string) {
	b.dropped.add(n, reason)
	b.signals.AddDropped(reason, n)
}

// lag is the buffer's report for the lag gauge: the age of the oldest entry
// accepted and not yet ingested (queued or in the batch being written).
func (b *Buffer) lag(now time.Time) time.Duration {
	for budget, q := range b.queues {
		// An entry queued while a take reset its mark: mark it now, so the
		// gauge counts from here instead of reading 0 until the next take.
		if len(q) > 0 && b.pending[budget].Load() == 0 {
			b.pending[budget].CompareAndSwap(0, now.UnixNano())
		}
	}
	var oldest int64
	for _, at := range []int64{b.pending[0].Load(), b.pending[1].Load(), b.inflight.Load()} {
		if at != 0 && (oldest == 0 || at < oldest) {
			oldest = at
		}
	}
	if oldest == 0 {
		return 0
	}
	return now.Sub(time.Unix(0, oldest))
}

// Capacity is the entries a budget holds.
func (b *Buffer) Capacity(budget Budget) int { return cap(b.queues[budget.resolved()]) }

// Len is the entries a budget holds now.
func (b *Buffer) Len(budget Budget) int { return len(b.queues[budget.resolved()]) }

// Offer puts one signal on the budget's queue and reports whether it was
// accepted. It never blocks and never fails the caller: a full budget, or a
// buffer that is shutting down, drops the signal and counts it. The entry is
// checked by ingest when it is drained, not here.
//
// A pre-authentication signal the aggregation table takes is accepted into
// the table, so Offer reports true for it: it reaches the budget as part of
// an entry when its second is handed over, and a full budget then drops
// the entry and counts every signal it stands for (buffer_full_preauth).
// The answer is not a promise the signal is queued.
func (b *Buffer) Offer(budget Budget, in Input) bool {
	b.offering.Add(1)
	defer b.offering.Add(-1)
	if b.closing.Load() {
		b.countDropped(1, DropClosed)
		return false
	}
	if !b.candidates.admit(in) {
		// A repeat of a cross-tenant candidate within the window: its rows
		// would be folded, and its check was made already. Not a loss.
		return true
	}
	budget = budget.resolved()
	if budget == BudgetPreAuth {
		// The row caps apply to it at ingest (rowcap.go).
		in.preAuth = true
		if b.preauth != nil && aggregatable(in) {
			// Into the aggregation table; the entries of an earlier second
			// take their budget entries now (preauth.go).
			b.enqueue(BudgetPreAuth, b.preauth.add(in, b.now()))
			return true
		}
	}
	accepted := b.put(budget, in)
	b.wakeDrain()
	return accepted
}

// put sends one entry to its budget's queue, or drops it and counts every
// signal it stands for when the budget is full.
func (b *Buffer) put(budget Budget, in Input) bool {
	q := b.queues[budget]
	at := b.now().UnixNano()
	// Marked before the send: a mark after it could outlive an entry the
	// drain already took and leave the gauge growing over an empty queue.
	b.pending[budget].CompareAndSwap(0, at)
	select {
	case q <- bufferEntry{in: in, at: at}:
		return true
	default:
		if budget == BudgetAuthenticated {
			b.countDropped(weight(in), DropBufferFullAuthed)
		} else {
			b.countDropped(weight(in), DropBufferFullPreAuth)
		}
		return false
	}
}

// enqueue sends aggregation entries to a budget and wakes the drain.
func (b *Buffer) enqueue(budget Budget, entries []Input) {
	if len(entries) == 0 {
		return
	}
	for _, in := range entries {
		b.put(budget, in)
	}
	b.wakeDrain()
}

func (b *Buffer) wakeDrain() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// flushAggregation hands the aggregation entries of the seconds before now
// to the pre-authentication budget; all of them when final (shutdown).
func (b *Buffer) flushAggregation(final bool) {
	var due []Input
	if final {
		due = b.preauth.takeAll()
	} else {
		due = b.preauth.takeDue(b.now())
	}
	b.enqueue(BudgetPreAuth, due)
}

// Run drains the buffer until Shutdown is called, then drains what was
// accepted and returns. ctx is the context of the drain transactions; when
// it ends, Run stops as if Shutdown were called. It is called once.
func (b *Buffer) Run(ctx context.Context) {
	if !b.started.CompareAndSwap(false, true) {
		return
	}
	defer close(b.done)
	tick, stopTicker := b.ticker(b.interval)
	defer stopTicker()
	for {
		select {
		case <-ctx.Done():
			b.beginClose()
			b.waitOffers()
			b.flushAggregation(true)
			b.drain(context.WithoutCancel(ctx))
			return
		case <-b.stop:
			b.waitOffers()
			b.flushAggregation(true)
			b.drain(ctx)
			return
		case <-b.wake:
		case <-tick:
			b.flushAggregation(false)
		}
		b.drain(ctx)
	}
}

// Shutdown stops accepting offers, lets Run drain what was accepted and
// waits for it until ctx ends. Entries still held at that point (including
// a batch whose transaction has not returned) are counted with the reason
// shutdown_deadline, the batch being written is cancelled (and counted by
// the writer if it then fails), and ctx's error is returned. A later call
// counts nothing again. When Run never started,
// Shutdown runs the final drain itself (and a later Run returns at once).
func (b *Buffer) Shutdown(ctx context.Context) error {
	b.beginClose()
	b.stopOnce.Do(func() { close(b.stop) })
	if b.started.CompareAndSwap(false, true) {
		go func() {
			defer close(b.done)
			b.waitOffers()
			b.flushAggregation(true)
			b.drain(context.WithoutCancel(ctx))
		}()
	}
	select {
	case <-b.done:
		return nil
	case <-ctx.Done():
	}
	b.mu.Lock()
	b.abandoned = true
	b.mu.Unlock()
	// The batch being written ends now: its transaction is cancelled and
	// returns its connection, and the writer counts it if it failed.
	b.abortWrites()
	// Run may still be draining: take what is left so no entry is counted
	// twice (a taken entry is either written by Run or counted here). Each
	// entry counts the signals it stands for, the aggregation table's too.
	left := weightOf(b.preauth.takeAll())
	for _, q := range b.queues {
	empty:
		for {
			select {
			case e := <-q:
				left += weight(e.in)
			default:
				break empty
			}
		}
	}
	b.pending[0].Store(0)
	b.pending[1].Store(0)
	b.countDropped(left, DropShutdownDeadline)
	b.logger.Warn("security signal buffer shut down before its drain finished", "queued_lost", left)
	return fmt.Errorf("security signal buffer: shutdown: %w", ctx.Err())
}

func (b *Buffer) beginClose() { b.closing.Store(true) }

func (b *Buffer) isAbandoned() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.abandoned
}

// waitOffers waits for the offers that passed the closing check before it
// was set, so the last drain sees every accepted entry. An offer never
// blocks, so the wait is a few scheduler turns at most.
func (b *Buffer) waitOffers() {
	for b.offering.Load() > 0 {
		time.Sleep(50 * time.Microsecond)
	}
}

// drain writes batches until both queues are empty.
func (b *Buffer) drain(ctx context.Context) {
	batch := make([]Input, 0, b.batch)
	for {
		batch = b.take(batch[:0])
		if len(batch) == 0 {
			return
		}
		b.flush(ctx, batch)
		b.inflight.Store(0)
	}
}

// take fills batch from the authenticated queue, or, when that is empty,
// from the pre-authentication queue: the two never share a batch.
//
// It also moves the lag marks: inflight is the earliest acceptance time of
// the batch (cleared by drain after the write); a queue found empty is unmarked (and marked again with the
// current time if an offer raced in), and a queue left non-empty is marked
// with the last entry taken, an upper bound of its head's age.
func (b *Buffer) take(batch []Input) []Input {
	var oldest, last int64
	for _, budget := range []Budget{BudgetAuthenticated, BudgetPreAuth} {
		q := b.queues[budget]
		emptied := false
		for len(batch) < b.batch {
			select {
			case e := <-q:
				batch = append(batch, e.in)
				if oldest == 0 || e.at < oldest {
					oldest = e.at
					// Published before the queue's mark is reset, so the
					// gauge never reads an empty gap while entries wait.
					b.inflight.Store(oldest)
				}
				last = e.at
				continue
			default:
				emptied = true
			}
			break
		}
		if emptied {
			b.pending[budget].Store(0)
			if len(q) > 0 {
				b.pending[budget].CompareAndSwap(0, b.now().UnixNano())
			}
		} else if last != 0 {
			b.pending[budget].Store(last)
		}
		if len(batch) > 0 {
			return batch
		}
	}
	return batch
}

// flush writes one batch in one transaction. A failed transaction drops the
// batch and counts every entry (ingest_error, or shutdown_deadline when
// Shutdown cancelled it); single refusals are counted by ingest, which
// fails a batch only on a database error (IngestBatch).
func (b *Buffer) flush(ctx context.Context, batch []Input) {
	if b.isAbandoned() {
		// Taken after Shutdown counted the queues: counted here.
		b.countDropped(weightOf(batch), DropShutdownDeadline)
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(b.abort, cancel)
	defer stop()
	// Cross-tenant candidates are checked here, off the request path
	// (cross_tenant_signals.go): a refused candidate is not a loss; one whose
	// check could not run is counted with the ingest errors.
	defer clear(batch)
	batch, unchecked := resolveCrossTenant(ctx, b.db, batch)
	if unchecked > 0 && b.isAbandoned() {
		b.countDropped(int64(unchecked), DropShutdownDeadline)
	} else if unchecked > 0 {
		b.countDropped(int64(unchecked), DropIngestError)
		b.logger.Warn("security signal cross-tenant checks failed; candidates dropped", "signals", unchecked)
	}
	if len(batch) == 0 {
		return
	}
	// The counts of a batch whose transaction fails are dropped: its
	// entries are counted lost (ingest_error) instead.
	ictx, counts := WithDeferredCounts(ctx, b.signals)
	err := pgx.BeginFunc(ctx, b.db, func(tx pgx.Tx) error {
		_, err := b.ingester.IngestBatch(ictx, tx, batch)
		return err
	})
	if err != nil {
		counts.Discard()
	} else {
		counts.Commit()
	}
	switch {
	case err != nil && b.isAbandoned():
		b.countDropped(weightOf(batch), DropShutdownDeadline)
		clear(batch)
		return
	case err != nil:
		b.countDropped(weightOf(batch), DropIngestError)
		// The count and the error only: never an entry's content.
		b.logger.Warn("security signal batch dropped", "signals", len(batch), "error", err)
	}
	clear(batch)
}
