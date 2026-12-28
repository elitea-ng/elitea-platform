// Package securitysignalclient is the reporter side of
// elitea.security.v1.SecuritySignalService (ADR-0058 section 4, story
// E2.4a, issue #2360): the client the sub-application host (E2.4d #2363,
// E3.5c #2375) and the scheduler (E3.12 #2386) use to hand their security
// signals to elitea-main, the only writer of the signal ledger.
//
// It never blocks its caller. Report puts the signal on a bounded in-memory
// queue and returns at once; one goroutine sends batches with a deadline per
// call and a bounded number of attempts with backoff. A signal that cannot
// be queued (the queue is full, the client is closed) or delivered (Main
// refused it, or every attempt failed) is dropped and counted on
// elitea_security_signal_report_dropped_total, label reason. A process that
// cannot reach Main never fails a request or a job because of it.
//
// The client holds only facts: identifiers, enumerations, labels and counts
// (the request has no free-text field). Callers must not put a secret, a
// certificate, a token or caller-supplied metadata in a label.
package securitysignalclient

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	securityv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/security/v1"
)

// Reasons of the drop counter (a closed set).
const (
	// ReasonQueueFull: the queue was full when Report was called.
	ReasonQueueFull = "queue_full"
	// ReasonClosed: Report was called after Close.
	ReasonClosed = "closed"
	// ReasonRefused: Main refused the caller (Unauthenticated,
	// PermissionDenied, Unimplemented: the identity is not on
	// ELITEA_SECURITY_SIGNAL_CLIENTS or the service is off).
	ReasonRefused = "refused"
	// ReasonInvalid: Main refused the signal itself (InvalidArgument).
	ReasonInvalid = "invalid"
	// ReasonUnavailable: every attempt failed with a retryable answer or
	// timed out.
	ReasonUnavailable = "unavailable"
)

// MetricDropped is the drop counter; the Prometheus exporter writes it as
// elitea_security_signal_report_dropped_total.
const MetricDropped = "elitea.security_signal.report.dropped"

// maxBatch is the service's bound on one request.
const maxBatch = 100

// Signal is one signal as the reporter knows it. The bounds are the
// service's (libs/proto/elitea/security/v1/security_signal.proto); Main
// checks them and refuses the request otherwise.
type Signal struct {
	// EventID is a UUID; empty means the client mints one. A retry of the
	// same Signal value keeps its id, so Main stores it once.
	EventID     string
	Type        string
	Disposition string
	// OccurredAt is when it happened; zero means now.
	OccurredAt time.Time
	// ProjectID is the project of the reporter's own call, the zero value for none.
	ProjectID objectids.ProjectID
	// ActorUserID is the person the signal is about, the zero value for none.
	ActorUserID objectids.UserID
	Labels      []string
	// ClientKey is the client key (access.* types only).
	ClientKey string
	// Count above 1 makes the signal a summary since FirstSeen.
	Count     int64
	FirstSeen time.Time
}

// Config builds a Client.
type Config struct {
	// Client is the generated service client over an mTLS connection to
	// Main's platform listener.
	Client securityv1.SecuritySignalServiceClient
	// QueueSize bounds the signals waiting to be sent; default 1024.
	QueueSize int
	// BatchSize is the most signals one request carries; default and
	// maximum 100.
	BatchSize int
	// CallTimeout is the deadline of one call; default 5s.
	CallTimeout time.Duration
	// MaxAttempts bounds the attempts of one batch; default 3.
	MaxAttempts int
	// Backoff is the wait before the second attempt, doubled after each
	// failure; default 200ms.
	Backoff time.Duration
	// Meter may be nil for the global meter; Logger may be nil.
	Meter  metric.Meter
	Logger *slog.Logger
}

// Client reports signals asynchronously. Its methods are safe for
// concurrent use.
type Client struct {
	cfg     Config
	queue   chan *securityv1.ReportedSignalV1
	dropped metric.Int64Counter
	counts  sync.Map // reason -> *atomic.Int64
	logger  *slog.Logger

	closeOnce sync.Once
	closing   chan struct{}
	done      chan struct{}
	mu        sync.RWMutex // guards closed against Report's send
	closed    bool
	now       func() time.Time
}

// New builds a client and starts its sender.
func New(cfg Config) (*Client, error) {
	if cfg.Client == nil {
		return nil, errors.New("securitysignalclient: a service client is required")
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = 1024
	}
	if cfg.BatchSize <= 0 || cfg.BatchSize > maxBatch {
		cfg.BatchSize = maxBatch
	}
	if cfg.CallTimeout <= 0 {
		cfg.CallTimeout = 5 * time.Second
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 3
	}
	if cfg.Backoff <= 0 {
		cfg.Backoff = 200 * time.Millisecond
	}
	if cfg.Meter == nil {
		cfg.Meter = otel.Meter("securitysignalclient")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	counter, err := cfg.Meter.Int64Counter(MetricDropped,
		metric.WithDescription("Security signals the reporter dropped before Main stored them, by reason."))
	if err != nil {
		counter = nil
	}
	c := &Client{
		cfg: cfg, queue: make(chan *securityv1.ReportedSignalV1, cfg.QueueSize), dropped: counter, logger: logger,
		closing: make(chan struct{}), done: make(chan struct{}), now: time.Now,
	}
	go c.run()
	return c, nil
}

// Report queues a signal and returns at once: true when it was queued,
// false when it was dropped (counted). It never waits for Main.
func (c *Client) Report(s Signal) bool {
	msg := c.toProto(s)
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.closed {
		c.drop(ReasonClosed, 1)
		return false
	}
	select {
	case c.queue <- msg:
		return true
	default:
		c.drop(ReasonQueueFull, 1)
		return false
	}
}

// Dropped is how many signals were dropped for reason (tests and health).
func (c *Client) Dropped(reason string) int64 {
	if v, ok := c.counts.Load(reason); ok {
		return v.(*atomic.Int64).Load()
	}
	return 0
}

// Close stops accepting signals and waits until what is queued has been
// sent (one attempt per batch, no backoff) or ctx ends. The sender finishes
// the queue in the background after ctx ends; each batch is still bounded by
// CallTimeout.
func (c *Client) Close(ctx context.Context) error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		close(c.closing)
	})
	select {
	case <-c.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) drop(reason string, n int) {
	if n <= 0 {
		return
	}
	v, _ := c.counts.LoadOrStore(reason, new(atomic.Int64))
	v.(*atomic.Int64).Add(int64(n))
	if c.dropped != nil {
		c.dropped.Add(context.Background(), int64(n), metric.WithAttributes(attribute.String("reason", reason)))
	}
}

