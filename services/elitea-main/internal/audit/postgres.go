package audit

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// insertSQL writes one row. Column order is the table's own
// (services/elitea-main/internal/infra/db/migrations/001_initial.sql:149).
//
// The columns this service does not produce — tool_name, model_name,
// input_tokens, output_tokens, llm_cost, token_source, cost_source — are left
// out of the statement entirely rather than bound to NULL, so adding one later
// is a change to this list and not a silent behaviour change somewhere else.
//
// user_email is not written (ADR-0058 E11.1b, issue 2709): a person is named
// by user_id, and the readers resolve the account's current email. A caller
// that is not a user is named by actor_label (shared 0336), which the chain
// form v3 hashes.
const insertSQL = `
INSERT INTO centry.audit_events
    (timestamp, user_id, actor_label, project_id, event_type, action,
     http_method, http_route, status_code, duration_ms, is_error,
     entity_type, entity_id, entity_name, trace_id, span_id, parent_span_id,
     acting_roles, elevation_id, credential_kind, central_override,
     reason_code, reason, reason_missing, elevation_flagged)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17,
        $18, $19::text::uuid, $20, $21, $22, $23, $24, $25)`

// insertWithCredentialFormatSQL is insertSQL plus credential_format (shared
// 0375, issue 2961), for the one event that carries it: a request a
// legacy-format personal access token authenticated under
// ELITEA_PAT_LEGACY_FORMAT=warn. Every other row keeps the statement that
// names no 0375 column, so it writes as before on any table. The column is
// in no canonical form of the chain.
const insertWithCredentialFormatSQL = `
INSERT INTO centry.audit_events
    (timestamp, user_id, actor_label, project_id, event_type, action,
     http_method, http_route, status_code, duration_ms, is_error,
     entity_type, entity_id, entity_name, trace_id, span_id, parent_span_id,
     acting_roles, elevation_id, credential_kind, central_override,
     reason_code, reason, reason_missing, elevation_flagged, credential_format)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17,
        $18, $19::text::uuid, $20, $21, $22, $23, $24, $25, $26)`

// insertAgenticSQL is insertWithCredentialFormatSQL plus the eight columns of
// shared 0399 (ADR-0064 F.3, issue 3806), for the rows an agent made. Every
// other row keeps a statement that names no 0399 column, so a replica that
// runs before the migration is applied (a rolling upgrade) still writes
// every row it writes today. An agentic row itself needs 0399 applied: it
// fails its batch otherwise, so no producer may record one before the
// migration is applied (nothing does yet). credential_format is bound too (NULL when the
// row carries none), so there is one statement for a row of both kinds.
const insertAgenticSQL = `
INSERT INTO centry.audit_events
    (timestamp, user_id, actor_label, project_id, event_type, action,
     http_method, http_route, status_code, duration_ms, is_error,
     entity_type, entity_id, entity_name, trace_id, span_id, parent_span_id,
     acting_roles, elevation_id, credential_kind, central_override,
     reason_code, reason, reason_missing, elevation_flagged, credential_format,
     via, mcp_client, tool, plan_id, approval_id, critical_apply,
     conversation_id, turn_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17,
        $18, $19::text::uuid, $20, $21, $22, $23, $24, $25, $26,
        $27, $28, $29, $30, $31, $32, $33, $34)`

// insertGUIDSQL is the row of a project that is named by its GUID (ADR-0068,
// shared 0432): the statement of an agentic row with project_guid in place of
// project_id, and with entity_guid. A row that names an entity by GUID but no
// project uses it too. One statement serves every kind of row after the switch, so the
// columns of 0375, 0399 and 0432 are all named (NULL when the row has none).
const insertGUIDSQL = `
INSERT INTO centry.audit_events
    (timestamp, user_id, actor_label, project_guid, event_type, action,
     http_method, http_route, status_code, duration_ms, is_error,
     entity_type, entity_id, entity_name, trace_id, span_id, parent_span_id,
     acting_roles, elevation_id, credential_kind, central_override,
     reason_code, reason, reason_missing, elevation_flagged, credential_format,
     via, mcp_client, tool, plan_id, approval_id, critical_apply,
     conversation_id, turn_id, entity_guid, user_guid)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17,
        $18, $19::text::uuid, $20, $21, $22, $23, $24, $25, $26,
        $27, $28, $29, $30, $31, $32, $33, $34, $35, $36)`

