package securitysignal

// The drain of the gateway's security signal stream (ADR-0058 section 4,
// story E1.8, issue #2349).
//
// Main pulls GATEWAY_SECURITY_SIGNALS through the durable pull consumer
// security-signal-ingest (bound through MAIN's service imports, attach.go),
// verifies each message's signature before it reads the body
// (signature.go), decodes it (gateway_wire.go), refuses a signed event time
// older than the stream's max_age plus the skew (a replay) or ahead of
// Main's clock, and ingests the batch in one transaction (IngestBatch). A
// message is acknowledged only after that transaction commits.
//
// What happens to a message (owner decisions 2026-12-04):
//   - its own fault, terminated (Term) and counted by reason, so it can
//     never stall the stream: a refused signature (unsigned, malformed,
//     unknown_key, bad_signature), a body that does not decode, an expired
//     or future event time, a permanent ingest refusal (an ErrRejected
//     reason: type, disposition, attribute, detector, entry, severity). No
//     dead-letter stream: Main may not create one in GATEWAY, and the
//     counters are the record. A log line carries the event id and the
//     reason, never a header value of a refused signature, never the body.
//   - a transient failure (the database, an ingest error that is not a
//     refusal), nak'd with a delay of 5 s doubling per delivery to 60 s, the
//     scheduler's budget write-back backoff; the consumer's MaxDeliver is
//     -1, so only the stream's max_age bounds it. Never dropped.
//   - a fault on Main's side that every message would meet (Main holds no
//     gateway public key, no deployment HMAC key, or the severity overrides
//     were never read): the drain PAUSES. It fetches nothing and checks again
//     every PauseInterval; the signals wait in the stream, nothing is lost
//     and nothing is counted twice. One log line per change. A message that
//     meets such a fault inside a batch (the key went away between the check
//     and the ingest) is nak'd, not terminated.
//
// Ingest is idempotent on the event id, so a redelivery, a restart and two
// replicas pulling the same consumer are safe; there is no in-memory dedup.
// One drain holds at most one database connection at a time.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// DrainMessage is the part of a JetStream message the drain uses;
// jetstream.Msg satisfies it, tests inject fakes.
type DrainMessage interface {
	Subject() string
	Headers() nats.Header
	Data() []byte
	Ack() error
	NakWithDelay(delay time.Duration) error
	InProgress() error
	Term() error
	Metadata() (*jetstream.MsgMetadata, error)
}

// DrainFetcher pulls the next batch. An empty batch with a nil error means
// the stream was idle.
type DrainFetcher interface {
	Fetch(ctx context.Context) ([]DrainMessage, error)
}

// drainFetchCloser is a DrainFetcher that holds messages between fetches
// (a subscription that prefetches); Close hands them back. Drain.Run
// closes it when it pauses and when it returns.
type drainFetchCloser interface {
	Close()
}

func (d *Drain) closeFetch() {
	if c, ok := d.fetch.(drainFetchCloser); ok {
		c.Close()
	}
}

// The redelivery backoff of a transient failure (owner decision
// 2026-12-04, the scheduler's budget write-back values).
const (
	drainRedeliverBaseDelay = 5 * time.Second
	drainRedeliverMaxDelay  = 60 * time.Second
)

// drainRedeliverDelay is the wait before the next delivery of a message
// delivered `delivered` times so far (1 on the first delivery).
func drainRedeliverDelay(delivered uint64) time.Duration {
	delay := drainRedeliverBaseDelay
	for i := uint64(1); i < delivered && delay < drainRedeliverMaxDelay; i++ {
		delay *= 2
	}
	return min(delay, drainRedeliverMaxDelay)
}

const (
	// DefaultDrainPauseInterval is how often a paused drain checks whether
	// the fault on Main's side has cleared.
	DefaultDrainPauseInterval = 30 * time.Second
	// drainIngestTimeout bounds one batch's transaction: below the
	// consumer's AckWait (30 s), and the batch's ack timers are reset
	// (InProgress) just before it starts, so a batch is acked before the
	// server redelivers it.
	drainIngestTimeout = 20 * time.Second
	// drainFetchRetry is the wait after a failed fetch.
	drainFetchRetry = time.Second
)

// Results of the drain counter.
const (
	drainReceived        = "received"
	drainIngested        = "ingested"
	drainDuplicate       = "duplicate"
	drainCoalesced       = "coalesced"
	drainSubjectWithheld = "subject_withheld"
	drainNak             = "nak"
	drainTerminated      = "terminated"
)

