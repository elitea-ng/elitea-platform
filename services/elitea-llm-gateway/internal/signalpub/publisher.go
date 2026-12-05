package signalpub

// The asynchronous publisher of the gateway's security signals (ADR-0058
// section 4, story E1.4a, issue #2345).
//
// Every publish is asynchronous, also for a block: the refusal path must
// have no timing that depends on the signal. Publish is a non-blocking
// channel send and takes no lock a worker holds. A fixed number of workers
// take the signals from a bounded buffer, fill the application id of the
// execution (policy.AgentResolver, cached, off the request path), encode,
// sign (Signer, E1.3 #2344) and publish once with Nats-Msg-Id = event id.
//
// What is counted, per signal type in memory and on /metrics:
//   - gateway_security_signal_dropped_total: the buffer was full (the NEW
//     signal is dropped; the queued ones are kept), or the signal failed its
//     grammar (an empty event id included), or the publisher was stopped;
//   - gateway_security_signal_publish_failed_total{type,stream} (labelled by
//     the closed set internal/metrics.SignalTypes, E1.10a #2351, and the
//     stream the type routes to, signal or volume, E1.20a #2569): the
//     publish was refused
//     (a full stream, no permission), failed (no connection, a timeout), or
//     nothing was published because signing is off (elitea-main refuses an
//     unsigned message).
//
// Two queues, one per stream (ADR-0058 E1.20a, #2569; found by E1.21,
// #2654): a signal for the volume stream (resource.*, access.authn_*) waits
// in its own bounded queue, so a flood of rate-limit refusals fills that
// queue and is dropped and counted there, and never takes the room of a
// detection bound for the signal stream. The workers take the signal
// stream's queue first. Each queue holds BufferSize signals.
//
// There is no retry (owner decision 2026-12-04): a full stream does not
// drain within a retry window, and reconcile (E1.9a, #2350) backfills every
// signal that has a table row. For the three types with none
// (content.provider_refusal, edge identity refusals, gateway egress
// refusals) the failure counter by type is the only record; elitea-main
// reads it (E1.10c, #2651).

import (
	"context"
	"encoding/json"
	"errors"
	"expvar"
	"log/slog"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/policy"
)

const (
	// BufferSize bounds each of the two queues (owner decision 2026-12-04;
	// one queue per stream since #2654). A signal is about 1 KB encoded, so
	// a full queue holds about 4 MB, both about 8 MB: large enough
	// for a burst of blocks (the request log's buffer has the same bound),
	// small enough to stay memory-bounded when NATS is slow or away.
	BufferSize = 4096
	// volumeTurnAfter is the most signal-stream items a worker publishes in
	// a row while volume signals wait; then one volume signal goes (#2654).
	volumeTurnAfter = 16
	// Workers is the number of publishing goroutines. A publish waits for
	// the stream's acknowledgement (about a millisecond on a healthy
	// server), so two workers carry several thousand signals a second, and
	// one slow publish does not stall the queue.
	Workers = 2
	// PublishTimeout bounds one publish.
	PublishTimeout = 2 * time.Second
	// resolveTimeout bounds the agent lookup of one signal. The lookup runs
	// on the publishing workers and is optional (elitea-main attributes by
	// execution id at ingest), so it is short: a slow database must not
	// throttle publishing until the buffer drops signals. A cache hit is
	// immediate; a miss past the bound publishes with no application id.
	resolveTimeout = 150 * time.Millisecond
	// maxTypes bounds the per-type tables; past it a type is counted as
	// otherType. The taxonomy has fewer than a hundred types.
	maxTypes  = 256
	otherType = "other"
)

// Metric names on /metrics: the plain dropped counter and the labelled
// publish-failure family (internal/metrics.SignalPublishFailed).
const (
	MetricDropped       = "gateway_security_signal_dropped_total"
	MetricPublishFailed = "gateway_security_signal_publish_failed_total"
)

var droppedTotal = expvar.NewInt(MetricDropped)

// Reasons of a dropped or failed signal, the keys of Counts.
const (
	ReasonBufferFull = "buffer_full"
	ReasonInvalid    = "invalid"
	ReasonStopped    = "stopped"
	ReasonSigningOff = "signing_off"
	ReasonNoNATS     = "no_connection"
	ReasonRefused    = "refused"
	ReasonError      = "error"
)

// Transport publishes one signed message on JetStream and waits for its
// acknowledgement. The gateway's NATS client implements it.
type Transport interface {
	PublishSignal(ctx context.Context, msg *nats.Msg) error
}

// AgentResolver resolves the agent of an execution; the zero AgentRef when
// there is none or it cannot be read (policy.AgentResolver).
type AgentResolver interface {
	Resolve(ctx context.Context, executionID string) policy.AgentRef
}

