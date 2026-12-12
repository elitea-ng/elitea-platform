package auditexport

// A refused credential pauses a sink (ADR-0058 section 6 "A refused
// credential is an outage, not a rejection", story E4.16, issue 2572).
//
// A 401 or a 403 from an intake usually means that a token or a key
// expired. If it counted as a permanent rejection, a credential that expired
// over a weekend would dead-letter every batch. So it is an outage:
//
//   - classification (ClassifyFailure): a receiver status 401 or 403 (the
//     webhook, splunk_hec included, and OTLP over HTTP), a gRPC
//     Unauthenticated or PermissionDenied (OTLP over gRPC), and
//     ErrCredentialRefused from an authenticator (a token request the token
//     endpoint refused) are FailureCredentialRefused. Only a content refusal
//     (a *PermanentError: 400, 413, 422) is permanent. Everything else is
//     transient. The classification reads error types only, so a sink type
//     added later (syslog, OAuth2 tokens) is covered when its errors wrap
//     ErrCredentialRefused or a *ReceiverStatusError;
//   - the pause (SinkHealthRecorder): on the first credential refusal after
//     a success, one conditional UPDATE moves the record from ok to paused
//     (WHERE health = 'ok'), and only the statement that changed the row
//     raises platform.export_degraded, in the same transaction. So two
//     replicas raise once per episode. The cursor does not move: the pipeline
//     never dead-letters a transient failure, and a refused credential is
//     one. The first success clears the pause, and so does any other
//     failure: the receiver accepted the credential and answered something
//     else, so the sink is failing, not paused, and the posture says so;
//   - the back-off (sinkBackoff): between offers of a failing sink the
//     pipeline waits 5 seconds, doubling to a cap (options.max_backoff,
//     default 5 minutes), without limit; it resets on success. A Send in the
//     wait returns errBackingOff without calling the receiver. A paused sink
//     is still offered at the cap, so a rotated credential resumes by itself.
//
// The state is written on a transition only, not per batch: a change of
// health, a change of error class, and last_success_at or last_error_at at
// most once a minute. A credential refusal always runs the conditional
// pause, at the back-off's pace, so a pause another replica ended is made
// again. Each write has its own short deadline: a slow database delays the
// next offer by that deadline at most. The sink table stays off the hot path.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// FailureClass is the class of a failed Send.
type FailureClass string

// The failure classes (the last_error_class column, shared 0386).
const (
	FailureNone              FailureClass = ""
	FailureCredentialRefused FailureClass = "credential_refused"
	FailureTransient         FailureClass = "transient"
	FailurePermanent         FailureClass = "permanent"
)

// The health of a sink record (the health column, shared 0386).
const (
	SinkHealthOK     = "ok"
	SinkHealthPaused = "paused"
)

// ClassifyFailure classifies a Send's error. A hold for an indexer
// acknowledgement and the pipeline's own back-off wait are not failures.
func ClassifyFailure(err error) FailureClass {
	if err == nil || errors.Is(err, ErrAwaitingAck) || errors.Is(err, errBackingOff) {
		return FailureNone
	}
	var permanent *PermanentError
	if errors.As(err, &permanent) {
		return FailurePermanent
	}
	if credentialRefused(err) {
		return FailureCredentialRefused
	}
	return FailureTransient
}

// credentialRefused reports a refused credential: ErrCredentialRefused, a
// receiver status 401 or 403, or a gRPC Unauthenticated or PermissionDenied.
func credentialRefused(err error) bool {
	if errors.Is(err, ErrCredentialRefused) {
		return true
	}
	var receiver *ReceiverStatusError
	if errors.As(err, &receiver) {
		return receiver.Status == http.StatusUnauthorized || receiver.Status == http.StatusForbidden
	}
	if s, ok := status.FromError(err); ok && s != nil {
		return s.Code() == codes.Unauthenticated || s.Code() == codes.PermissionDenied
	}
	return false
}

// The back-off between offers of a failing sink.
const (
	// DefaultSinkBaseBackoff is the first wait after a failure.
	DefaultSinkBaseBackoff = 5 * time.Second
	// DefaultSinkMaxBackoff is the cap (options.max_backoff).
	DefaultSinkMaxBackoff = 5 * time.Minute
	// MinSinkMaxBackoff and MaxSinkMaxBackoff bound options.max_backoff.
	MinSinkMaxBackoff = 5 * time.Second
	MaxSinkMaxBackoff = time.Hour
	// OptionMaxBackoff is the option key of the cap (every sink type).
	OptionMaxBackoff = "max_backoff"
)