// Reasons of a terminated or nak'd message, besides the signature reasons
// (SignatureReasons) and the age reasons (AgeExpired, AgeFuture).
const (
	// DrainReasonDecode: the verified body did not decode.
	DrainReasonDecode = "decode"
	// DrainReasonRejectedPrefix prefixes an ingest refusal's reason
	// ("rejected:detector").
	DrainReasonRejectedPrefix = "rejected:"
	// DrainReasonTransient: a database or ingest failure; nak'd.
	DrainReasonTransient = "transient"
	// DrainReasonGatewayKeyMissing: Main holds no gateway public key.
	DrainReasonGatewayKeyMissing = "gateway_key_missing"
	// DrainReasonStorageRefused: the database refused the signal's row for
	// its data (SQLSTATE class 22 or 23) when it was ingested on its own;
	// no redelivery can store it, so it is terminated.
	DrainReasonStorageRefused = "storage_refused"
)

// metricDrain counts the drain's messages, written
// elitea_security_signal_drain_total. stream is signal or volume (each
// stream has its own drain, E1.20a #2569); result is received, ingested,
// duplicate, coalesced, subject_withheld, nak or terminated; reason is the
// bounded reason of a nak or a termination, else empty.
const metricDrain = "elitea.security_signal.drain"

// DrainIngester is the part of the Ingester the drain uses.
type DrainIngester interface {
	IngestBatch(ctx context.Context, tx pgx.Tx, inputs []Input) ([]BatchResult, error)
	DigestKeyReady() bool
}

// DrainConfig builds a Drain.
type DrainConfig struct {
	// Stream is the stream this drain reads (the content stream when
	// unset): its label on the drain counter and its lag source.
	Stream   GatewaySignalStream
	Fetch    DrainFetcher
	DB       TxBeginner
	Ingester DrainIngester
	Verifier *SignatureVerifier
	// MaxAge is the stream's max_age; zero means DefaultGatewaySignalMaxAge.
	MaxAge time.Duration
	// PauseInterval defaults to DefaultDrainPauseInterval.
	PauseInterval time.Duration
	// Metrics receive the drain's lag report (the stream's lag source:
	// gateway_stream or gateway_volume_stream); nil
	// means the ingester's (Ingester.Metrics), else none.
	Metrics *SignalMetrics
	Meter   metric.Meter
	Logger  *slog.Logger
	// Now and Sleep are the clock; tests replace them. Sleep waits d or
	// until ctx ends (false).
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) bool
}

// Drain drains the gateway's signal stream: one goroutine (Run).
type Drain struct {
	stream   GatewaySignalStream
	fetch    DrainFetcher
	db       TxBeginner
	ingester DrainIngester
	verifier *SignatureVerifier
	maxAge   time.Duration
	pause    time.Duration
	logger   *slog.Logger
	now      func() time.Time
	sleep    func(ctx context.Context, d time.Duration) bool
	counter  metric.Int64Counter
	// signals are the metrics the drain reports to (lag, deferred counts).
	signals *SignalMetrics
	// batchSince is the stream time (unix nanoseconds) of the oldest
	// message of the batch being processed; 0 between batches (lag).
	batchSince atomic.Int64
	// pausedSince is when the current pause began (unix nanoseconds); 0
	// while draining (lag).
	pausedSince atomic.Int64

	// overrides is when a pause for the severity overrides ends; only
	// Run's goroutine touches it.
	overrides time.Time

	mu     sync.Mutex
	paused string            // the current pause reason, "" when draining
	counts map[string]uint64 // "result/reason"
	// fetched is set by the first fetch that did not fail: the supervisor
	// resets its backoff only after a drain made progress.
	fetched atomic.Bool
}