// Config builds a Publisher.
type Config struct {
	// Signer signs each message; off (or nil) means nothing is published.
	Signer *Signer
	// Transport returns the current NATS transport, or nil while there is
	// none (the gateway dials NATS again after a failed first dial).
	Transport func() Transport
	// Resolver fills the application id; nil leaves it empty.
	Resolver AgentResolver
	Logger   *slog.Logger
	// BufferSize and Workers default to the constants; tests set them.
	BufferSize int
	Workers    int
	// PublishTimeout defaults to the constant.
	PublishTimeout time.Duration
}

// Publisher is the non-blocking front of the signal stream. A nil
// *Publisher is a working no-op (no NATS, or no key at start).
type Publisher struct {
	// queue is the signal stream's queue, volume the volume stream's.
	queue    chan Signal
	volume   chan Signal
	signer   *Signer
	trans    func() Transport
	resolver AgentResolver
	logger   *slog.Logger
	timeout  time.Duration

	// gate orders Publish's check-and-send against Stop: once Stop holds
	// it, no Publish can still put a signal on the queue after the workers
	// drained it, so every signal is published or counted.
	gate     sync.RWMutex
	stopping bool
	// abort is set when Stop's context ends: the workers drop what is left.
	abort    atomic.Bool
	stopOnce sync.Once
	done     chan struct{}
	wg       sync.WaitGroup

	mu        sync.Mutex
	dropped   map[string]map[string]int64 // type -> reason -> count
	failed    map[string]map[string]int64
	published atomic.Int64
	lastLog   time.Time
}

// NewPublisher starts the workers.
func NewPublisher(cfg Config) *Publisher {
	if cfg.BufferSize <= 0 {
		cfg.BufferSize = BufferSize
	}
	if cfg.Workers <= 0 {
		cfg.Workers = Workers
	}
	if cfg.PublishTimeout <= 0 {
		cfg.PublishTimeout = PublishTimeout
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Transport == nil {
		cfg.Transport = func() Transport { return nil }
	}
	p := &Publisher{
		queue: make(chan Signal, cfg.BufferSize), volume: make(chan Signal, cfg.BufferSize), signer: cfg.Signer, trans: cfg.Transport,
		resolver: cfg.Resolver, logger: cfg.Logger, timeout: cfg.PublishTimeout,
		done:    make(chan struct{}),
		dropped: map[string]map[string]int64{}, failed: map[string]map[string]int64{},
	}
	for range cfg.Workers {
		p.wg.Add(1)
		go p.work()
	}
	return p
}

// Publish queues one signal. It never blocks and never returns an error: a
// full buffer drops the signal and counts it.
func (p *Publisher) Publish(s Signal) {
	if p == nil {
		return
	}
	p.gate.RLock()
	defer p.gate.RUnlock()
	if p.stopping {
		p.drop(s.Type, ReasonStopped)
		return
	}
	q := p.queue
	if s.Type.Stream() == natsconn.SecuritySignalVolumeStreamLabel {
		q = p.volume
	}
	select {
	case q <- s:
	default:
		p.drop(s.Type, ReasonBufferFull)
	}
}

// Stop stops taking signals, publishes what is queued until ctx ends, and
// returns when the workers have stopped. What is still queued when ctx ends
// is dropped and counted.
func (p *Publisher) Stop(ctx context.Context) {
	if p == nil {
		return
	}
	p.gate.Lock()
	p.stopping = true
	p.gate.Unlock()
	p.stopOnce.Do(func() { close(p.done) })
	finished := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(finished)
	}()
	select {
	case <-finished:
	case <-ctx.Done():
		p.abort.Store(true)
		<-finished
	}
}

func (p *Publisher) work() {
	defer p.wg.Done()
	// burst counts the signal-stream items taken in a row while the volume
	// queue waited: after volumeTurnAfter of them, one volume item goes
	// first, so a busy detection queue never starves the volume stream.
	burst := 0
	for {
		// The signal stream's queue first: a detection never waits behind
		// queued volume signals, except for one volume item after each
		// burst of volumeTurnAfter.
		if burst >= volumeTurnAfter {
			burst = 0
			select {
			case s := <-p.volume:
				p.handle(s)
				continue
			default:
			}
		}
		select {
		case s := <-p.queue:
			if len(p.volume) > 0 {
				burst++
			} else {
				burst = 0
			}
			p.handle(s)
			continue
		default:
		}
		burst = 0
		select {
		case s := <-p.queue:
			p.handle(s)
		case s := <-p.volume:
			p.handle(s)
		case <-p.done:
			for {
				select {
				case s := <-p.queue:
					p.handle(s)
				case s := <-p.volume:
					p.handle(s)
				default:
					return
				}
			}
		}
	}
}

