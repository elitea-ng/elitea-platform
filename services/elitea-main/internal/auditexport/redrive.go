package auditexport

// Re-drive of a sink's dead letters (ADR-0058 section 6 "Re-drive", story
// E4.16, issue 2572).
//
// RequestRedrive is the audited action: in one transaction it marks the
// sink's dead letters (all, or those dead-lettered inside [from, to)) with
// redrive_requested_at and writes a config.changed security audit event;
// the admin audit row (who, which sink, the range, how many) follows the
// commit, as every Recorder user does.
//
// The relay of each stream sends the marked rows of a sink first at its
// next pass (redriveDeadLetters), through the sink's normal pipeline: the
// same Sink value, so the same format, framing, identity transform and
// authentication. The stored envelope is the identified form (decision 7);
// it is decoded back to the typed form of its source first, so the identity
// transform of a pseudonymous sink rewrites it as it would a fresh event and
// never sends a user id or an e-mail address. An event keeps its event_id
// and takes a new delivery_seq from the sink's one counter. Each marked row
// is sent once per request:
//
//   - delivered: the dead letter row is deleted;
//   - refused permanently again: the row stays, attempts goes up by one and
//     the mark is cleared (a new re-drive can be requested);
//   - any other failure (an outage, a refused credential): the mark stays,
//     and the next pass sends it again.
//
// The receiver deduplicates on event_id.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// ActionSinkRedriveRequested is the security audit action of a re-drive.
const ActionSinkRedriveRequested = "audit_export.sink.redrive_requested"

// The codes of a re-drive refusal (a *BackfillError, so the route maps them
// with the backfill's).
const (
	RedriveSinkNotFound = "redrive_sink_not_found"
	RedriveBadRange     = "redrive_range_invalid"
	RedriveNoActor      = "redrive_no_actor"
	// RedriveSinkDisabled: no relay sends the dead letters of a disabled
	// sink, so a mark would wait for ever.
	RedriveSinkDisabled = "redrive_sink_disabled"
)

// RedriveService marks dead letters for a re-drive. DB and AdminAudit are
// required.
type RedriveService struct {
	DB         TxBeginnerQuerier
	Appender   auditAppender
	AdminAudit audit.Recorder
	Now        func() time.Time
	// Streams are the streams a relay of this export serves
	// ((*Service).ServedStreams). Only their dead letters are marked: a row
	// of another stream is never sent, so it stays unmarked and is counted
	// in Unserved. Nil serves no stream.
	Streams func() []string
}

// TxBeginnerQuerier is a pool: transactions and single reads.
type TxBeginnerQuerier interface {
	TxBeginner
	RowQuerier
}

// RedriveResult says what a re-drive marked.
type RedriveResult struct {
	SinkID string
	Sink   string
	From   *time.Time
	To     *time.Time
	// Marked is how many dead letters the relay will send again.
	Marked int64
	// Unserved is how many dead letters of the range are not marked: no
	// relay of this export serves their stream.
	Unserved int64
}

const redriveSinkSQL = `
SELECT id::text, name, origin, coalesce(project_id, '00000000-0000-0000-0000-000000000000'::uuid), enabled, type, coalesce(target, '')
  FROM elitea_runtime.audit_export_sinks
 WHERE id = $1 AND type <> 'internal'`

// markRedriveSQL marks a sink's dead letters of the served streams ($1 sink
// name, $2 from or NULL, $3 to or NULL, $4 served streams): a row already
// marked keeps its mark.
const markRedriveSQL = `
UPDATE elitea_runtime.audit_export_dead_letters
   SET redrive_requested_at = coalesce(redrive_requested_at, clock_timestamp())
 WHERE sink = $1
   AND ($2::timestamptz IS NULL OR dead_lettered_at >= $2::timestamptz)
   AND ($3::timestamptz IS NULL OR dead_lettered_at < $3::timestamptz)
   AND stream = ANY($4::text[])`