// NewDrain builds a drain.
func NewDrain(cfg DrainConfig) (*Drain, error) {
	if cfg.Fetch == nil || cfg.DB == nil || cfg.Ingester == nil || cfg.Verifier == nil {
		return nil, errors.New("security signal drain: a fetcher, a database, an ingester and a verifier are required")
	}
	d := &Drain{
		stream: cfg.Stream.orContent(),
		fetch:  cfg.Fetch, db: cfg.DB, ingester: cfg.Ingester, verifier: cfg.Verifier,
		maxAge: cfg.MaxAge, pause: cfg.PauseInterval, logger: cfg.Logger, now: cfg.Now, sleep: cfg.Sleep,
		counts: map[string]uint64{},
	}
	if d.maxAge <= 0 {
		d.maxAge = DefaultGatewaySignalMaxAge
	}
	if d.pause <= 0 {
		d.pause = DefaultDrainPauseInterval
	}
	if d.logger == nil {
		d.logger = slog.Default()
	}
	// Every line names the stream: the two drains log alike.
	d.logger = d.logger.With("signal_stream", d.stream.Label)
	if d.now == nil {
		d.now = time.Now
	}
	if d.sleep == nil {
		d.sleep = sleepCtx
	}
	if cfg.Metrics == nil {
		if src, ok := cfg.Ingester.(interface{ Metrics() *SignalMetrics }); ok {
			cfg.Metrics = src.Metrics()
		}
	}
	// A drain bound again replaces the previous drain's report.
	d.signals = cfg.Metrics
	cfg.Metrics.SetLagSource(d.stream.LagSource, d.lag)
	meter := cfg.Meter
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	if c, err := meter.Int64Counter(metricDrain,
		metric.WithDescription("Gateway security signal messages drained, by stream (signal, volume), result (received, ingested, duplicate, coalesced, subject_withheld, nak, terminated) and the reason of a nak or a termination.")); err == nil {
		d.counter = c
	}
	return d, nil
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Run drains until ctx ends or the consumer is gone (consumerGone: the
// supervisor binds again). A batch that has started is finished, within
// drainIngestTimeout, even when ctx ends during it.
func (d *Drain) Run(ctx context.Context) {
	defer d.closeFetch()
	for {
		if ctx.Err() != nil {
			return
		}
		if reason := d.mainSideFault(); reason != "" {
			d.setPaused(reason)
			d.closeFetch()
			d.verifier.FlushRefusalLog()
			if !d.sleep(ctx, d.pause) {
				return
			}
			continue
		}
		d.setPaused("")
		msgs, err := d.fetch.Fetch(ctx)
		if len(msgs) > 0 {
			// Messages delivered before a fetch error are settled, not left
			// to the ack wait.
			d.process(ctx, msgs)
		}
		if err == nil {
			d.fetched.Store(true)
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if consumerGone(err) {
				d.logger.Warn("security signal drain: the consumer is gone; binding again", "err", err)
				return
			}
			d.logger.Warn("security signal drain: fetch failed; retrying", "err", err)
			if !d.sleep(ctx, drainFetchRetry) {
				return
			}
			continue
		}
		if len(msgs) == 0 {
			// The idle tick: a refusal burst that ended inside the log
			// interval is written now.
			d.verifier.FlushRefusalLog()
		}
	}
}

// progressed reports whether a fetch of this drain succeeded.
func (d *Drain) progressed() bool { return d.fetched.Load() }

// mainSideFault is the reason every message would fail on Main's side, or
// "".
func (d *Drain) mainSideFault() string {
	switch {
	case !d.verifier.KeysHeld():
		return DrainReasonGatewayKeyMissing
	case !d.ingester.DigestKeyReady():
		return ReasonKeyMissing
	case d.now().Before(d.overrides):
		return ReasonSeverityOverrides
	}
	return ""
}

// setPaused logs a change of the pause state, once.
func (d *Drain) setPaused(reason string) {
	d.mu.Lock()
	was := d.paused
	d.paused = reason
	d.mu.Unlock()
	switch {
	case reason == "":
		d.pausedSince.Store(0)
	case was == "":
		d.pausedSince.Store(d.now().UnixNano())
	}
	if reason == was {
		return
	}
	if reason != "" {
		d.logger.Warn("security signal drain paused: Main cannot ingest any gateway signal; the signals wait in the stream (up to its max_age) and nothing is dropped",
			"reason", reason, "recheck", d.pause.String())
	} else {
		d.logger.Info("security signal drain resumed", "was", was)
	}
}

// Paused is the current pause reason, or "".
func (d *Drain) Paused() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.paused
}

type drainItem struct {
	msg DrainMessage
	in  Input
}

// process verifies, decodes and ingests one batch and settles each message.
func (d *Drain) process(ctx context.Context, msgs []DrainMessage) {
	d.batchSince.Store(oldestStreamTime(msgs, d.now()))
	defer d.batchSince.Store(0)
	d.count(drainReceived, "", len(msgs))
	items := make([]drainItem, 0, len(msgs))
	for _, m := range msgs {
		if in, ok := d.admit(ctx, m); ok {
			items = append(items, drainItem{msg: m, in: in})
		}
	}
	if len(items) == 0 {
		return
	}
	// A batch that has started is finished at shutdown, bounded.
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), drainIngestTimeout)
	defer cancel()
	for _, it := range items {
		// The ack timer runs from the fetch; reset it so the transaction
		// has the whole AckWait.
		_ = it.msg.InProgress()
	}
	inputs := make([]Input, len(items))
	for n, it := range items {
		inputs[n] = it.in
	}
	results, err := d.ingestBatch(ictx, inputs)
	if err != nil {
		if len(items) > 1 && storageRefused(err) {
			// The database refused a row for its data: ingest each signal
			// on its own, so the one it refuses cannot hold back the rest.
			for _, it := range items {
				d.settle(ictx, []drainItem{it})
			}
			return
		}
		d.failBatch(items, err)
		return
	}
	d.settleResults(items, results)
}