// Column widths from the same migration. A value longer than its column makes
// PostgreSQL refuse the INSERT with 22001, which would lose the row — and,
// batched, every row batched with it. Legacy truncated for the same reason
// (`str(action)[:512]` in audit_processor.py `_build_event`).
const (
	maxEventType  = 32
	maxAction     = 512
	maxHTTPMethod = 10
	maxHTTPRoute  = 512
	maxActorLabel = 256
	// The widths of shared 0399.
	maxMCPClient      = 128
	maxTool           = 128
	maxPlanID         = 64
	maxApprovalID     = 64
	maxConversationID = 128
	maxTurnID         = 128
	maxEntityType     = 32
	maxEntityName     = 256
	maxTraceID        = 32
	maxSpanID         = 16
	maxParentSpanID   = 16
	// reason_code and reason are text columns; the bounds keep one caller's
	// reason from growing a row without limit (R3.8 validates its own).
	maxReasonCode = 128
	maxReason     = 2048
)

// Tuning. These are the shape of the back pressure, so they are named.
const (
	// defaultQueueSize bounds the memory an audit backlog may consume. At the
	// policy in internal/api/middleware/audit.go — administrative and
	// security-relevant mutations only — a busy platform produces single-digit
	// events per second, so 2048 is minutes of backlog, not milliseconds.
	defaultQueueSize = 2048
	// defaultBatchSize caps one round trip. Larger batches amortise better but
	// widen the window in which a crash loses unwritten rows.
	defaultBatchSize = 64
	// defaultFlushInterval bounds how long a lone event waits for company. It
	// also bounds how stale the Audit Trail page can be, which is why it is
	// sub-second: an admin who suspends a user and reloads the trail should see
	// the row.
	defaultFlushInterval = 250 * time.Millisecond
	// defaultWriteTimeout bounds one batch write. A hung pool must not wedge
	// the worker forever; the events are dropped, loudly, and the worker
	// carries on.
	defaultWriteTimeout = 5 * time.Second
	// dropReportInterval rate-limits the "events were dropped" line. Drops are
	// never silent, but a per-drop log during an outage would itself be a
	// denial of service against the log pipeline.
	dropReportInterval = 30 * time.Second
)

// metricRowsDropped counts the rows the recorder could not persist (ADR-0058
// E11.7, issue 3370). The Prometheus exporter writes it as
// elitea_audit_rows_dropped_total{reason}. The label is the reason only,
// never row content, a user or a route.
const metricRowsDropped = "elitea.audit.rows_dropped"

// Reasons of the dropped counter. A closed set: a dashboard can alert on the
// sum and break it down without a label explosion.
const (
	// dropReasonQueueFull: the in-memory queue was full when Record ran.
	dropReasonQueueFull = "queue_full"
	// dropReasonWriteFailed: the batch write failed with an error that is
	// not retried (every error except a changed cached plan).
	dropReasonWriteFailed = "write_failed"
	// dropReasonRetryFailed: the batch failed with a changed cached plan
	// and its one resend failed too.
	dropReasonRetryFailed = "retry_failed"
	// dropReasonClosed: Record ran after Close, when no worker writes.
	dropReasonClosed = "closed"
)

// sqlstateCachedPlanChanged is PostgreSQL's feature_not_supported, raised as
// "cached plan must not change result type" when a statement prepared on a
// connection meets a table whose column type changed since (a migration such
// as shared 0336 while this replica kept its connections). pgx v5 evicts the
// batch's statements from the connection's cache on any batch error
// (batch.go, invalidateCachesOnBatchResultsError), so a resend prepares them
// again and succeeds. A batch is one implicit transaction (one Sync), so the
// failed attempt stored no row and the resend cannot duplicate one.
const sqlstateCachedPlanChanged = "0A000"

