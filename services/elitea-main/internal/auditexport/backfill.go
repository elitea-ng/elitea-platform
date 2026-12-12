package auditexport

// The audited backfill of a sink (ADR-0058 section 6 "Backfill is an
// explicit action", story E4.1b, issue 2660).
//
// A sink starts at the head of every stream (ensureCursorsSQL,
// ensureChainCursorsSQL) and never receives the retained history by
// default. RequestBackfill is the one way it does: a start no older than
// the bound (main.auditExport.backfillMaxAge, ELITEA_AUDIT_EXPORT_BACKFILL_MAX_AGE,
// 30 days by default, read at the time of the request), a stated reason,
// a security audit event and platform.sink_changed with change
// backfill_requested in the same transaction, and every position of the
// sink moved back to the first row at or after the start:
//
//   - admin_audit and run_step: the position goes to just before the
//     first row (in export order) whose time is at or after the start;
//   - security_signal: each partition's position goes to just before the
//     partition's first signal at or after the start; a partition with no
//     such signal keeps its position.
//
// The security_audit stream is delivered from its outbox, once per row
// (securityaudit.Relay): its history cannot be offered again, and the
// backfill leaves it as it is (documented; a later story may re-read the
// durable store).
//
// The sink's delivery_seq counter is never reset: a re-sent event carries
// its event_id and a new, higher delivery_seq, so a receiver deduplicates
// on event_id and its gap check still holds.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// EnvBackfillMaxAge bounds how far back a backfill may start
// (main.auditExport.backfillMaxAge).
const EnvBackfillMaxAge = "ELITEA_AUDIT_EXPORT_BACKFILL_MAX_AGE"

// The backfill bound: 30 days by default, 1 hour to 365 days.
const (
	DefaultBackfillMaxAge = 30 * 24 * time.Hour
	MinBackfillMaxAge     = time.Hour
	MaxBackfillMaxAge     = 365 * 24 * time.Hour
)