// oldestStreamTime is the earliest stream timestamp of msgs (unix
// nanoseconds); now for a message whose metadata cannot be read.
func oldestStreamTime(msgs []DrainMessage, now time.Time) int64 {
	oldest := now.UnixNano()
	for _, m := range msgs {
		if meta, err := m.Metadata(); err == nil && meta != nil && !meta.Timestamp.IsZero() {
			oldest = min(oldest, meta.Timestamp.UnixNano())
		}
	}
	return oldest
}

// lag is the drain's report for the lag gauge: how long the oldest message
// of the batch being ingested has been in the stream; 0 between batches.
//
// While the drain is paused (Main cannot ingest any gateway signal), it is
// the time since the pause began: signals may be waiting in the stream.
func (d *Drain) lag(now time.Time) time.Duration {
	if since := d.pausedSince.Load(); since != 0 {
		return now.Sub(time.Unix(0, since))
	}
	since := d.batchSince.Load()
	if since == 0 {
		return 0
	}
	return now.Sub(time.Unix(0, since))
}

// settle ingests items in one transaction and settles them (the
// one-at-a-time path after the database refused a batch).
func (d *Drain) settle(ctx context.Context, items []drainItem) {
	inputs := make([]Input, len(items))
	for n, it := range items {
		inputs[n] = it.in
	}
	results, err := d.ingestBatch(ctx, inputs)
	if err != nil {
		d.failBatch(items, err)
		return
	}
	d.settleResults(items, results)
}

// failBatch settles items whose transaction failed: a single signal the
// database refused for its data is terminated, anything else is nak'd.
func (d *Drain) failBatch(items []drainItem, err error) {
	if len(items) == 1 && storageRefused(err) {
		d.logger.Warn("security signal drain: the database refused the signal's row; terminated",
			"event_id", items[0].in.EventID, "sqlstate", sqlState(err))
		d.term(items[0].msg, DrainReasonStorageRefused)
		return
	}
	d.logger.Warn("security signal drain: ingest failed; redelivered", "signals", len(items), "err", err)
	for _, it := range items {
		d.nak(it.msg, DrainReasonTransient)
	}
}

// storageRefused reports a database refusal of the data itself (SQLSTATE
// class 22, data exception, or 23, integrity constraint violation), which
// no redelivery can change; a lost connection or a serialization failure
// is not one. A unique violation (23505) is not one either: it is a
// conflict with a concurrent writer (another replica, a redelivery), which
// a redelivery resolves, so it is redelivered rather than terminated.
func storageRefused(err error) bool {
	c := sqlState(err)
	if c == "23505" {
		return false
	}
	return strings.HasPrefix(c, "22") || strings.HasPrefix(c, "23")
}

func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

// settleResults acks, naks or terminates each item by its ingest result.
func (d *Drain) settleResults(items []drainItem, results []BatchResult) {
	for n, r := range results {
		m := items[n].msg
		if r.Err == nil {
			d.ack(m, r.Outcome)
			continue
		}
		var re *RejectError
		if !errors.As(r.Err, &re) {
			// Only ingest's refusal of the signal is permanent; any other
			// per-item failure is redelivered.
			d.nak(m, DrainReasonTransient)
			continue
		}
		reason := re.Reason
		switch reason {
		case ReasonKeyMissing:
			// The key went away after the check: Main's fault, not the
			// message's. The next loop pauses.
			d.nak(m, ReasonKeyMissing)
		case ReasonSeverityOverrides:
			d.overrides = d.now().Add(d.pause)
			d.nak(m, ReasonSeverityOverrides)
		case ReasonCategoryDisabled, ReasonStoreDisabled:
			// The administrator switched the category off, or the operator
			// the store (each raised as platform.control_disabled at the
			// time): not a fault, counted and not logged per message.
			d.term(m, DrainReasonRejectedPrefix+reason)
		default:
			d.logger.Warn("security signal drain: signal refused by ingest; terminated",
				"event_id", items[n].in.EventID, "reason", reason)
			d.term(m, DrainReasonRejectedPrefix+reason)
		}
	}
}