// batchSender is the part of *pgxpool.Pool the writer uses; a test fakes it.
type batchSender interface {
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// newRowsDropped creates the dropped-rows counter on meter. A meter that
// refuses it yields nil: the counter is evidence, never a reason to stop
// recording, and Dropped() and the log keep counting.
func newRowsDropped(meter metric.Meter) metric.Int64Counter {
	counter, err := meter.Int64Counter(metricRowsDropped,
		metric.WithDescription("Admin audit rows the background writer could not persist, by reason (queue_full, write_failed, retry_failed, closed). Non-zero means the Audit Trail has holes."))
	if err != nil {
		return nil
	}
	// Every reason's series exists at 0 from the start: an alert on
	// increase() sees the first loss, which it would not for a series that
	// first appears already non-zero.
	for _, reason := range dropReasons {
		counter.Add(context.Background(), 0, metric.WithAttributes(attribute.String("reason", reason)))
	}
	return counter
}

// dropReasons is the closed set of the counter's reason label.
var dropReasons = []string{dropReasonQueueFull, dropReasonWriteFailed, dropReasonRetryFailed, dropReasonClosed}

// PostgresRecorder persists events to `centry.audit_events` off the request
// path.
//
// # Failure policy: never fail the request, never vanish silently
//
// Both halves are chosen, and they are in tension. The chosen resolution:
//
//   - Record never blocks and never returns an error. It performs one
//     non-blocking channel send. An audit write may not fail, slow, or change
//     the outcome of the request it describes — an audit trail that can take
//     the product down is worse than no audit trail, and an audit trail whose
//     write is on the request's critical path also changes the very latency it
//     records.
//   - When the queue is full, or when a batch write fails, the affected events
//     are DROPPED — and every drop is counted and reported at WARN/ERROR with
//     the count and the cause, rate-limited to one line per 30s. Dropped is a
//     visible state, not a silent one. Dropped() exposes the running total for
//     a health check, and elitea_audit_rows_dropped_total{reason} counts the
//     same rows for monitoring. One failure is not a drop: a batch refused
//     because a cached plan changed under it (SQLSTATE 0A000) is sent once
//     more before it counts.
//
// The rejected alternative was blocking with a short deadline. It reintroduces
// exactly the coupling the first bullet forbids: an audit table that is slow
// (vacuum, lock, failover) would then add its latency to every administrative
// write, and the request would be recorded as slower than it was.
//
// What is NOT dropped-and-forgotten is the fact of the drop. A deployment that
// loses audit records will say so in its logs, on a bounded cadence, with a
// count — which is what makes "the trail is complete" a checkable claim rather
// than an assumption.
type PostgresRecorder struct {
	pool batchSender
	log  *slog.Logger

	// rowsDropped is elitea_audit_rows_dropped_total; nil when the meter
	// refused it.
	rowsDropped metric.Int64Counter

	queue chan item
	// done is closed by Close; stopped is closed by the worker when it has
	// returned. Flush waits on stopped, so a Flush that races or follows the
	// worker's exit returns instead of waiting for a barrier nobody reads.
	done    chan struct{}
	stopped chan struct{}

	batchSize     int
	flushInterval time.Duration
	writeTimeout  time.Duration

	dropped    atomic.Int64
	retries    atomic.Int64 // batches resent after a changed cached plan
	reported   atomic.Int64
	lastReport atomic.Int64 // unix nanos

	// closeMu makes "not closed, then enqueue" atomic against Close: Record
	// holds it shared across its check and its (non-blocking) send, and
	// Close takes it exclusively to set closed. Every event Record enqueued
	// is therefore in the queue before the worker's final drain, and every
	// event after it is counted under closed.
	closeMu sync.RWMutex
	closed  bool
}

// item is either an event to write or a flush barrier. The barrier is what
// makes the recorder testable without sleeping: Flush returns only after every
// event enqueued before it has been written or dropped.
type item struct {
	event   *Event
	barrier chan struct{}
}

// NewPostgresRecorder starts the background writer. It returns nil when pool is
// nil, and a nil *PostgresRecorder is a working no-op Recorder — so a
// composition without a database silently records nothing rather than panicking
// on the first request.
func NewPostgresRecorder(pool *pgxpool.Pool, logger *slog.Logger) *PostgresRecorder {
	if pool == nil {
		return nil
	}
	return newPostgresRecorder(pool, logger, newRowsDropped(otel.Meter("elitea-main")))
}

// newPostgresRecorder is NewPostgresRecorder with the sender and the counter
// given, so a test can fake the database and read the counter.
func newPostgresRecorder(pool batchSender, logger *slog.Logger, rowsDropped metric.Int64Counter) *PostgresRecorder {
	if logger == nil {
		logger = slog.Default()
	}
	r := &PostgresRecorder{
		pool:          pool,
		log:           logger,
		rowsDropped:   rowsDropped,
		queue:         make(chan item, defaultQueueSize),
		done:          make(chan struct{}),
		stopped:       make(chan struct{}),
		batchSize:     defaultBatchSize,
		flushInterval: defaultFlushInterval,
		writeTimeout:  defaultWriteTimeout,
	}
	go r.run()
	return r
}

// Record enqueues an event. It never blocks and never fails; see the type doc.
//
// The ctx argument gives the row its trace identity (TraceIdentity: the
// caller's OpenTelemetry span when it has one; context.WithoutCancel keeps
// it). It is deliberately NOT used to cancel the write: the request's context is cancelled the moment the
// response is finished, which is precisely when this event becomes writable. An
// audit row that disappears because its request completed would be a trail with
// a hole in it exactly where the successful requests are.
func (r *PostgresRecorder) Record(ctx context.Context, event Event) {
	_ = r.RecordChecked(ctx, event)
}

// ErrNotRecorded is what RecordChecked answers for a row that was not
// accepted: the recorder is closed, its queue is full, or it is not composed.
// The row is counted as dropped, as Record counts it.
var ErrNotRecorded = errors.New("audit: the row was not accepted by the recorder")

// RecordChecked is Record that says whether this row was accepted into the
// queue. A caller that must not answer without its row (the administration
// step runner) asks it; the request path keeps Record, which never fails.
// Acceptance is the queue's: a row that the database later refuses is counted
// as dropped like any other.
func (r *PostgresRecorder) RecordChecked(ctx context.Context, event Event) error {
	if r == nil {
		return ErrNotRecorded
	}
	// The identity is taken here, on the caller's goroutine, because the span
	// lives in the caller's context and the worker never sees it.
	fillTraceIdentity(ctx, &event)
	// After Close no worker reads the queue: the event is counted, not
	// parked in a buffer where it would vanish without a count.
	r.closeMu.RLock()
	defer r.closeMu.RUnlock()
	if r.closed {
		r.drop(1, dropReasonClosed)
		r.reportDrops("audit recorder closed", nil)
		return ErrNotRecorded
	}
	select {
	case r.queue <- item{event: &event}:
		return nil
	default:
		r.drop(1, dropReasonQueueFull)
		r.reportDrops("audit queue full", nil)
		return ErrNotRecorded
	}
}

// Flush blocks until everything enqueued before the call has been written or
// dropped. For tests and for shutdown; not for the request path.
func (r *PostgresRecorder) Flush(ctx context.Context) error {
	if r == nil {
		return nil
	}
	select {
	case <-r.done:
		return errRecorderClosed
	default:
	}
	barrier := make(chan struct{})
	select {
	case r.queue <- item{barrier: barrier}:
	case <-ctx.Done():
		return ctx.Err()
	case <-r.done:
		return errRecorderClosed
	}
	select {
	case <-barrier:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-r.stopped:
		// The worker drained the queue on its way out: a barrier it reached
		// is closed, one sent after it returned never will be.
		select {
		case <-barrier:
			return nil
		default:
			return errRecorderClosed
		}
	}
}

// errRecorderClosed is Flush's answer once Close has run.
var errRecorderClosed = errors.New("audit recorder is closed")

// Close drains the queue and stops the worker, and returns once the worker
// has written everything queued (or ctx ends). Safe to call more than once
// and from several goroutines: every call waits for the same drained,
// stopped writer, and none waits on a worker that is gone.
func (r *PostgresRecorder) Close(ctx context.Context) error {
	if r == nil {
		return nil
	}
	var err error
	r.closeMu.RLock()
	closed := r.closed
	r.closeMu.RUnlock()
	if !closed {
		// A concurrent Close may stop the writer first; then this call
		// waits for the same drained writer below and is not an error.
		if err = r.Flush(ctx); errors.Is(err, errRecorderClosed) {
			err = nil
		}
		r.closeMu.Lock()
		if !r.closed {
			r.closed = true
			close(r.done)
		}
		r.closeMu.Unlock()
	}
	if r.stopped == nil {
		return err
	}
	select {
	case <-r.stopped:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Dropped is the running total of events this recorder could not persist.
// Non-zero means the trail has holes; the logs say when and why, and
// elitea_audit_rows_dropped_total{reason} counts the same rows: both are
// moved by drop and nothing else.
func (r *PostgresRecorder) Dropped() int64 {
	if r == nil {
		return 0
	}
	return r.dropped.Load()
}

// drop counts n lost rows in Dropped() and in the counter, under reason.
func (r *PostgresRecorder) drop(n int, reason string) {
	r.dropped.Add(int64(n))
	if r.rowsDropped != nil {
		r.rowsDropped.Add(context.Background(), int64(n), metric.WithAttributes(attribute.String("reason", reason)))
	}
}

func (r *PostgresRecorder) run() {
	defer close(r.stopped)
	ticker := time.NewTicker(r.flushInterval)
	defer ticker.Stop()

	pending := make([]Event, 0, r.batchSize)
	flush := func() {
		r.write(pending)
		pending = pending[:0]
	}

	for {
		select {
		case <-r.done:
			r.drain(&pending)
			flush()
			return
		case queued := <-r.queue:
			// A barrier is released only AFTER everything enqueued before it
			// has been written or dropped, which is what makes Flush a real
			// synchronisation point and not a sleep with extra steps.
			if queued.barrier != nil {
				flush()
				close(queued.barrier)
				continue
			}
			pending = append(pending, *queued.event)
			if len(pending) >= r.batchSize {
				flush()
			}
		case <-ticker.C:
			if len(pending) > 0 {
				flush()
			}
		}
	}
}

// drain takes what is still queued when Close stops the worker: events are
// written in batches, barriers are released after the events before them.
// Nothing queued before the worker returns is left unwritten and uncounted.
func (r *PostgresRecorder) drain(pending *[]Event) {
	for {
		select {
		case queued := <-r.queue:
			if queued.barrier != nil {
				r.write(*pending)
				*pending = (*pending)[:0]
				close(queued.barrier)
				continue
			}
			*pending = append(*pending, *queued.event)
			if len(*pending) >= r.batchSize {
				r.write(*pending)
				*pending = (*pending)[:0]
			}
		default:
			return
		}
	}
}

// write persists one batch. Every failure path counts the lost events and
// reports them; none returns an error to a caller, because there is no caller
// left that could act on one.
//
// A batch that fails with a changed cached plan (SQLSTATE 0A000) is sent
// once more; no other error is retried, and a second failure drops the
// batch. The retry is logged with the row count and the SQLSTATE only, never
// row content.
func (r *PostgresRecorder) write(events []Event) {
	if len(events) == 0 {
		return
	}
	err := r.send(events)
	if err == nil {
		return
	}
	if !isCachedPlanChanged(err) {
		r.drop(len(events), dropReasonWriteFailed)
		r.reportDrops("audit batch write failed", err)
		return
	}
	r.retries.Add(1)
	r.log.Warn("audit batch retried after a cached plan change",
		slog.Int("rows", len(events)), slog.String("sqlstate", sqlstateCachedPlanChanged))
	if err := r.send(events); err != nil {
		r.drop(len(events), dropReasonRetryFailed)
		r.reportDrops("audit batch retry failed", err)
	}
}

// insertStatement is the INSERT of one normalized event and its arguments.
func insertStatement(e Event) (string, []any) {
	arguments := []any{
		e.Timestamp, e.UserID, nullable(e.ActorLabel), e.ProjectID,
		e.EventType, e.Action, nullable(e.HTTPMethod), nullable(e.HTTPRoute),
		e.StatusCode, e.DurationMS, e.IsError,
		nullable(e.EntityType), e.EntityID, nullable(e.EntityName),
		nullable(e.TraceID), nullable(e.SpanID), nullable(e.ParentSpanID),
		nullableRoles(e.ActingRoles), nullable(e.ElevationID), nullable(e.CredentialKind),
		e.CentralOverride, nullable(e.ReasonCode), nullable(e.Reason), e.ReasonMissing, e.ElevationFlagged,
	}
	if e.ProjectID != nil || e.EntityGUID != nil || e.UserGUID != nil {
		// The row names its project and its entity by GUID only: no number is
		// written for them. A row without a project writes NULL project_guid.
		arguments[3] = nil
		if e.ProjectID != nil {
			arguments[3] = [16]byte(*e.ProjectID)
		}
		var userGUID any
		if e.UserGUID != nil {
			arguments[1] = nil
			userGUID = [16]byte(*e.UserGUID)
		}
		var entityGUID any
		if e.EntityGUID != nil {
			entityGUID = [16]byte(*e.EntityGUID)
		}
		return insertGUIDSQL, append(arguments, nullable(e.CredentialFormat),
			nullable(e.Via), nullable(e.MCPClient), nullable(e.Tool), nullable(e.PlanID),
			nullable(e.ApprovalID), nullable(e.CriticalApply), nullable(e.ConversationID), nullable(e.TurnID),
			entityGUID, userGUID)
	}
	if e.agentic() {
		return insertAgenticSQL, append(arguments, nullable(e.CredentialFormat),
			nullable(e.Via), nullable(e.MCPClient), nullable(e.Tool), nullable(e.PlanID),
			nullable(e.ApprovalID), nullable(e.CriticalApply), nullable(e.ConversationID), nullable(e.TurnID))
	}
	if e.CredentialFormat == "" {
		return insertSQL, arguments
	}
	return insertWithCredentialFormatSQL, append(arguments, e.CredentialFormat)
}

// send writes events in one batch and returns the first error, of a row or
// of closing the batch. Each attempt builds a fresh batch: pgx keeps the
// statement descriptions of the first send on its queued queries.
func (r *PostgresRecorder) send(events []Event) error {
	ctx, cancel := context.WithTimeout(context.Background(), r.writeTimeout)
	defer cancel()

	batch := &pgx.Batch{}
	for i := range events {
		e := normalize(context.Background(), events[i])
		statement, arguments := insertStatement(e)
		batch.Queue(statement, arguments...)
	}

	results := r.pool.SendBatch(ctx, batch)
	// One representative cause, not one per row: a batch fails for the same
	// reason across its members, and the rows after a failed one fail with it.
	var first error
	for range events {
		if _, err := results.Exec(); err != nil && first == nil {
			first = err
		}
	}
	if err := results.Close(); err != nil && first == nil {
		first = err
	}
	return first
}

// WriteInTx writes one row in the caller's transaction: the row is stored, and
// has its place in the hash chain, exactly when that transaction commits. It is
// for a source that already holds the event durably, such as an outbox, and
// gives it up in the same transaction. The request path keeps Record: the
// insert takes the lock of the chain head until the transaction ends, so tx must
// be short.
func WriteInTx(ctx context.Context, tx pgx.Tx, event Event) error {
	statement, arguments := insertStatement(normalize(ctx, event))
	_, err := tx.Exec(ctx, statement, arguments...)
	return err
}

// isCachedPlanChanged reports a PostgreSQL error with SQLSTATE 0A000.
func isCachedPlanChanged(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == sqlstateCachedPlanChanged
}

// reportDrops emits at most one line per dropReportInterval, carrying the total
// since the last line, so a sustained outage costs a bounded number of logs
// while never becoming silent.
func (r *PostgresRecorder) reportDrops(reason string, cause error) {
	now := time.Now().UnixNano()
	last := r.lastReport.Load()
	if now-last < int64(dropReportInterval) && last != 0 {
		return
	}
	if !r.lastReport.CompareAndSwap(last, now) {
		return
	}
	total := r.dropped.Load()
	since := total - r.reported.Swap(total)
	attrs := []any{slog.String("reason", reason), slog.Int64("dropped", since), slog.Int64("dropped_total", total)}
	if cause != nil {
		attrs = append(attrs, slog.String("error", cause.Error()))
		r.log.Error("audit events dropped", attrs...)
		return
	}
	r.log.Warn("audit events dropped", attrs...)
}

// normalize clamps every string to its column width, fills the two NOT NULL
// columns that have no database default, and gives the row a trace identity
// when it has none (ADR-0058 E10.1): the OpenTelemetry span in ctx, else made
// up. Record has already filled it from the caller's context; this is the
// backstop for an event that reached the batch without one.
func normalize(ctx context.Context, e Event) Event {
	fillTraceIdentity(ctx, &e)
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	}
	if e.EventType == "" {
		e.EventType = EventTypeAPI
	}
	if e.Action == "" {
		e.Action = "(unnamed)"
	}
	e.EventType = clamp(e.EventType, maxEventType)
	e.Action = clamp(e.Action, maxAction)
	e.HTTPMethod = clamp(e.HTTPMethod, maxHTTPMethod)
	e.HTTPRoute = clamp(e.HTTPRoute, maxHTTPRoute)
	e.ActorLabel = clamp(NonPersonLabel(e.ActorLabel), maxActorLabel)
	e.EntityType = clamp(e.EntityType, maxEntityType)
	e.EntityName = clamp(e.EntityName, maxEntityName)
	e.TraceID = clamp(e.TraceID, maxTraceID)
	e.SpanID = clamp(e.SpanID, maxSpanID)
	e.ParentSpanID = clamp(e.ParentSpanID, maxParentSpanID)
	// A kind outside the vocabulary is not written: NULL, never a guess.
	if !KnownCredentialKind(e.CredentialKind) {
		e.CredentialKind = ""
	}
	if e.CredentialFormat != CredentialFormatLegacy {
		e.CredentialFormat = ""
	}
	// The fields of an agent's step (shared 0399). A value outside a closed
	// vocabulary is not written: NULL, never a guess; the CHECKs of the
	// columns would otherwise lose the row and its batch.
	if e.Via != ViaMCP && e.Via != ViaAssistant {
		e.Via = ""
	}
	if e.CriticalApply != CriticalApplyClient && e.CriticalApply != CriticalApplyConsole {
		e.CriticalApply = ""
	}
	e.MCPClient = clamp(e.MCPClient, maxMCPClient)
	e.Tool = clamp(e.Tool, maxTool)
	e.PlanID = clamp(e.PlanID, maxPlanID)
	e.ApprovalID = clamp(e.ApprovalID, maxApprovalID)
	e.ConversationID = clamp(e.ConversationID, maxConversationID)
	e.TurnID = clamp(e.TurnID, maxTurnID)
	// An elevation id that is not a UUID would fail the ::uuid cast and lose
	// the row and its batch; it is not recorded instead.
	if !uuidPattern.MatchString(e.ElevationID) {
		e.ElevationID = ""
	}
	// An entity has a number or a GUID, never both.
	if e.EntityGUID != nil {
		e.EntityID = nil
	}
	e.ReasonCode = clamp(e.ReasonCode, maxReasonCode)
	e.Reason = clamp(e.Reason, maxReason)
	return e
}

// uuidPattern is the text form of a UUID PostgreSQL's uuid input accepts in
// the hyphenated form.
var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// nullableRoles maps nil to NULL and keeps an empty set as {}.
func nullableRoles(roles []string) any {
	if roles == nil {
		return nil
	}
	return roles
}

// clamp truncates by RUNE, not by byte: cutting a multi-byte character in half
// produces invalid UTF-8, which PostgreSQL rejects outright — turning an
// over-long value into the lost row the width limit was meant to prevent.
func clamp(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	runes := []rune(value)
	for len(runes) > 0 && len(string(runes)) > limit {
		runes = runes[:len(runes)-1]
	}
	return string(runes)
}

// nullable maps "" to a SQL NULL. An empty string and "no value" are different
// facts, and the readers treat NULL as "not recorded" (formatDuration's dash,
// the heatmap's excluded rows).
func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}