// handle publishes one signal, or drops it once Stop's context has ended.
func (p *Publisher) handle(s Signal) {
	if p.abort.Load() {
		p.drop(s.Type, ReasonStopped)
		return
	}
	p.publish(s)
}

// publish handles one signal on a worker.
func (p *Publisher) publish(s Signal) {
	if err := s.Validate(); err != nil {
		p.drop(s.Type, ReasonInvalid)
		return
	}
	if !p.signer.On() {
		// Signing is off: elitea-main would refuse the message, so it is
		// not published, and the agent lookup is not spent on it.
		p.signer.count(idxKeyMissing)
		p.fail(s.Type, ReasonSigningOff)
		return
	}
	if s.ApplicationID == 0 && s.ExecutionID != "" && p.resolver != nil {
		ctx, cancel := context.WithTimeout(context.Background(), resolveTimeout)
		// An unresolved agent leaves the field empty: elitea-main still
		// attributes by execution id at ingest.
		if ref := p.resolver.Resolve(ctx, string(s.ExecutionID)); ref.Known() {
			s.ApplicationID = ref.ApplicationID
		}
		cancel()
	}
	body, err := json.Marshal(s)
	if err != nil {
		p.drop(s.Type, ReasonInvalid)
		return
	}
	msg := &nats.Msg{Subject: s.Type.Subject(), Data: body, Header: nats.Header{}}
	msg.Header.Set(HeaderEventID, string(s.EventID))
	if err := p.signer.Sign(msg); err != nil {
		if errors.Is(err, ErrSigningOff) {
			// The key went away after the check above.
			p.fail(s.Type, ReasonSigningOff)
		} else {
			// ErrBadMessage: Validate guards the subject and the event id,
			// so this is a signal that does not fit its format.
			p.drop(s.Type, ReasonInvalid)
		}
		return
	}
	t := p.trans()
	if t == nil {
		p.fail(s.Type, ReasonNoNATS)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
	err = t.PublishSignal(ctx, msg)
	cancel()
	if err != nil {
		reason := ReasonError
		var apiErr *jetstream.APIError
		if errors.As(err, &apiErr) {
			// The server answered and refused: a full stream (discard new),
			// no stream for the subject, a permission refusal.
			reason = ReasonRefused
		}
		p.fail(s.Type, reason)
		p.logFailure(s, reason, err)
		return
	}
	p.published.Add(1)
}

// logFailure writes at most one line a minute: the type and the reason,
// never the body.
func (p *Publisher) logFailure(s Signal, reason string, err error) {
	p.mu.Lock()
	now := time.Now()
	due := p.lastLog.IsZero() || now.Sub(p.lastLog) >= time.Minute
	if due {
		p.lastLog = now
	}
	p.mu.Unlock()
	if due {
		p.logger.Warn("security signal not published (one line a minute; gateway_security_signal_publish_failed_total counts every one)",
			"type", string(s.Type), "reason", reason, "err", err)
	}
}

func (p *Publisher) drop(t Type, reason string) {
	droppedTotal.Add(1)
	p.count(p.dropped, t, reason)
}

func (p *Publisher) fail(t Type, reason string) {
	metrics.IncSignalPublishFailed(string(t))
	p.count(p.failed, t, reason)
}

func (p *Publisher) count(table map[string]map[string]int64, t Type, reason string) {
	key := string(t)
	if !typePattern.MatchString(key) {
		key = otherType
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	byReason, ok := table[key]
	if !ok {
		if len(table) >= maxTypes {
			key = otherType
			byReason = table[key]
		}
		if byReason == nil {
			byReason = map[string]int64{}
			table[key] = byReason
		}
	}
	byReason[reason]++
}

// Count is one row of the per-type counts.
type Count struct {
	Type   string
	Reason string
	N      int64
}

// Dropped is the signals dropped before publishing, by type and reason.
func (p *Publisher) Dropped() []Count {
	return p.snapshot(func() map[string]map[string]int64 { return p.dropped })
}

// Failed is the signals not published, by type and reason.
func (p *Publisher) Failed() []Count {
	return p.snapshot(func() map[string]map[string]int64 { return p.failed })
}

// Published is the number of signals the stream acknowledged.
func (p *Publisher) Published() int64 {
	if p == nil {
		return 0
	}
	return p.published.Load()
}

func (p *Publisher) snapshot(table func() map[string]map[string]int64) []Count {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []Count
	for t, byReason := range table() {
		for r, n := range byReason {
			out = append(out, Count{Type: t, Reason: r, N: n})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Type != out[j].Type {
			return out[i].Type < out[j].Type
		}
		return out[i].Reason < out[j].Reason
	})
	return out
}