// admit verifies, decodes and checks the age of one message; a refused
// message is settled here.
func (d *Drain) admit(ctx context.Context, m DrainMessage) (Input, bool) {
	header := m.Headers()
	if _, err := d.verifier.Verify(ctx, m.Subject(), header, m.Data()); err != nil {
		reason := SignatureReason(err)
		if reason == SignatureKeyMissing {
			// Main's key went away after the check: nak, the next loop
			// pauses.
			d.nak(m, DrainReasonGatewayKeyMissing)
			return Input{}, false
		}
		// The verifier counts and logs its refusals; no header value of an
		// unverified message is logged here.
		d.term(m, reason)
		return Input{}, false
	}
	eventID := header.Get(HeaderEventID)
	in, err := DecodeGatewaySignal(m.Subject(), eventID, m.Data())
	if err != nil {
		var de *DecodeError
		field := ""
		if errors.As(err, &de) {
			field = de.Field
		}
		d.logger.Warn("security signal drain: signed signal not decodable; terminated",
			"event_id", loggableEventID(eventID), "field", field)
		d.term(m, DrainReasonDecode)
		return Input{}, false
	}
	if reason := checkGatewaySignalAge(in.Time, d.now(), d.maxAge); reason != "" {
		d.logger.Warn("security signal drain: signed signal outside the stream's age window; terminated",
			"event_id", loggableEventID(eventID), "reason", reason, "max_age", d.maxAge.String())
		d.term(m, reason)
		return Input{}, false
	}
	return in, true
}

// loggableEventID is the event id when it is a uuid, else a placeholder: a
// log line never carries a free value.
func loggableEventID(id string) string {
	if _, err := uuid.Parse(id); err != nil {
		return "(not a uuid)"
	}
	return id
}

// ingestBatch runs IngestBatch in its own transaction and commits.
func (d *Drain) ingestBatch(ctx context.Context, inputs []Input) ([]BatchResult, error) {
	tx, err := d.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	// A batch that fails is delivered again (or stored one by one): its
	// counts wait for the commit so a signal is counted once.
	ictx, counts := WithDeferredCounts(ctx, d.signals)
	results, err := d.ingester.IngestBatch(ictx, tx, inputs)
	if err != nil {
		counts.Discard()
		_ = tx.Rollback(ctx)
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		counts.Discard()
		return nil, fmt.Errorf("commit: %w", err)
	}
	counts.Commit()
	return results, nil
}

func (d *Drain) ack(m DrainMessage, out Outcome) {
	result := drainIngested
	switch {
	case out.Duplicate:
		result = drainDuplicate
	case out.Withheld:
		result = drainSubjectWithheld
	case out.Coalesced:
		result = drainCoalesced
	}
	d.count(result, "", 1)
	if err := m.Ack(); err != nil {
		// Committed: a redelivery is a duplicate at ingest.
		d.logger.Debug("security signal drain: ack failed; the redelivery is a duplicate", "err", err)
	}
}

func (d *Drain) nak(m DrainMessage, reason string) {
	var delivered uint64 = 1
	if meta, err := m.Metadata(); err == nil && meta != nil && meta.NumDelivered > 0 {
		delivered = meta.NumDelivered
	}
	d.count(drainNak, reason, 1)
	if err := m.NakWithDelay(drainRedeliverDelay(delivered)); err != nil {
		d.logger.Debug("security signal drain: nak failed; the message is redelivered after the ack wait", "err", err)
	}
}

func (d *Drain) term(m DrainMessage, reason string) {
	d.count(drainTerminated, reason, 1)
	if err := m.Term(); err != nil {
		d.logger.Warn("security signal drain: term failed", "reason", reason, "err", err)
	}
}

func (d *Drain) count(result, reason string, n int) {
	if d.counter != nil {
		d.counter.Add(context.Background(), int64(n), metric.WithAttributes(
			attribute.String("stream", d.stream.Label), attribute.String("result", result), attribute.String("reason", reason)))
	}
	d.mu.Lock()
	d.counts[result+"/"+reason] += uint64(n)
	d.mu.Unlock()
}

// Counts is the drain's counts since it was built, keyed "result/reason"
// (reason empty for received and the ingest outcomes).
func (d *Drain) Counts() map[string]uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make(map[string]uint64, len(d.counts))
	for k, n := range d.counts {
		out[k] = n
	}
	return out
}

// consumerGone reports a fetch error that no retry of the same consumer
// handle can fix: the supervisor must bind again.
func consumerGone(err error) bool {
	return errors.Is(err, jetstream.ErrConsumerDeleted) ||
		errors.Is(err, jetstream.ErrConsumerNotFound) ||
		errors.Is(err, jetstream.ErrStreamNotFound) ||
		errors.Is(err, nats.ErrNoResponders)
}
