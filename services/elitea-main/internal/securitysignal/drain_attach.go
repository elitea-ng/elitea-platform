package securitysignal

// Binding the gateway signal drain to its durable consumer, and keeping it
// bound (ADR-0058 section 4, E1.8 #2349). The pattern is the scheduler's
// budget write-back (services/elitea-scheduler/internal/budgetwriteback,
// attach.go): Main may bind, pull and ack security-signal-ingest through
// MAIN's service imports, and may not create or redefine a consumer; the
// GATEWAY bootstrap creates it (ack wait 30 s, max deliver -1).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
)

const (
	// drainBatchSize is the most messages one fetch pulls; one batch is one
	// ingest transaction, which must finish well inside the ack wait.
	drainBatchSize = 100
	// drainFetchWait bounds the wait of a fetch that finds nothing waiting;
	// it returns as soon as one message arrives (the drain's idle tick).
	drainFetchWait = 5 * time.Second
	// drainHandBackWait bounds Close: the wait for what a drained iterator
	// still holds, all of it handed back before the drain returns.
	drainHandBackWait = 5 * time.Second
	// drainTopUpWait bounds the wait for each further message of a batch
	// whose first message is in hand: what the subscription already holds
	// is taken, nothing is waited for.
	drainTopUpWait = time.Millisecond
)

// ErrSignalConsumerMissing is wrapped by BindGatewaySignalDrain when the
// stream or the consumer does not exist yet.
var ErrSignalConsumerMissing = errors.New("the security signal consumer does not exist")

// GatewaySignalStream names one of the gateway's two security signal
// streams and elitea-main's consumer on it (ADR-0058 section 4; the volume
// stream is E1.20a, #2569). Each stream has its own drain: its own
// supervisor, goroutine, database connection, counters and lag source, so a
// flood on one never holds back the other. Both feed the same ingest and
// the same verifier.
type GatewaySignalStream struct {
	// Name, Subjects and Consumer are the stream, its subject filter and the
	// durable pull consumer the GATEWAY bootstrap creates.
	Name, Subjects, Consumer string
	// Label is the stream's name in counters and logs: signal or volume.
	Label string
	// LagSource is its source of the ingest lag gauge.
	LagSource string
}

// The two streams.
var (
	// ContentSignalStream carries every type but the volume ones; content.*
	// always.
	ContentSignalStream = GatewaySignalStream{
		Name: natsconn.SecuritySignalStream, Subjects: natsconn.SecuritySignalSubjects,
		Consumer: natsconn.SecuritySignalConsumer, Label: natsconn.SecuritySignalStreamLabel,
		LagSource: LagSourceGatewayStream,
	}
	// VolumeSignalStream carries resource.* and access.authn_*.
	VolumeSignalStream = GatewaySignalStream{
		Name: natsconn.SecuritySignalVolumeStream, Subjects: natsconn.SecuritySignalVolumeSubjects,
		Consumer: natsconn.SecuritySignalVolumeConsumer, Label: natsconn.SecuritySignalVolumeStreamLabel,
		LagSource: LagSourceGatewayVolumeStream,
	}
)

// orContent is s, or the content stream when s is the zero value.
func (s GatewaySignalStream) orContent() GatewaySignalStream {
	if s.Name == "" {
		return ContentSignalStream
	}
	return s
}

// verifySignalConsumer checks the content stream's consumer
// (GatewaySignalStream.verifyConsumer).
func verifySignalConsumer(cfg jetstream.ConsumerConfig) error {
	return ContentSignalStream.verifyConsumer(cfg)
}

// verifyConsumer checks what the drain depends on: a pull consumer (a push
// consumer would deliver wherever its subject says), filtered to exactly
// the stream's subjects, with explicit acks (a message is acked after its
// ingest commits).
func (s GatewaySignalStream) verifyConsumer(cfg jetstream.ConsumerConfig) error {
	if cfg.DeliverSubject != "" {
		return errors.New("it is a push consumer; the signal drain pulls")
	}
	filters := cfg.FilterSubjects
	if cfg.FilterSubject != "" {
		filters = append([]string{cfg.FilterSubject}, filters...)
	}
	if len(filters) != 1 || filters[0] != s.Subjects {
		return fmt.Errorf("it filters %v; the signal drain reads exactly %s", filters, s.Subjects)
	}
	if cfg.AckPolicy != jetstream.AckExplicitPolicy {
		return fmt.Errorf("its ack policy is %s; the signal drain acks each signal after it is stored", cfg.AckPolicy)
	}
	return nil
}

// SignalConsumerBinder is the JetStream surface the bind needs.
type SignalConsumerBinder interface {
	Consumer(ctx context.Context, stream, consumer string) (jetstream.Consumer, error)
}