// unservedRedriveSQL counts the sink's dead letters of the range on streams
// no relay serves (the arguments of markRedriveSQL).
const unservedRedriveSQL = `
SELECT count(*) FROM elitea_runtime.audit_export_dead_letters
 WHERE sink = $1
   AND ($2::timestamptz IS NULL OR dead_lettered_at >= $2::timestamptz)
   AND ($3::timestamptz IS NULL OR dead_lettered_at < $3::timestamptz)
   AND stream <> ALL($4::text[])`

// RequestRedrive marks the dead letters of sinkID in [from, to) (nil: open)
// for the relay to send again. A refusal changes nothing.
func (s *RedriveService) RequestRedrive(ctx context.Context, sinkID string, from, to *time.Time, actor SinkActor) (RedriveResult, error) {
	if s == nil || s.DB == nil || s.AdminAudit == nil {
		return RedriveResult{}, errors.New("auditexport: the re-drive service needs a database and an admin audit recorder")
	}
	if !actor.UserID.Valid() {
		return RedriveResult{}, &BackfillError{Code: RedriveNoActor, Message: "a re-drive needs the acting user"}
	}
	if from != nil && to != nil && !from.Before(*to) {
		return RedriveResult{}, &BackfillError{Code: RedriveBadRange, Message: "from must be before to"}
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	var out RedriveResult
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		var st SinkState
		err := tx.QueryRow(ctx, redriveSinkSQL, sinkRowID(sinkID)).Scan(&st.ID, &st.Name, &st.Origin, &st.Project, &st.Enabled, &st.Type, &st.Target)
		if errors.Is(err, pgx.ErrNoRows) {
			return &BackfillError{Code: RedriveSinkNotFound, Message: "export sink not found"}
		}
		if err != nil {
			return fmt.Errorf("read the export sink: %w", err)
		}
		if !st.Enabled {
			return &BackfillError{Code: RedriveSinkDisabled, Message: "the export sink is disabled: no relay sends its dead letters"}
		}
		streams := []string{}
		if s.Streams != nil {
			streams = append(streams, s.Streams()...)
		}
		tag, err := tx.Exec(ctx, markRedriveSQL, st.Name, from, to, streams)
		if err != nil {
			return fmt.Errorf("mark the dead letters: %w", err)
		}
		var unserved int64
		if err := tx.QueryRow(ctx, unservedRedriveSQL, st.Name, from, to, streams).Scan(&unserved); err != nil {
			return fmt.Errorf("count the unserved dead letters: %w", err)
		}
		appender := s.Appender
		if appender == nil {
			if appender, err = (&IdentityService{}).appender(); err != nil {
				return err
			}
		}
		event := sinkChangeEvent(ActionSinkRedriveRequested, st, actor, []string{reasonSinkOrigin + st.Origin})
		if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
			return fmt.Errorf("append the re-drive audit event: %w", err)
		}
		out = RedriveResult{SinkID: st.ID, Sink: st.Name, From: from, To: to, Marked: tag.RowsAffected(), Unserved: unserved}
		return nil
	})
	if err != nil {
		return RedriveResult{}, err
	}
	action := fmt.Sprintf("requested a re-drive of %d dead letters of export sink %s (%s)", out.Marked, out.Sink, redriveRange(from, to))
	if utf8.RuneCountInString(action) > maxAdminAuditAction {
		action = string([]rune(action)[:maxAdminAuditAction])
	}
	status := int32(200)
	s.AdminAudit.Record(ctx, audit.Event{
		Timestamp: now.UTC(), UserGUID: audit.UserGUID(actor.UserID), EventType: audit.EventTypeAPI,
		Action: action, StatusCode: &status, EntityType: sinkResourceType, EntityName: out.Sink,
	})
	return out, nil
}

// ServedStreams are the streams a relay of the running export serves: the
// dead letters a re-drive can send. A nil service (no export) serves none.
func (s *Service) ServedStreams() []string {
	if s == nil {
		return nil
	}
	// The security audit stream is relayed on every install that runs the
	// export (Run is started with it on), and its re-drive runs from its
	// checkpoint relay.
	streams := []string{StreamSecurityAudit}
	if s.cfg.AuditEvents {
		streams = append(streams, StreamAdminAudit)
	}
	if s.cfg.RunSteps {
		streams = append(streams, StreamRunSteps)
	}
	if s.cfg.SecuritySignals {
		streams = append(streams, StreamSecuritySignals)
	}
	return streams
}