// errBackingOff: the sink failed recently and its back-off has not passed.
// Nothing was sent and nothing is settled; the events wait.
var errBackingOff = errors.New("the sink is backing off after a failure; the batch stays pending")

// IsBackingOff reports whether err is the pipeline's back-off wait.
func IsBackingOff(err error) bool { return errors.Is(err, errBackingOff) }

// sinkBackoff is the per-sink back-off of one pipeline.
type sinkBackoff struct {
	base, cap time.Duration
	failures  int
	until     time.Time
}

// wait is the wait after the n-th failure in a row: base doubling, capped.
func (b sinkBackoff) wait(n int) time.Duration {
	d := b.base
	for i := 1; i < n && d < b.cap; i++ {
		d *= 2
	}
	return min(d, b.cap)
}

// checkMaxBackoff validates options.max_backoff: a Go duration from
// MinSinkMaxBackoff to MaxSinkMaxBackoff.
func checkMaxBackoff(options map[string]any) error {
	raw, present := options[OptionMaxBackoff]
	if !present {
		return nil
	}
	if _, err := maxBackoffOf(raw); err != nil {
		return definitionError("options.%s must be a duration from %s to %s", OptionMaxBackoff, MinSinkMaxBackoff, MaxSinkMaxBackoff)
	}
	return nil
}

func maxBackoffOf(raw any) (time.Duration, error) {
	s, ok := raw.(string)
	if !ok {
		return 0, errors.New("not a string")
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < MinSinkMaxBackoff || d > MaxSinkMaxBackoff {
		return 0, errors.New("out of bounds")
	}
	return d, nil
}

// SinkMaxBackoff is the record's back-off cap: options.max_backoff, else
// DefaultSinkMaxBackoff.
func SinkMaxBackoff(options map[string]any) time.Duration {
	if raw, present := options[OptionMaxBackoff]; present {
		if d, err := maxBackoffOf(raw); err == nil {
			return d
		}
	}
	return DefaultSinkMaxBackoff
}

// SinkHealth records the outcome of a sink's offers: the pipeline calls it
// after every Send that reached the receiver.
type SinkHealth interface {
	Observe(ctx context.Context, sink string, class FailureClass, now time.Time)
}

// PauseSignaller raises platform.export_degraded for one pause episode on tx
// (securitysignal.Ingester.IngestExportPause). A refusal wraps
// securitysignal.ErrRejected.
type PauseSignaller func(ctx context.Context, tx pgx.Tx, pause securitysignal.ExportPause) error

// healthWriteEvery bounds the writes of last_success_at and last_error_at
// while the class does not change.
const healthWriteEvery = time.Minute

// healthWriteTimeout bounds one health write: the relay holds the sink lock
// while it runs, so a slow database or a locked sink row never stalls the
// sink for longer.
const healthWriteTimeout = 5 * time.Second

// SinkHealthRecorder writes the health columns of the sink records. Its
// memory is per process: it decides whether a write that changes no health
// is due, never whether a transition happened (the conditional UPDATE does),
// and never skips a credential refusal. The streams of one sink
// may be relayed by different replicas; a success seen by a replica that
// wrote a success less than a minute ago ends another replica's pause at its
// next due write, so a pause can outlive the first success by up to a
// minute in that case.
type SinkHealthRecorder struct {
	DB     TxBeginner
	Signal PauseSignaller
	Logger *slog.Logger

	mu    sync.Mutex
	state map[string]healthMemory
}

type healthMemory struct {
	class   FailureClass
	written time.Time
}

// pauseSinkSQL is the transition ok -> paused ($1 name, $2 time). It returns
// the row only when it changed it: the dedupe of the signal.
const pauseSinkSQL = `
UPDATE elitea_runtime.audit_export_sinks
   SET health = 'paused', paused_reason = 'credential_refused', paused_since = $2,
       last_error_class = 'credential_refused', last_error_at = $2
 WHERE name = $1 AND health = 'ok'
RETURNING id::text, type, paused_since`

// recordErrorSQL records a failure class ($1 name, $2 class, $3 time). A
// failure that is not a credential refusal ends a pause: the receiver took
// the credential and answered something else.
const recordErrorSQL = `
UPDATE elitea_runtime.audit_export_sinks
   SET last_error_class = $2, last_error_at = $3,
       health = 'ok', paused_reason = NULL, paused_since = NULL
 WHERE name = $1`

// recordRefusalSQL records a credential refusal of a sink that is already
// paused ($1 name, $2 time).
const recordRefusalSQL = `
UPDATE elitea_runtime.audit_export_sinks
   SET last_error_class = 'credential_refused', last_error_at = $2
 WHERE name = $1`

// recordSuccessSQL records a delivery and ends a pause ($1 name, $2 time).
const recordSuccessSQL = `
UPDATE elitea_runtime.audit_export_sinks
   SET health = 'ok', paused_reason = NULL, paused_since = NULL, last_success_at = $2
 WHERE name = $1`

// Observe implements SinkHealth. A failure to write is logged: the health
// is a report, never a reason to hold a delivery.
func (r *SinkHealthRecorder) Observe(ctx context.Context, sink string, class FailureClass, now time.Time) {
	if r == nil || r.DB == nil {
		return
	}
	r.mu.Lock()
	if r.state == nil {
		r.state = map[string]healthMemory{}
	}
	mem, seen := r.state[sink]
	due := !seen || mem.class != class || now.Sub(mem.written) >= healthWriteEvery ||
		class == FailureCredentialRefused
	r.mu.Unlock()
	if !due {
		return
	}
	var err error
	wrote := true
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), healthWriteTimeout)
	defer cancel()
	switch class {
	case FailureNone:
		err = r.exec(ctx, recordSuccessSQL, sink, now)
	case FailureCredentialRefused:
		wrote, err = r.pause(ctx, sink, now)
	default:
		err = r.exec(ctx, recordErrorSQL, sink, string(class), now)
	}
	if err != nil {
		r.logger().Warn("auditexport: the sink health could not be recorded; retried on the next offer",
			"sink", sink, "class", string(class), "err", err)
		return
	}
	if !wrote {
		return
	}
	r.mu.Lock()
	r.state[sink] = healthMemory{class: class, written: now}
	r.mu.Unlock()
}