// BackfillMaxAgeFromEnv reads EnvBackfillMaxAge: DefaultBackfillMaxAge when
// unset, else a duration from MinBackfillMaxAge to MaxBackfillMaxAge.
func BackfillMaxAgeFromEnv(lookup func(string) (string, bool)) (time.Duration, error) {
	v, _ := lookup(EnvBackfillMaxAge)
	v = strings.TrimSpace(v)
	if v == "" {
		return DefaultBackfillMaxAge, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < MinBackfillMaxAge || d > MaxBackfillMaxAge {
		return 0, fmt.Errorf("%w: %s must be a duration from %s to %s", ErrInvalidConfig, EnvBackfillMaxAge, MinBackfillMaxAge, MaxBackfillMaxAge)
	}
	return d, nil
}

// BackfillError is a refusal of RequestBackfill with a stable code the
// sink form shows (E4.17).
type BackfillError struct {
	Code    string
	Message string
}

func (e *BackfillError) Error() string { return e.Message }

// The codes of BackfillError.
const (
	BackfillReasonRequired = "backfill_reason_required"
	BackfillReasonTooLong  = "backfill_reason_too_long"
	BackfillTooOld         = "backfill_start_too_old"
	BackfillInFuture       = "backfill_start_in_future"
	BackfillNoActor        = "backfill_no_actor"
	BackfillSinkNotFound   = "backfill_sink_not_found"
	// BackfillNotStarted: the sink has no position yet (the relay has not
	// passed since it was created); it would start at the head anyway.
	BackfillNotStarted = "backfill_sink_not_started"
)

// ErrBackfill is what every BackfillError matches with errors.Is.
var ErrBackfill = errors.New("audit export backfill refused")

// Is makes every BackfillError match ErrBackfill.
func (e *BackfillError) Is(target error) bool { return target == ErrBackfill }

// BackfillService repositions a sink's streams. DB, AdminAudit and MaxAge
// (a function, so the bound is read at the time of every request) are
// required.
// BackfillDB is what a backfill needs of the pool: a transaction, and a
// session for the sink lock.
type BackfillDB interface {
	DB
	TxBeginner
}

type BackfillService struct {
	DB BackfillDB
	// MaxAge answers the current bound; nil reads EnvBackfillMaxAge from
	// the process environment at each request.
	MaxAge func() (time.Duration, error)
	// Appender defaults to securityaudit.NewPostgresAppender("elitea-main").
	Appender auditAppender
	// AdminAudit records the admin audit row, with the reason, after the
	// commit (as SetIdentityMode does).
	AdminAudit audit.Recorder
	// Now is the clock (tests).
	Now func() time.Time
}

// BackfillResult says what a backfill moved.
type BackfillResult struct {
	Sink SinkState
	// From is the start the positions were moved to.
	From time.Time
	// Positions is how many stream positions moved back.
	Positions int64
}

const backfillSinkSQL = `
SELECT id::text, name, origin, COALESCE(project_id, 0), enabled, type, coalesce(target, '')
  FROM elitea_runtime.audit_export_sinks
 WHERE id::text = $1 AND type <> 'internal'
   FOR UPDATE`

// backfillSinkNameSQL names the sink, for its lock ($1 sink id).
const backfillSinkNameSQL = `
SELECT name FROM elitea_runtime.audit_export_sinks WHERE id::text = $1 AND type <> 'internal'`

// backfillPositionsSQL counts the sink's positions ($1 sink id).
const backfillPositionsSQL = `
SELECT count(*) FROM elitea_runtime.audit_export_cursors WHERE sink_id = $1::uuid`

// backfillTableSQL moves a sink's one position on a table stream back to
// just before the first row, in export order, whose time is at or after the
// start ($1 stream, $2 sink id, $3 start, and the stream's table and time
// column in the statement). A position already before it is not moved
// forward: a backfill never skips.
func backfillTableSQL(table, timeColumn string) string {
	return `
WITH first AS (
    SELECT t.export_txid, t.id FROM ` + table + ` AS t
     WHERE t.` + timeColumn + ` >= $3::timestamptz
     ORDER BY t.export_txid, t.id
     LIMIT 1
)
UPDATE elitea_runtime.audit_export_cursors AS c
   SET last_txid = f.export_txid, last_id = f.id - 1, last_chain_sequence = NULL, last_chain_hash = NULL,
       ack_state = NULL, updated_at = clock_timestamp()
  FROM first AS f
 WHERE c.stream = $1 AND c.sink_id = $2::uuid AND c.partition_key = ''
   AND (c.last_txid, c.last_id) > (f.export_txid, f.id - 1)`
}

// backfillSignalsSQL moves each partition position of a sink on the signal
// stream back to just before the partition's first signal at or after the
// start ($1 sink id, $2 start). A partition the sink has no position on yet
// starts from its first row anyway (ensureChainCursorsSQL).
const backfillSignalsSQL = `
WITH first AS (
    SELECT DISTINCT ON (s.partition) s.partition, s.epoch, s.partition_seq
      FROM elitea_runtime.security_signals AS s
     WHERE s.occurred_at >= $2::timestamptz AND s.signal_type <> 'chain.epoch_link'
     ORDER BY s.partition, s.epoch, s.partition_seq
)
UPDATE elitea_runtime.audit_export_cursors AS c
   SET last_txid = f.epoch, last_id = f.partition_seq - 1, last_chain_sequence = NULL, last_chain_hash = NULL,
       ack_state = NULL, updated_at = clock_timestamp()
  FROM first AS f
 WHERE c.stream = 'security_signal' AND c.sink_id = $1::uuid AND c.partition_key = f.partition
   AND (c.last_txid, c.last_id) > (f.epoch, f.partition_seq - 1)`

// backfillStatements are the repositioning statements, per stream.
var backfillStatements = []struct {
	stream string
	sql    string
}{
	// A legacy admin audit row (export_txid 0, from before shared 0196)
	// orders first, and a position (0, id) reads the legacy rows above id
	// before the ordered ones (readAfter), so a start in the legacy range
	// re-sends them too.
	{StreamAdminAudit, backfillTableSQL("centry.audit_events", "timestamp")},
	{StreamRunSteps, backfillTableSQL("elitea_runtime.run_steps", "recorded_at")},
}

// backfillLockWait bounds the wait for the sink lock as a relay's own wait
// does (lockSink): a batch holds it at most for its send timeout.
const backfillLockWait = 2*DefaultExportTimeout + 30*time.Second

// RequestBackfill moves every position of sinkID back to the first row at
// or after from, after the checks above. Every refusal changes nothing.
func (s *BackfillService) RequestBackfill(ctx context.Context, sinkID string, from time.Time, reason string, actor SinkActor) (BackfillResult, error) {
	if s == nil || s.DB == nil || s.AdminAudit == nil {
		return BackfillResult{}, errors.New("auditexport: the backfill service needs a database and an admin audit recorder")
	}
	if actor.UserID <= 0 {
		return BackfillResult{}, &BackfillError{Code: BackfillNoActor, Message: "a backfill needs the acting user"}
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return BackfillResult{}, &BackfillError{Code: BackfillReasonRequired, Message: "a backfill needs a reason"}
	}
	if utf8.RuneCountInString(reason) > MaxIdentityReasonLength {
		return BackfillResult{}, &BackfillError{Code: BackfillReasonTooLong, Message: fmt.Sprintf("the reason is longer than %d characters", MaxIdentityReasonLength)}
	}
	maxAge, err := s.maxAge()
	if err != nil {
		return BackfillResult{}, err
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	if from.After(now) {
		return BackfillResult{}, &BackfillError{Code: BackfillInFuture, Message: "a backfill cannot start in the future"}
	}
	if from.Before(now.Add(-maxAge)) {
		return BackfillResult{}, &BackfillError{Code: BackfillTooOld, Message: fmt.Sprintf("a backfill cannot start more than %s ago (main.auditExport.backfillMaxAge)", maxAge)}
	}
	// The sink lock (sinkLockKey), which a relay holds from a batch's read
	// to its record: a batch in flight settles before the positions move,
	// so its stamped delivery_seq values are counted and never reused.
	var name string
	if err := s.DB.QueryRow(ctx, backfillSinkNameSQL, sinkID).Scan(&name); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return BackfillResult{}, &BackfillError{Code: BackfillSinkNotFound, Message: "export sink not found"}
		}
		return BackfillResult{}, fmt.Errorf("read the export sink: %w", err)
	}
	unlock, err := lockSinkSession(ctx, s.DB, name, backfillLockWait)
	if err != nil {
		return BackfillResult{}, err
	}
	defer unlock()
	appender := s.Appender
	var out BackfillResult
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		var st SinkState
		err := tx.QueryRow(ctx, backfillSinkSQL, sinkID).Scan(&st.ID, &st.Name, &st.Origin, &st.Project, &st.Enabled, &st.Type, &st.Target)
		if errors.Is(err, pgx.ErrNoRows) {
			return &BackfillError{Code: BackfillSinkNotFound, Message: "export sink not found"}
		}
		if err != nil {
			return fmt.Errorf("read the export sink: %w", err)
		}
		if st.Name != name {
			return &BackfillError{Code: BackfillSinkNotFound, Message: "export sink not found"}
		}
		var positions int64
		if err := tx.QueryRow(ctx, backfillPositionsSQL, st.ID).Scan(&positions); err != nil {
			return fmt.Errorf("read the export sink's positions: %w", err)
		}
		if positions == 0 {
			return &BackfillError{Code: BackfillNotStarted, Message: "the export sink has not started yet; request the backfill once it has received its first pass"}
		}
		var moved int64
		for _, b := range backfillStatements {
			tag, err := tx.Exec(ctx, b.sql, b.stream, st.ID, from)
			if err != nil {
				return fmt.Errorf("reposition %s: %w", b.stream, err)
			}
			moved += tag.RowsAffected()
		}
		tag, err := tx.Exec(ctx, backfillSignalsSQL, st.ID, from)
		if err != nil {
			return fmt.Errorf("reposition %s: %w", StreamSecuritySignals, err)
		}
		moved += tag.RowsAffected()
		if appender == nil {
			appender, err = (&IdentityService{}).appender()
			if err != nil {
				return err
			}
		}
		event := sinkChangeEvent(ActionSinkBackfillRequested, st, actor, []string{reasonSinkOrigin + st.Origin, sinkChangeReasonStated})
		securityaudit.MarkSinkWidened(&event, SinkChangeBackfillRequested)
		if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
			return fmt.Errorf("append the backfill audit event: %w", err)
		}
		out = BackfillResult{Sink: st, From: from, Positions: moved}
		return nil
	})
	if err != nil {
		return BackfillResult{}, err
	}
	action := fmt.Sprintf("requested a backfill of export sink %s from %s; reason: %s", out.Sink.Name, from.UTC().Format(time.RFC3339), reason)
	if utf8.RuneCountInString(action) > maxAdminAuditAction {
		action = string([]rune(action)[:maxAdminAuditAction])
	}
	status := int32(200)
	s.AdminAudit.Record(ctx, audit.Event{
		Timestamp: now.UTC(), UserID: audit.ID(actor.UserID), EventType: audit.EventTypeAPI,
		Action: action, StatusCode: &status, EntityType: sinkResourceType, EntityName: out.Sink.Name,
	})
	return out, nil
}

func (s *BackfillService) maxAge() (time.Duration, error) {
	if s.MaxAge != nil {
		return s.MaxAge()
	}
	return BackfillMaxAgeFromEnv(os.LookupEnv)
}