func redriveRange(from, to *time.Time) string {
	if from == nil && to == nil {
		return "all"
	}
	var b strings.Builder
	b.WriteString("from ")
	if from != nil {
		b.WriteString(from.UTC().Format(time.RFC3339))
	} else {
		b.WriteString("the first")
	}
	b.WriteString(" to ")
	if to != nil {
		b.WriteString(to.UTC().Format(time.RFC3339))
	} else {
		b.WriteString("the last")
	}
	return b.String()
}

// DeadLetterCount is how many dead letters a sink holds, and how many wait
// for a re-drive.
type DeadLetterCount struct {
	Total, Redriving int64
}

// redriveBatch bounds the marked rows one pass sends per sink and stream.
const redriveBatch = 100

// readRedriveSQL reads a sink's marked rows of one stream ($1 sink name, $2
// stream, $3 limit), oldest first.
const readRedriveSQL = `
SELECT id, source_ref, event
  FROM elitea_runtime.audit_export_dead_letters
 WHERE sink = $1 AND stream = $2 AND redrive_requested_at IS NOT NULL
 ORDER BY id
 LIMIT $3`

// deleteRedrivenSQL deletes delivered dead letters ($1 ids).
const deleteRedrivenSQL = `DELETE FROM elitea_runtime.audit_export_dead_letters WHERE id = ANY($1::bigint[])`

// refusedAgainSQL keeps a dead letter the receiver refused again: attempts
// up by one, the mark cleared ($1 id, $2 reason).
const refusedAgainSQL = `
UPDATE elitea_runtime.audit_export_dead_letters
   SET attempts = attempts + 1, reason = $2, redrive_requested_at = NULL, dead_lettered_at = clock_timestamp()
 WHERE id = $1`

// redriveSinkStateSQL reads the sink's counter, filter and content level ($1
// sink name).
const redriveSinkStateSQL = `
SELECT k.id::text, k.delivery_seq_next, ` + sinkFilterColumns + `, ` + sinkScopeColumns + `
  FROM elitea_runtime.audit_export_sinks k
 WHERE k.name = $1`

// unmarkRedriveSQL clears the mark of dead letters the sink's filter no
// longer admits: they stay, and are not sent ($1 ids).
const unmarkRedriveSQL = `
UPDATE elitea_runtime.audit_export_dead_letters SET redrive_requested_at = NULL WHERE id = ANY($1::bigint[])`

// redriveLetter is one marked dead letter, decoded.
type redriveLetter struct {
	id    int64
	event Event
}