func (r *SinkHealthRecorder) exec(ctx context.Context, sql string, args ...any) error {
	return pgx.BeginFunc(ctx, r.DB, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	})
}

// pause runs the transition and, when this statement made it, raises the
// signal in the same transaction. A signal the ingester refuses is counted
// there and the pause commits; any other signal failure rolls the
// transition back, so the next offer tries both again. wrote reports a
// write: false for a sink already paused whose refusal time is not due.
func (r *SinkHealthRecorder) pause(ctx context.Context, sink string, now time.Time) (wrote bool, _ error) {
	wrote = true
	err := pgx.BeginFunc(ctx, r.DB, func(tx pgx.Tx) error {
		var p securitysignal.ExportPause
		err := tx.QueryRow(ctx, pauseSinkSQL, sink, now).Scan(&p.SinkID, &p.SinkType, &p.Since)
		if errors.Is(err, pgx.ErrNoRows) {
			// Already paused (this episode's signal is raised), or no
			// record: record the time only, and only once a minute.
			if !r.refusalDue(sink, now) {
				wrote = false
				return nil
			}
			_, err = tx.Exec(ctx, recordRefusalSQL, sink, now)
			return err
		}
		if err != nil {
			return err
		}
		p.Sink = sink
		r.logger().Error("auditexport: the receiver refused the export credential; the sink is paused, its events wait and it retries with a capped back-off. Rotate the credential to resume",
			"sink", sink, "type", p.SinkType)
		if r.Signal == nil {
			r.logger().Error("auditexport: platform.export_degraded for a paused sink is not raised: the signal ingester is not installed", "sink", sink)
			return nil
		}
		if err := r.Signal(ctx, tx, p); err != nil && !errors.Is(err, securitysignal.ErrRejected) {
			return fmt.Errorf("raise platform.export_degraded for the paused sink: %w", err)
		}
		return nil
	})
	return wrote, err
}

// refusalDue reports whether last_error_at of a paused sink is due: the
// class did not change, so once a minute.
func (r *SinkHealthRecorder) refusalDue(sink string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	mem, seen := r.state[sink]
	return !seen || mem.class != FailureCredentialRefused || now.Sub(mem.written) >= healthWriteEvery
}

func (r *SinkHealthRecorder) logger() *slog.Logger {
	if r.Logger == nil {
		return slog.Default()
	}
	return r.Logger
}