// jsDrainFetcher adapts a jetstream.Consumer to DrainFetcher. It reads
// through one pull iterator (one subscription) for as long as its drain
// runs, opened on the first fetch.
//
// A per-fetch pull request ends on the client's own timer (one second after
// the request's expiry, or after the send for a no-wait request), while the
// server delivers into it until it sees the request's subscription gone; on
// a loaded server that gap was wide, and each message delivered into it
// waited out the consumer's ack wait (30 s) before anyone saw it. The
// iterator's subscription outlives every request it sends, so a delivery
// always finds a reader. It is closed by draining (Close): the server
// processes the unsubscribe in order, every message it delivered before
// that reaches the client, and handBack returns each one at once.
type jsDrainFetcher struct {
	cons jetstream.Consumer
	// logger reports a message handBack could not return (nil: discard).
	logger *slog.Logger
	// it is the open iterator; nil before the first fetch and after Close.
	// Fetch and Close are called from the drain's one goroutine.
	it jetstream.MessagesContext
}

// Fetch waits for a first message, up to drainFetchWait or until ctx ends,
// then adds what the subscription already holds, up to drainBatchSize. A
// stop (ctx) returns at once and KEEPS the iterator: the server may still
// deliver into the pull request it holds, and with the subscription open
// that message is kept for the next fetch (or handed back by Close, which
// Drain.Run calls when it returns). Closing here raced that delivery: a
// message the server sent just after the unsubscribe reached no one and
// waited out the ack wait. An iterator error closes it, and the next fetch
// opens a new one. A fetch that waited
// in vain checks that the consumer still exists (one request per wait).
func (f *jsDrainFetcher) Fetch(ctx context.Context) ([]DrainMessage, error) {
	if err := ctx.Err(); err != nil {
		f.Close()
		return nil, err
	}
	if f.it == nil {
		// The iterator holds up to one batch beyond the one in hand; their
		// ack timers run meanwhile. A held message is next batch's and is
		// reset (InProgress) when that batch starts, so it waits at most one
		// batch's ingest (drainIngestTimeout, 20 s), inside the ack wait
		// (30 s). Run closes the fetcher before any longer wait (a pause).
		it, err := f.cons.Messages(jetstream.PullMaxMessages(drainBatchSize))
		if err != nil {
			return nil, err
		}
		f.it = it
	}
	wctx, cancel := context.WithTimeout(ctx, drainFetchWait)
	m, err := f.it.Next(jetstream.NextContext(wctx))
	cancel()
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, context.DeadlineExceeded):
		// Idle. The iterator re-pulls through a lost consumer without an
		// error, so the idle tick asks for the consumer: a gone one ends
		// the drain (consumerGone) and its supervisor binds again.
		ictx, icancel := context.WithTimeout(ctx, drainFetchWait)
		_, err := f.cons.Info(ictx)
		icancel()
		if err != nil && consumerGone(err) {
			f.Close()
			return nil, err
		}
		// Any other failure (a busy server, a short outage) is not a
		// fetch failure: the iterator keeps its subscription and the next
		// idle tick asks again.
		return nil, nil
	default:
		f.Close()
		return nil, err
	}
	out := []DrainMessage{m}
	for len(out) < drainBatchSize {
		m, err := f.it.Next(jetstream.NextMaxWait(drainTopUpWait))
		if err != nil {
			if errors.Is(err, nats.ErrTimeout) {
				break
			}
			// The caller settles what is in hand (Drain.Run processes
			// what a failed fetch delivered).
			f.Close()
			return out, err
		}
		out = append(out, m)
	}
	return out, nil
}

var _ drainFetchCloser = (*jsDrainFetcher)(nil)

// Close drains the iterator: no new pull requests, and what the server
// delivered before it saw the unsubscribe is handed back (handBack).
func (f *jsDrainFetcher) Close() {
	if f.it == nil {
		return
	}
	it := f.it
	f.it = nil
	it.Drain()
	handBack(it, f.logger)
}

// handBack naks, for immediate redelivery, every message a drained
// iterator still yields, until it is closed or drainHandBackWait passed. It
// runs before the drain returns, so a shutdown that closes the connection
// next does not cut it short. A message it could not return (a failed nak,
// or the wait ran out) waits out the consumer's ack wait; that is logged.
func handBack(it jetstream.MessagesContext, logger *slog.Logger) {
	deadline := time.Now().Add(drainHandBackWait)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			if logger != nil {
				logger.Warn("security signal drain: stopped handing back prefetched signals; any left are redelivered after the consumer's ack wait",
					"waited", drainHandBackWait.String())
			}
			it.Stop()
			return
		}
		m, err := it.Next(jetstream.NextMaxWait(left))
		if err != nil {
			if errors.Is(err, nats.ErrTimeout) {
				continue
			}
			return
		}
		if err := m.Nak(); err != nil && logger != nil {
			logger.Warn("security signal drain: a signal delivered as the drain stopped could not be handed back; it is redelivered after the consumer's ack wait",
				"subject", m.Subject(), "err", err)
		}
	}
}