// run sends batches until Close; after Close it drains the queue once, with
// a bounded context per call, and drops nothing it could still send.
func (c *Client) run() {
	defer close(c.done)
	// A fresh slice per batch: a request is never changed after it is sent.
	for {
		select {
		case msg := <-c.queue:
			batch := append(make([]*securityv1.ReportedSignalV1, 0, c.cfg.BatchSize), msg)
			c.send(c.fill(batch), false)
		case <-c.closing:
			for {
				batch := c.fill(make([]*securityv1.ReportedSignalV1, 0, c.cfg.BatchSize))
				if len(batch) == 0 {
					return
				}
				c.send(batch, true)
			}
		}
	}
}

// fill takes queued signals without waiting, up to the batch size.
func (c *Client) fill(batch []*securityv1.ReportedSignalV1) []*securityv1.ReportedSignalV1 {
	for len(batch) < c.cfg.BatchSize {
		select {
		case msg := <-c.queue:
			batch = append(batch, msg)
		default:
			return batch
		}
	}
	return batch
}

// send delivers one batch with bounded attempts. closing: the client is
// closing, so the backoff is skipped after the first failure.
func (c *Client) send(batch []*securityv1.ReportedSignalV1, closing bool) {
	wait := c.cfg.Backoff
	for attempt := 1; ; attempt++ {
		code := c.call(batch)
		switch code {
		case codes.OK:
			return
		case codes.InvalidArgument:
			// The service refuses a whole batch for one bad signal: send
			// each half again (with the same bounded attempts), so only the
			// bad signal is lost, in about log2(batch) extra calls per bad
			// signal.
			if len(batch) > 1 {
				half := len(batch) / 2
				c.send(batch[:half], closing)
				c.send(batch[half:], closing)
				return
			}
			c.drop(ReasonInvalid, 1)
			return
		case codes.Unauthenticated, codes.PermissionDenied, codes.Unimplemented:
			c.drop(ReasonRefused, len(batch))
			return
		}
		if attempt >= c.cfg.MaxAttempts || closing {
			c.drop(ReasonUnavailable, len(batch))
			c.logger.Warn("security signal report not delivered; dropped", "signals", len(batch), "code", code.String())
			return
		}
		select {
		case <-time.After(wait):
		case <-c.closing:
			closing = true
		}
		wait *= 2
	}
}

func (c *Client) call(batch []*securityv1.ReportedSignalV1) codes.Code {
	ctx, cancel := context.WithTimeout(context.Background(), c.cfg.CallTimeout)
	defer cancel()
	_, err := c.cfg.Client.Report(ctx, &securityv1.ReportRequestV1{Signals: batch})
	if err == nil {
		return codes.OK
	}
	if ctx.Err() != nil {
		return codes.DeadlineExceeded
	}
	return status.Code(err)
}

func (c *Client) toProto(s Signal) *securityv1.ReportedSignalV1 {
	if s.EventID == "" {
		s.EventID = newEventID()
	}
	if s.OccurredAt.IsZero() {
		s.OccurredAt = c.now()
	}
	msg := &securityv1.ReportedSignalV1{
		EventId: s.EventID, Type: s.Type, Disposition: s.Disposition,
		OccurredAtUnixMs: s.OccurredAt.UnixMilli(), ProjectId: optionalProject(s.ProjectID), ActorUserId: optionalUser(s.ActorUserID),
		Labels: append([]string(nil), s.Labels...), ClientKey: s.ClientKey,
	}
	if s.Count > 1 {
		// A summary without its first occurrence, or one that starts after
		// it ends, starts when it ends: Main would refuse it otherwise.
		first := s.FirstSeen
		if first.IsZero() || first.After(s.OccurredAt) {
			first = s.OccurredAt
		}
		msg.Count = s.Count
		msg.FirstSeenUnixMs = first.UnixMilli()
	}
	return msg
}

// newEventID is a random (version 4) UUID.
func newEventID() string {
	var b [16]byte
	// crypto/rand.Read never returns an error (Go 1.24+): it aborts the
	// process instead.
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// optionalUser is the canonical text of a person, or empty text for none.
func optionalUser(id objectids.UserID) string {
	if id.IsZero() {
		return ""
	}
	return id.String()
}

// optionalProject is the canonical text of a project, or empty text for none:
// the platform partition.
func optionalProject(id objectids.ProjectID) string {
	if id.IsZero() {
		return ""
	}
	return id.String()
}
