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

	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
)

const (
	// drainBatchSize is the most messages one fetch pulls; one batch is one
	// ingest transaction, which must finish well inside the ack wait.
	drainBatchSize = 100
	// drainFetchWait bounds the wait of a fetch that finds the consumer
	// empty; it returns as soon as one message arrives.
	drainFetchWait = 5 * time.Second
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

// jsDrainFetcher adapts a jetstream.Consumer to DrainFetcher.
type jsDrainFetcher struct {
	cons jetstream.Consumer
	// logger reports a message handBack could not return (nil: discard).
	logger *slog.Logger
}

// Fetch takes what is waiting, up to drainBatchSize, without waiting; when
// nothing is, it waits for one message, up to drainFetchWait or until ctx
// ends, so a lone signal is not held for the rest of a batch and a stop
// does not wait out the fetch.
//
// The wait is the server's (FetchMaxWait), never ctx's: a pull request the
// client stops reading while the server can still deliver into it parks
// what the server delivers until the consumer's ack wait (30 s) ends. When
// ctx ends first, Fetch returns at once and hands back what still arrives
// for the request (handBack).
func (f jsDrainFetcher) Fetch(ctx context.Context) ([]DrainMessage, error) {
	out, err := collect(f.cons.FetchNoWait(drainBatchSize))
	if len(out) > 0 || err != nil {
		return out, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	mb, err := f.cons.Fetch(1, jetstream.FetchMaxWait(drainFetchWait))
	if err != nil {
		return nil, err
	}
	msgs := mb.Messages()
	for {
		select {
		case m, ok := <-msgs:
			if !ok {
				return out, batchErr(mb)
			}
			out = append(out, m)
		case <-ctx.Done():
			// A message already in out is returned and settled by the
			// caller (Drain.Run processes what a failed fetch delivered).
			go handBack(msgs, f.logger)
			return out, ctx.Err()
		}
	}
}

// handBack naks, for immediate redelivery, every message a pull request
// still yields after its fetch stopped waiting, until the request ends
// (within drainFetchWait and the client's one second of slack). A nak that
// fails (the connection closed at shutdown) leaves the message to the ack
// wait; that is logged.
func handBack(msgs <-chan jetstream.Msg, logger *slog.Logger) {
	for m := range msgs {
		if err := m.Nak(); err != nil && logger != nil {
			logger.Warn("security signal drain: a signal delivered as the drain stopped could not be handed back; it is redelivered after the consumer's ack wait",
				"subject", m.Subject(), "err", err)
		}
	}
}

func collect(mb jetstream.MessageBatch, err error) ([]DrainMessage, error) {
	if err != nil {
		return nil, err
	}
	var out []DrainMessage
	for m := range mb.Messages() {
		out = append(out, m)
	}
	return out, batchErr(mb)
}

// batchErr is the error that ended mb; an expiry or an empty consumer is
// none.
func batchErr(mb jetstream.MessageBatch) error {
	if berr := mb.Error(); berr != nil && !errors.Is(berr, context.DeadlineExceeded) && !errors.Is(berr, jetstream.ErrNoMessages) {
		return berr
	}
	return nil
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
	cfg.Fetch = jsDrainFetcher{cons: cons, logger: logger.With("signal_stream", cfg.Stream.Label)}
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