// BindGatewaySignalDrain binds the consumer of cfg.Stream (the content
// stream's security-signal-ingest when unset), checks it and returns a
// drain over it. js is Main's JetStream context through the MAIN import
// prefix (natsconn.MainGatewayJSAPIPrefix) in a cluster.
func BindGatewaySignalDrain(ctx context.Context, js SignalConsumerBinder, cfg DrainConfig) (*Drain, error) {
	cfg.Stream = cfg.Stream.orContent()
	stream, durable := cfg.Stream.Name, cfg.Stream.Consumer
	cons, err := js.Consumer(ctx, stream, durable)
	if err != nil {
		if errors.Is(err, jetstream.ErrConsumerNotFound) || errors.Is(err, jetstream.ErrStreamNotFound) {
			return nil, fmt.Errorf("%w: %s/%s is created by the nats-bootstrap Job (GATEWAY account) — run it", ErrSignalConsumerMissing, stream, durable)
		}
		return nil, fmt.Errorf("bind %s/%s: %w", stream, durable, err)
	}
	info := cons.CachedInfo()
	if info == nil {
		return nil, fmt.Errorf("bind %s/%s: no consumer info", stream, durable)
	}
	if err := cfg.Stream.verifyConsumer(info.Config); err != nil {
		return nil, fmt.Errorf("consumer %s/%s: %w; it is configured by the nats-bootstrap Job — re-run it", stream, durable, err)
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	cfg.Fetch = &jsDrainFetcher{cons: cons, logger: logger.With("signal_stream", cfg.Stream.Label)}
	return NewDrain(cfg)
}

// DrainBindFunc binds once.
type DrainBindFunc func(ctx context.Context) (*Drain, error)

// DrainSupervisor keeps the drain bound for the life of the process: it
// binds with capped backoff (Main may start before the bootstrap, or while
// NATS is down), drains, and binds again when the consumer is lost. One
// warning per outage, one line when it attaches again.
type DrainSupervisor struct {
	Bind DrainBindFunc
	// Stream names the stream in the supervisor's log lines (the content
	// stream when unset).
	Stream GatewaySignalStream
	Logger *slog.Logger
	// MinBackoff and MaxBackoff bound the retry delay (1 s, 30 s).
	MinBackoff time.Duration
	MaxBackoff time.Duration
	// BindTimeout bounds one attempt (5 s).
	BindTimeout time.Duration
	// Sleep waits d or until ctx ends; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) bool
}

func (s *DrainSupervisor) defaults() {
	if s.Logger == nil {
		s.Logger = slog.Default()
	}
	if s.MinBackoff <= 0 {
		s.MinBackoff = time.Second
	}
	if s.MaxBackoff < s.MinBackoff {
		s.MaxBackoff = max(30*time.Second, s.MinBackoff)
	}
	if s.BindTimeout <= 0 {
		s.BindTimeout = 5 * time.Second
	}
	if s.Sleep == nil {
		s.Sleep = sleepCtx
	}
	s.Stream = s.Stream.orContent()
}

// Run binds, drains until the consumer is lost or ctx ends, and binds
// again. It returns when ctx ends.
func (s *DrainSupervisor) Run(ctx context.Context) {
	s.defaults()
	delay := s.MinBackoff
	for {
		d, ok := s.attach(ctx)
		if !ok {
			return
		}
		d.Run(ctx)
		if ctx.Err() != nil {
			return
		}
		// A drain that bound but never fetched (the consumer info answers,
		// the pull does not) must not turn into a tight rebind loop: the
		// backoff grows until a drain makes progress.
		if d.progressed() {
			delay = s.MinBackoff
		}
		s.Logger.Warn("security signal drain: the consumer was lost; binding again",
			"stream", s.Stream.Name, "consumer", s.Stream.Consumer, "after", delay.String())
		if !s.Sleep(ctx, delay) {
			return
		}
		delay = min(delay*2, s.MaxBackoff)
	}
}

func (s *DrainSupervisor) attach(ctx context.Context) (*Drain, bool) {
	delay := s.MinBackoff
	for attempt := 1; ; attempt++ {
		if ctx.Err() != nil {
			return nil, false
		}
		bctx, cancel := context.WithTimeout(ctx, s.BindTimeout)
		d, err := s.Bind(bctx)
		cancel()
		if err == nil {
			s.Logger.Info("security signal drain: attached to the consumer",
				"stream", s.Stream.Name, "consumer", s.Stream.Consumer, "attempts", attempt)
			return d, true
		}
		if ctx.Err() != nil {
			return nil, false
		}
		if attempt == 1 {
			s.Logger.Warn("security signal drain: cannot attach to the consumer; retrying with backoff. "+
				"Gateway signals wait in the stream meanwhile, for up to its max_age",
				"stream", s.Stream.Name, "consumer", s.Stream.Consumer, "err", err)
		} else {
			s.Logger.Debug("security signal drain: attach retry failed", "attempt", attempt, "err", err)
		}
		if !s.Sleep(ctx, delay) {
			return nil, false
		}
		delay = min(delay*2, s.MaxBackoff)
	}
}
