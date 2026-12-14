package auditexport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// Sink delivers events, in order, to one receiver. Send returns nil only when
// every event was settled: accepted by the receiver, or (in the pipeline Wrap
// builds) dead-lettered.
//
// A sink that settled only the first events of the slice says so with a
// *PartialError, so the caller does not offer those again. Any other error
// settled nothing.
//
// An error is transient unless it wraps a *PermanentError: a transient error
// is retried by the relay forever, and only an outage alert tells an operator;
// a permanent error means the receiver refused the content.
type Sink interface {
	Name() string
	Send(ctx context.Context, events []Event) error
}

// PermanentError marks content the receiver refused (HTTP 400, 413 or 422).
// Retrying the same bytes cannot succeed.
type PermanentError struct {
	Err error
	// Events are the refused events. They start at the first unsettled event
	// of the Send. The webhook splits a refused batch until one event is
	// isolated, so it always names exactly one. Empty means every unsettled
	// event of the Send.
	Events []Event
}

func (e *PermanentError) Error() string { return "permanent rejection: " + e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }

// ErrCredentialRefused marks a credential the sink knows to be refused: an
// authenticator returns it (E4.14 #2401, a token endpoint that refused the
// client), and E4.16 (#2572) classifies it to pause the sink. It is a
// transient failure, never a permanent one: the events wait, nothing is
// dead-lettered, and a rotated credential resumes the export.
var ErrCredentialRefused = errors.New("the receiver's credential is refused")

// PartialError reports that a Send settled the first Settled events of its
// slice, in order, and then failed with Err. The settled ones must not be
// offered to this sink again.
type PartialError struct {
	Settled int
	Err     error
}

func (e *PartialError) Error() string {
	return fmt.Sprintf("%d events settled, then: %v", e.Settled, e.Err)
}
func (e *PartialError) Unwrap() error { return e.Err }

// settledCount is how many leading events of a Send of n events err leaves
// settled.
func settledCount(err error, n int) int {
	if err == nil {
		return n
	}
	var partial *PartialError
	if errors.As(err, &partial) {
		return max(0, min(partial.Settled, n))
	}
	return 0
}

// withSettled wraps err so it reports settled leading events. Zero settled
// returns err as it is.
func withSettled(settled int, err error) error {
	if err == nil || settled <= 0 {
		return err
	}
	var inner *PartialError
	if errors.As(err, &inner) {
		err = inner.Err
	}
	return &PartialError{Settled: settled, Err: err}
}