// decodeDeadLetter decodes a stored envelope back to its typed form, so the
// identity transform sees the details it rewrites (an elevation's user id,
// a re-anchor's acknowledger). ref is the dead letter's source_ref.
func decodeDeadLetter(ref string, raw []byte) (Event, error) {
	var e Event
	if err := json.Unmarshal(raw, &e); err != nil {
		return Event{}, err
	}
	var details json.RawMessage
	var envelope struct {
		Details json.RawMessage `json:"details"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return Event{}, err
	}
	details = envelope.Details
	typed, err := typedDetails(e, details)
	if err != nil {
		return Event{}, err
	}
	e.Details = typed
	e.ref = ref
	// A re-driven event takes a new delivery_seq; the old one is dropped.
	e.DeliverySeq = nil
	return e, nil
}

// typedDetails decodes details into the type the source uses.
func typedDetails(e Event, raw json.RawMessage) (any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return struct{}{}, nil
	}
	var target any
	switch {
	case e.EventType == EventTypeChainLink:
		target = &ChainLinkDetails{}
	case e.EventType == EventTypeCheckpoint:
		target = &CheckpointDetails{}
	case e.Source == SourceSecurityAudit:
		target = &SecurityAuditDetails{}
	case e.Source == SourceAdminAudit:
		target = &AdminAuditDetails{}
	case e.Source == SourceRunStep:
		target = &RunStepDetails{}
	default:
		return raw, nil
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return nil, err
	}
	switch v := target.(type) {
	case *ChainLinkDetails:
		return *v, nil
	case *CheckpointDetails:
		return *v, nil
	case *SecurityAuditDetails:
		return *v, nil
	case *AdminAuditDetails:
		return *v, nil
	case *RunStepDetails:
		return *v, nil
	}
	return raw, nil
}

// Redrive sends every sink's marked dead letters of the relay's stream. The
// table relays run it at the start of each Drain; the security_audit stream,
// delivered from its outbox, runs it from its checkpoint relay.
func (r *AuditEventsRelay) Redrive(ctx context.Context) (int, error) {
	ok, err := r.holdLock(ctx)
	if err != nil || !ok {
		return 0, err
	}
	sinks, err := r.passSinks(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	var errs []error
	for _, sink := range sinks {
		n, err := r.redriveSink(ctx, sink)
		total += n
		if err != nil && !sinkBusy(err) && !sinkWentAway(err) {
			errs = append(errs, fmt.Errorf("sink %s: %w", sink.Name(), err))
		}
	}
	return total, errors.Join(errs...)
}

// redriveSink re-drives one sink under its lock.
func (r *AuditEventsRelay) redriveSink(ctx context.Context, sink Sink) (int, error) {
	var marked bool
	if err := r.db.QueryRow(ctx, anyMarkedSQL, sink.Name(), r.spec.stream).Scan(&marked); err != nil {
		return 0, fmt.Errorf("look for marked dead letters: %w", err)
	}
	if !marked {
		if r.spec.checkpointOnly {
			// Re-drive is this tick's only pass at the sink: with nothing
			// marked, it gives up a turn it may hold.
			releaseTurn(r.db, sink.Name(), r.sinkPass())
		}
		return 0, nil
	}
	unlock, err := r.lockSink(ctx, sink.Name())
	if err != nil {
		return 0, err
	}
	defer unlock()
	return r.redriveDeadLetters(ctx, sink)
}

// anyMarkedSQL reports whether a sink has marked dead letters on a stream
// ($1 sink name, $2 stream): one index read per sink and pass.
const anyMarkedSQL = `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.audit_export_dead_letters
                WHERE sink = $1 AND stream = $2 AND redrive_requested_at IS NOT NULL)`

// redriveDeadLetters sends the sink's marked dead letters of the relay's
// stream, under the sink lock the caller holds, stamped from the sink's
// counter. It returns how many it delivered. A failure that is not a
// permanent refusal leaves the rest marked for the next pass.
func (r *AuditEventsRelay) redriveDeadLetters(ctx context.Context, sink Sink) (int, error) {
	rows, err := r.db.Query(ctx, readRedriveSQL, sink.Name(), r.spec.stream, redriveBatch)
	if err != nil {
		return 0, fmt.Errorf("read the marked dead letters: %w", err)
	}
	type stored struct {
		id  int64
		ref string
		raw []byte
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (stored, error) {
		var s stored
		err := row.Scan(&s.id, &s.ref, &s.raw)
		return s, err
	})
	if err != nil {
		return 0, fmt.Errorf("read the marked dead letters: %w", err)
	}
	if len(read) == 0 {
		return 0, nil
	}
	letters := make([]redriveLetter, 0, len(read))
	for _, s := range read {
		e, err := decodeDeadLetter(s.ref, s.raw)
		if err != nil {
			// A stored envelope that does not decode is kept, unmarked: a
			// re-drive cannot send it.
			r.cfg.Logger.Error("auditexport: a dead letter does not decode; it is kept and not re-driven", "sink", sink.Name(), "dead_letter", s.id)
			if _, err := r.db.Exec(ctx, refusedAgainSQL, s.id, "redrive: the stored envelope does not decode"); err != nil {
				return 0, err
			}
			continue
		}
		letters = append(letters, redriveLetter{id: s.id, event: e})
	}
	letters, err = r.admittedLetters(ctx, sink, letters)
	if err != nil {
		return 0, err
	}
	if err := restoreSurrogates(ctx, r.db, letters); err != nil {
		return 0, err
	}
	delivered := 0
	for len(letters) > 0 && ctx.Err() == nil {
		n, refused, err := r.redriveBatch(ctx, sink, letters)
		delivered += n
		if err != nil {
			return delivered, err
		}
		if !refused {
			break
		}
		letters = letters[n+1:]
	}
	return delivered, nil
}

// restoreSurrogates gives each decoded letter back the surrogates the
// identity transform of a pseudonymous sink keys: the person actor of a
// signal and the acknowledger of a chain link. They are never serialised,
// so the stored envelope holds only the user id the identified form names.
// The lookup never creates a mapping row: a person erased since the dead
// letter gets no surrogate, and a pseudonymous sink receives "unknown", as
// on a fresh send. An identified sink sends the user id, as it did the
// first time.
func restoreSurrogates(ctx context.Context, db RowQuerier, letters []redriveLetter) error {
	known := map[string]string{}
	surrogate := func(userID string) (string, error) {
		if s, ok := known[userID]; ok {
			return s, nil
		}
		id, err := objectids.ParseUserID(userID)
		if err != nil || userID == unknownID {
			known[userID] = ""
			return "", nil
		}
		s, err := securitysignal.ExistingSurrogate(ctx, db, id)
		if errors.Is(err, securitysignal.ErrSubjectNotFound) {
			s, err = "", nil
		}
		if err != nil {
			return "", fmt.Errorf("the surrogate of a re-driven event: %w", err)
		}
		known[userID] = s
		return s, nil
	}
	for i := range letters {
		e := &letters[i].event
		if e.Source == SourceSecuritySignal && personActor(e.Actor.Type) {
			s, err := surrogate(e.Actor.ID)
			if err != nil {
				return err
			}
			e.Actor.subject = s
		}
		if d, ok := e.Details.(ChainLinkDetails); ok && d.AcknowledgedBy != "" {
			s, err := surrogate(d.AcknowledgedBy)
			if err != nil {
				return err
			}
			d.subject = s
			e.Details = d
		}
	}
	return nil
}

// admittedLetters keeps the letters the sink's filter admits now and clears
// the mark of the others: a filter narrowed since the dead letter is obeyed.
func (r *AuditEventsRelay) admittedLetters(ctx context.Context, sink Sink, letters []redriveLetter) ([]redriveLetter, error) {
	var (
		stored StoredFilter
		scope  SinkScope
	)
	if err := r.db.QueryRow(ctx, `SELECT `+sinkFilterColumns+`, `+sinkScopeColumns+` FROM elitea_runtime.audit_export_sinks k WHERE k.name = $1`, sink.Name()).Scan(
		&stored.Sources, &stored.MinSeverity, &stored.Categories, &stored.Projects, &stored.Types, &stored.ContentLevel,
		&scope.Origin, &scope.ProjectID); err != nil {
		return nil, fmt.Errorf("read the sink filter: %w", err)
	}
	// A project sink's dead letters are re-driven to it only when they are
	// its project's (E4.13a).
	filter := ScopedFilter(stored, scope)
	kept := letters[:0]
	var dropped []int64
	for _, l := range letters {
		if filter.Admits(l.event) {
			kept = append(kept, l)
		} else {
			dropped = append(dropped, l.id)
		}
	}
	if len(dropped) > 0 {
		if _, err := r.db.Exec(ctx, unmarkRedriveSQL, dropped); err != nil {
			return nil, fmt.Errorf("unmark the dead letters the filter drops: %w", err)
		}
		r.cfg.Logger.Info("auditexport: dead letters the sink's filter no longer admits are kept and not re-driven",
			"sink", sink.Name(), "count", len(dropped))
	}
	return kept, nil
}

// redriveBatch sends letters once. It deletes the delivered leading rows
// and, when the receiver refused the next one permanently, keeps it with
// its attempts up; refused reports that, so the caller goes on after it.
func (r *AuditEventsRelay) redriveBatch(ctx context.Context, sink Sink, letters []redriveLetter) (int, bool, error) {
	var (
		sinkID string
		seq    int64
		stored StoredFilter
		scope  SinkScope
	)
	if err := r.db.QueryRow(ctx, redriveSinkStateSQL, sink.Name()).Scan(&sinkID, &seq,
		&stored.Sources, &stored.MinSeverity, &stored.Categories, &stored.Projects, &stored.Types, &stored.ContentLevel,
		&scope.Origin, &scope.ProjectID); err != nil {
		return 0, false, fmt.Errorf("read the sink counter: %w", err)
	}
	batch := make([]Event, len(letters))
	for i, l := range letters {
		batch[i] = l.event
		v := seq + int64(i) + 1
		batch[i].DeliverySeq = &v
	}
	if r.gate != nil {
		// The signal stream: the sink's content level as it is now.
		if err := r.applyContentLevel(ctx, stored.ContentLevel, scope, batch); err != nil {
			return 0, false, err
		}
	}
	sendCtx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	sendErr := sink.Send(withRedrive(withSinkAckHold(sendCtx, r.db, sinkID)), batch)
	cancel()
	if isHeld(sendErr) {
		return 0, false, nil
	}
	settled := settledCount(sendErr, len(batch))
	var permanent *PermanentError
	refused := settled < len(batch) && errors.As(sendErr, &permanent)
	if err := r.recordRedrive(ctx, sinkID, seq, letters[:settled], refusedLetter(refused, letters, settled, sendErr)); err != nil {
		return 0, false, err
	}
	if sendErr != nil && !refused {
		return settled, false, sendErr
	}
	return settled, refused, nil
}

func refusedLetter(refused bool, letters []redriveLetter, settled int, err error) *redriveRefusal {
	if !refused {
		return nil
	}
	return &redriveRefusal{id: letters[settled].id, reason: "redrive: " + err.Error()}
}

type redriveRefusal struct {
	id     int64
	reason string
}

// recordRedrive moves the sink's counter past the delivered events and
// deletes their rows, and keeps a refused one, in one transaction.
func (r *AuditEventsRelay) recordRedrive(ctx context.Context, sinkID string, seq int64, delivered []redriveLetter, refused *redriveRefusal) error {
	if len(delivered) == 0 && refused == nil {
		return nil
	}
	conn, err := r.db.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		var current int64
		if err := tx.QueryRow(ctx, lockSinkCounterSQL, sinkID).Scan(&current); err != nil {
			return err
		}
		if len(delivered) > 0 {
			if current != seq {
				// Only a lost sink lock: the events were delivered; their
				// values may repeat, which the receiver's gap check reports
				// as a duplicate, never as a gap.
				r.cfg.Logger.Warn("auditexport: the sink counter moved during a re-drive", "sink_id", sinkID)
			}
			if _, err := tx.Exec(ctx, advanceCounterSQL, sinkID, max(current, seq+int64(len(delivered)))); err != nil {
				return err
			}
			ids := make([]int64, len(delivered))
			for i, l := range delivered {
				ids[i] = l.id
			}
			if _, err := tx.Exec(ctx, deleteRedrivenSQL, ids); err != nil {
				return err
			}
		}
		if refused != nil {
			if _, err := tx.Exec(ctx, refusedAgainSQL, refused.id, truncateReason(refused.reason)); err != nil {
				return err
			}
		}
		return nil
	})
}

func truncateReason(s string) string {
	const limit = 500
	if utf8.RuneCountInString(s) > limit {
		return string([]rune(s)[:limit])
	}
	return s
}

type redriveKey struct{}

// withRedrive marks a Send as a re-drive: the pipeline sends the events
// even when its memo holds them, and never dead-letters them again (the
// relay keeps the row).
func withRedrive(ctx context.Context) context.Context {
	return context.WithValue(ctx, redriveKey{}, true)
}

func isRedrive(ctx context.Context) bool { v, _ := ctx.Value(redriveKey{}).(bool); return v }