// batchKey identifies a batch by its event ids and delivery_seq values, for
// the webhook's delivery id: a retry of the same batch keeps it, and a batch
// re-sent with new delivery_seq values gets a new one, so a receiver that
// drops repeated delivery ids still receives the new values.
func batchKey(events []Event) string {
	h := sha256.New()
	for _, e := range events {
		_, _ = h.Write([]byte(e.EventID))
		if e.DeliverySeq != nil {
			_, _ = h.Write([]byte("#" + strconv.FormatInt(*e.DeliverySeq, 10)))
		}
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// DeadLetterStore records events given up on, so an operator can replay them.
type DeadLetterStore interface {
	RecordDeadLetters(ctx context.Context, sink string, events []Event, reason string, attempts int) error
}

// PipelineConfig is what Wrap adds around a raw sink.
type PipelineConfig struct {
	Metrics *Metrics
	// DeadLetters is where dead letters are recorded. Nil means a permanent
	// rejection is never dead-lettered: it blocks the stream like an outage.
	DeadLetters DeadLetterStore
	// MaxPermanentAttempts is how many passes may refuse the same event
	// permanently before it is dead-lettered. Default 5.
	MaxPermanentAttempts int
	Logger               *slog.Logger
	// MemoSize bounds how many recently settled event refs the pipeline
	// remembers. Default 65536.
	MemoSize int
	// Health records each offer's outcome on the sink record (E4.16,
	// sink_health.go): a refused credential pauses the sink. Nil records
	// nothing.
	Health SinkHealth
	// BaseBackoff and MaxBackoff bound the wait between offers of a failing
	// sink: BaseBackoff doubling to MaxBackoff, reset on success. A zero
	// BaseBackoff turns the back-off off (unit tests); Build sets
	// DefaultSinkBaseBackoff, and the factory sets MaxBackoff from the
	// record's options.max_backoff (default DefaultSinkMaxBackoff).
	BaseBackoff time.Duration
	MaxBackoff  time.Duration
	// Now is the back-off's clock (tests). Default time.Now.
	Now func() time.Time
}

// DefaultMaxPermanentAttempts is PipelineConfig.MaxPermanentAttempts' default.
const DefaultMaxPermanentAttempts = 5

const defaultMemoSize = 1 << 16

// Wrap adds the pipeline every sink runs through:
//
//   - memo: an event this sink already settled is not sent to it again. The
//     security audit relay acknowledges an outbox row only when every sink
//     accepted it, so while one sink is down the relay re-offers the same and
//     a growing set of rows; the memo is per event, not per batch, so the
//     healthy sink receives each one once. The table relays keep a persisted
//     position per sink and partition and re-offer only a batch whose
//     record lost a race, re-stamped with new delivery_seq values; the memo
//     keys a stamped event by its delivery_seq too (memoKey), so that batch
//     is sent again. The memo is in memory: a restart may resend a batch (at
//     least once).
//   - metrics: delivered and failed counters;
//   - dead letter: ONLY an event the receiver refused alone, permanently, on
//     MaxPermanentAttempts passes is dead-lettered, by itself; its neighbours
//     are delivered. A transient failure (receiver down, 5xx, 429, wrong
//     credentials, egress refused) is never dead-lettered: those events wait,
//     the backlog and lag alerts fire, and nothing is lost when the receiver
//     comes back.
func Wrap(sink Sink, cfg PipelineConfig) Sink {
	if cfg.MaxPermanentAttempts <= 0 {
		cfg.MaxPermanentAttempts = DefaultMaxPermanentAttempts
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Metrics == nil {
		cfg.Metrics = NewMetrics()
	}
	if cfg.MemoSize <= 0 {
		cfg.MemoSize = defaultMemoSize
	}
	if cfg.BaseBackoff < 0 {
		cfg.BaseBackoff = 0
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = DefaultSinkMaxBackoff
	}
	cfg.MaxBackoff = max(cfg.MaxBackoff, cfg.BaseBackoff)
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	cfg.Metrics.Register(sink.Name())
	return &pipeline{inner: sink, cfg: cfg, memo: newRefMemo(cfg.MemoSize), dead: map[string]deadLetter{},
		backoff: sinkBackoff{base: cfg.BaseBackoff, cap: cfg.MaxBackoff}}
}

type pipeline struct {
	inner Sink
	cfg   PipelineConfig

	mu   sync.Mutex
	memo *refMemo
	// refusedRef is the event the receiver last refused permanently, and
	// refusedCount the passes that refused it. Events are offered in order,
	// so at most one event is being counted at a time.
	// dead remembers, by source row, the events this pipeline dead-lettered
	// (bounded by MemoSize). A table relay re-stamps a batch whose record
	// lost a counter race; such an event is not offered to the receiver
	// again, and its dead letter is re-recorded with the new delivery_seq,
	// so the stored envelope names the gap the receiver sees.
	dead         map[string]deadLetter
	refusedRef   string
	refusedCount int
	// backoff is the wait between offers after a failure (E4.16).
	backoff sinkBackoff
}

func (p *pipeline) Name() string { return p.inner.Name() }

// deadLetter is what the pipeline recorded for a dead-lettered event.
type deadLetter struct {
	reason   string
	attempts int
}

// Send offers the events to the receiver, after the back-off of an earlier
// failure has passed, and records the outcome on the sink's health.
func (p *pipeline) Send(ctx context.Context, events []Event) error {
	now := p.cfg.Now()
	p.mu.Lock()
	waiting := now.Before(p.backoff.until)
	p.mu.Unlock()
	if waiting {
		return errBackingOff
	}
	offered, err := p.send(ctx, events)
	if !offered || isHeld(err) {
		return err
	}
	class := ClassifyFailure(err)
	if settledCount(err, len(events)) == len(events) {
		class = FailureNone
	}
	// The time of the outcome, after the receiver answered: a receiver that
	// answers at the end of the export timeout still gets the full wait,
	// and the health columns record when the failure happened.
	answered := p.cfg.Now()
	p.mu.Lock()
	switch class {
	case FailureNone:
		p.backoff.failures, p.backoff.until = 0, time.Time{}
	case FailurePermanent:
		// A content refusal is about one event, not the receiver: it counts
		// toward that event's dead letter, and the sink's other streams and
		// partitions are not held back.
	default:
		if p.backoff.base > 0 {
			p.backoff.failures++
			p.backoff.until = answered.Add(p.backoff.wait(p.backoff.failures))
		}
	}
	p.mu.Unlock()
	if p.cfg.Health != nil {
		p.cfg.Health.Observe(ctx, p.Name(), class, answered)
	}
	return err
}

// isHeld reports a Send that did not fail: held for an indexer
// acknowledgement, or waiting out the back-off.
func isHeld(err error) bool { return IsAwaitingAck(err) || IsBackingOff(err) }

// send is one offer. offered reports that the receiver was called.
func (p *pipeline) send(ctx context.Context, events []Event) (offered bool, _ error) {
	redrive := isRedrive(ctx)
	if redrive {
		// A re-drive (E4.16) sends dead letters again: they are no longer
		// this pipeline's dead letters, and the relay keeps a refused one.
		p.forgetDead(events)
	} else if err := p.reDeadLetter(ctx, events); err != nil {
		return false, err
	}
	settled := 0 // leading events of events that are settled
	for settled < len(events) {
		// pending are the unsettled events not in the memo; index maps each
		// back to its position in events.
		p.mu.Lock()
		var (
			pending []Event
			index   []int
		)
		for i := settled; i < len(events); i++ {
			if !p.memo.has(memoKey(events[i])) {
				pending = append(pending, events[i])
				index = append(index, i)
			}
		}
		p.mu.Unlock()
		if len(pending) == 0 {
			return offered, nil
		}

		offered = true
		err := p.inner.Send(ctx, pending)
		n := settledCount(err, len(pending))
		if n > 0 {
			p.remember(pending[:n])
			p.cfg.Metrics.addDelivered(p.Name(), pending[:n])
		}
		if err == nil || n == len(pending) {
			return true, nil
		}
		// Everything before the first unsettled pending event is settled.
		settled = index[n]

		var permanent *PermanentError
		if !errors.As(err, &permanent) {
			if !errors.Is(err, ErrAwaitingAck) {
				// A batch held for the indexer acknowledgement did not fail.
				p.cfg.Metrics.addFailed(p.Name(), "transient")
			}
			return true, withSettled(settled, err)
		}
		p.cfg.Metrics.addFailed(p.Name(), "permanent")
		if redrive {
			return true, withSettled(settled, err)
		}
		refused := permanent.Events
		if len(refused) == 0 {
			refused = pending[n:]
		}
		refused = refused[:min(len(refused), len(pending)-n)]
		ref := refused[0].Ref()

		p.mu.Lock()
		if p.refusedRef != ref {
			p.refusedRef, p.refusedCount = ref, 0
		}
		p.refusedCount++
		attempts := p.refusedCount
		p.mu.Unlock()

		if p.cfg.DeadLetters == nil || attempts < p.cfg.MaxPermanentAttempts {
			return true, withSettled(settled, err)
		}
		if storeErr := p.cfg.DeadLetters.RecordDeadLetters(ctx, p.Name(), stripExcerpts(refused), permanent.Error(), attempts); storeErr != nil {
			// Recording failed: keep the event pending rather than lose the
			// only copy of the decision.
			return true, withSettled(settled, errors.Join(err, fmt.Errorf("record dead letters: %w", storeErr)))
		}
		p.cfg.Metrics.addDeadLettered(p.Name(), refused)
		refs := make([]string, len(refused))
		for i, e := range refused {
			refs[i] = e.Ref()
		}
		p.cfg.Logger.Error("auditexport: event dead-lettered after repeated permanent rejection; it remains in its source table",
			"sink", p.Name(), "attempts", attempts, "refs", refs, "reason", permanent.Error())
		p.remember(refused)
		p.rememberDead(refused, permanent.Error(), attempts)
		p.mu.Lock()
		p.refusedRef, p.refusedCount = "", 0
		p.mu.Unlock()
		// The dead-lettered events are settled; carry on with the rest.
		last := index[n+len(refused)-1]
		settled = last + 1
	}
	return offered, nil
}

// rememberDead notes dead-lettered events by source row.
func (p *pipeline) rememberDead(events []Event, reason string, attempts int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.dead)+len(events) > p.cfg.MemoSize {
		p.dead = map[string]deadLetter{}
	}
	for _, e := range events {
		if ref := e.Ref(); ref != "" {
			p.dead[ref] = deadLetter{reason: reason, attempts: attempts}
		}
	}
}

// forgetDead drops events from the dead-lettered memory.
func (p *pipeline) forgetDead(events []Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range events {
		delete(p.dead, e.Ref())
	}
}

// reDeadLetter handles events this pipeline already dead-lettered that come
// back with another delivery_seq (a re-stamped batch): the dead letter is
// recorded again with the new envelope and the event is memoised, so it is
// settled without being sent. A failure leaves every event unsettled.
func (p *pipeline) reDeadLetter(ctx context.Context, events []Event) error {
	if p.cfg.DeadLetters == nil {
		return nil
	}
	for _, e := range events {
		p.mu.Lock()
		info, dead := p.dead[e.Ref()]
		known := p.memo.has(memoKey(e))
		p.mu.Unlock()
		if !dead || known {
			continue
		}
		if err := p.cfg.DeadLetters.RecordDeadLetters(ctx, p.Name(), stripExcerpts([]Event{e}), info.reason, info.attempts); err != nil {
			return fmt.Errorf("re-record dead letter %s: %w", e.Ref(), err)
		}
		p.remember([]Event{e})
	}
	return nil
}

func (p *pipeline) remember(events []Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range events {
		if e.Ref() != "" {
			p.memo.add(memoKey(e))
		}
	}
}

// memoKey is what the memo remembers of a settled event: its source row,
// and its delivery_seq when the relay stamped one. A batch the table relay
// re-sends with new values after a lost counter race (relay.go) must reach
// the receiver again, or the new values would never arrive and read as a
// gap; the same event with the same value is not sent twice.
func memoKey(e Event) string {
	if e.DeliverySeq == nil {
		return e.Ref()
	}
	return e.Ref() + "#" + strconv.FormatInt(*e.DeliverySeq, 10)
}

// refMemo is a bounded set: the oldest ref is forgotten first.
type refMemo struct {
	set  map[string]struct{}
	ring []string
	next int
}

func newRefMemo(size int) *refMemo {
	return &refMemo{set: make(map[string]struct{}, size), ring: make([]string, size)}
}

func (m *refMemo) has(ref string) bool {
	if ref == "" {
		return false
	}
	_, ok := m.set[ref]
	return ok
}

func (m *refMemo) add(ref string) {
	if _, ok := m.set[ref]; ok {
		return
	}
	if old := m.ring[m.next]; old != "" {
		delete(m.set, old)
	}
	m.ring[m.next] = ref
	m.set[ref] = struct{}{}
	m.next = (m.next + 1) % len(m.ring)
}

// Fanout sends to every sink and returns an error when any failed. It serves
// the security audit relay, which has one acknowledgement per outbox row: a
// sink that failed keeps the rows pending for all of them, and the per-event
// memo in Wrap stops healthy sinks receiving them again. The audit_events
// relay does not use it; it drives each sink from its own position.
type Fanout []Sink

func (f Fanout) Name() string {
	names := ""
	for i, s := range f {
		if i > 0 {
			names += "+"
		}
		names += s.Name()
	}
	return names
}

func (f Fanout) Send(ctx context.Context, events []Event) error {
	var errs []error
	for _, s := range f {
		if err := s.Send(ctx, events); err != nil {
			// A partial delivery by one sink is not a partial acknowledgement
			// of the fan-out: drop the settled count.
			var partial *PartialError
			if errors.As(err, &partial) {
				err = partial.Err
			}
			errs = append(errs, fmt.Errorf("sink %s: %w", s.Name(), err))
		}
	}
	return errors.Join(errs...)
}

// DecodeSinkName labels the dead letters and metrics of security outbox
// records that cannot be decoded into an event.
const DecodeSinkName = "decode"

// SecurityExporter adapts a Sink to securityaudit.Exporter, the interface the
// security audit relay offers batches to. The relay marks rows exported only
// when Export returns nil.
type SecurityExporter struct {
	// Sink is a fixed sink (or Fanout); ignored when Provider is set.
	Sink Sink
	// Provider, when set, gives the sinks of every batch (the dynamic sink
	// set of E4.1a): a sink added, changed or removed applies to the next
	// batch without a restart.
	Provider SinkProvider
	// DeadLetters records an outbox record that cannot be decoded, so that one
	// record does not block the stream. Nil keeps the old behaviour: the
	// decode error is returned and the batch stays pending.
	DeadLetters DeadLetterStore
	Metrics     *Metrics
	Logger      *slog.Logger
	// chain checks each batch's links before it is sent (E4.8a); the
	// state table is shared with the table relays. Nil: no check.
	chain *chainChecker
	// delivery, when set, drives each sink of Sink from its own positions
	// with delivery_seq (issue 3331, security_delivery.go). Nil: the batch
	// goes to Sink as it is, without delivery_seq.
	delivery *securityDelivery
}

// Name is the exporter's configuration name.
func (e SecurityExporter) Name() string {
	if e.Provider != nil || e.Sink == nil {
		return "audit_export"
	}
	return e.Sink.Name()
}

// Export maps the records and sends them. A record that cannot be decoded
// will never decode, however often it is retried: it is dead-lettered alone
// (it stays in the outbox and the durable store) and the rest are sent.
func (e SecurityExporter) Export(ctx context.Context, records []securityaudit.Record) error {
	events := make([]Event, 0, len(records))
	// ordered is the batch in chain order with a placeholder for each
	// dead-lettered record (settled, never sent): per-sink delivery needs
	// every chain position, or the hole would read as a sink behind the
	// batch (issue 3628) and defer every sink to the catch-up.
	ordered := make([]Event, 0, len(records))
	var skip map[string]bool
	var broken []Event
	var reasons []string
	for _, record := range records {
		event, err := FromSecurityRecord(record)
		if err != nil {
			if e.DeadLetters == nil {
				return err
			}
			dead := undecodableEvent(record)
			broken = append(broken, dead)
			reasons = append(reasons, err.Error())
			ordered = append(ordered, undecodablePlaceholder(record))
			if skip == nil {
				skip = map[string]bool{}
			}
			skip[record.EventID] = true
			continue
		}
		events = append(events, event)
		ordered = append(ordered, event)
	}
	for i, event := range broken {
		if err := e.DeadLetters.RecordDeadLetters(ctx, DecodeSinkName, []Event{event}, reasons[i], 1); err != nil {
			return fmt.Errorf("record undecodable security audit record %s: %w", event.Ref(), err)
		}
		if e.Metrics != nil {
			e.Metrics.addDeadLettered(DecodeSinkName, []Event{event})
		}
		logger := e.Logger
		if logger == nil {
			logger = slog.Default()
		}
		logger.Error("auditexport: security audit record cannot be decoded; dead-lettered, the rest of the batch is exported",
			"ref", event.Ref(), "event_id", event.EventID, "reason", reasons[i])
	}
	if len(events) == 0 && (e.delivery == nil || len(ordered) == 0) {
		return nil
	}
	if e.chain != nil && len(events) > 0 {
		if err := e.chain.Check(ctx, events, nil, chainAnchor{}); err != nil {
			return err
		}
	}
	if e.Provider == nil {
		if e.delivery != nil {
			return e.delivery.send(ctx, sinksOf(e.Sink), false, ordered, skip)
		}
		if len(events) == 0 {
			return nil
		}
		return e.Sink.Send(ctx, events)
	}
	sinks, err := e.Provider.Sinks(ctx)
	if err != nil {
		return err
	}
	if len(sinks) == 0 {
		if len(events) == 0 {
			return nil // only dead-lettered records: nothing to keep pending
		}
		// No sink is enabled: nothing receives the rows, and they stay
		// pending until one is (the backlog alert shows it).
		return errNoEnabledSink
	}
	if e.delivery != nil {
		return e.delivery.send(ctx, sinks, true, ordered, skip)
	}
	if len(events) == 0 {
		return nil
	}
	return Fanout(sinks).Send(ctx, events)
}

// CatchUp delivers to the sinks that missed exported rows (they were not
// served when the outbox exported them) those rows from the durable store,
// from their own positions (issue 3628, security_catchup.go). The relay
// runs it on its own loop: it never holds the outbox. Without a delivery
// (no positions) it does nothing.
func (e SecurityExporter) CatchUp(ctx context.Context) error {
	if e.delivery == nil {
		return nil
	}
	sinks := sinksOf(e.Sink)
	if e.Provider != nil {
		var err error
		if sinks, err = e.Provider.Sinks(ctx); err != nil {
			return err
		}
	} else if e.Sink == nil {
		return nil
	}
	return e.delivery.catchUp(ctx, sinks)
}

var _ securityaudit.CatchUpExporter = SecurityExporter{}

// errNoEnabledSink keeps a security audit batch pending while the dynamic
// set has no sink.
var errNoEnabledSink = errors.New("audit export: no export sink is enabled")

// undecodableEvent is the dead-letter body of an outbox record that does not
// map to an envelope: its identifying fields and the stored bytes, verbatim.
func undecodableEvent(record securityaudit.Record) Event {
	raw := json.RawMessage(record.Event)
	if !json.Valid(raw) {
		b, _ := json.Marshal(string(record.Event))
		raw = b
	}
	return Event{
		Schema:    SchemaVersion,
		EventID:   record.EventID,
		Time:      record.CreatedAt.UTC().Format("2006-01-02T15:04:05.000000Z07:00"),
		Source:    SourceSecurityAudit,
		EventType: string(record.EventType),
		Actor:     Actor{Type: "unknown", ID: "unknown"},
		Outcome:   OutcomeUnknown,
		Details:   map[string]any{"undecodable": true, "stored_event": raw},
		ref:       string(SourceSecurityAudit) + ":" + strconv.FormatInt(record.Seq, 10),
	}
}

// undecodablePlaceholder holds a dead-lettered record's chain position in
// a per-sink delivery: it is settled with the batch and never sent.
func undecodablePlaceholder(record securityaudit.Record) Event {
	e := undecodableEvent(record)
	e.Chain = &Chain{Partition: record.PartitionKey, Sequence: record.PartitionSeq, Hash: hex.EncodeToString(record.Hash[:])}
	return e
}

var _ securityaudit.Exporter = SecurityExporter{}
