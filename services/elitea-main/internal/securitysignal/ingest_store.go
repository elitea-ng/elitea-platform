package securitysignal

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// selectEventSQL reads a stored row by its event id: the idempotency check.
// The unique index of the event id serves it.
const selectEventSQL = `
SELECT id, partition, epoch, partition_seq, event_id::text, canonical, prev_hash, hash, recorded_at
  FROM elitea_runtime.security_signals
 WHERE event_id = $1::text::uuid`

// lookupEvent returns the stored row of an event id, if any.
func lookupEvent(ctx context.Context, tx pgx.Tx, eventID string) (Row, bool, error) {
	var (
		row        Row
		prev, hash []byte
	)
	err := tx.QueryRow(ctx, selectEventSQL, eventID).Scan(&row.ID, &row.Partition, &row.Epoch, &row.PartitionSeq,
		&row.EventID, &row.Canonical, &prev, &hash, &row.RecordedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Row{}, false, nil
	}
	if err != nil {
		return Row{}, false, fmt.Errorf("%w: read stored event: %w", ErrAppendFailed, err)
	}
	if len(prev) != len(row.PrevHash) || len(hash) != len(row.Hash) {
		return Row{}, false, fmt.Errorf("%w: stored event has a malformed hash", ErrAppendFailed)
	}
	copy(row.PrevHash[:], prev)
	copy(row.Hash[:], hash)
	return row, true, nil
}

// executionFactsSQL reads the run's project, release and agent: the newest
// generation of the execution, and its agent admission row when there is
// one. The primary keys (execution_id, generation) serve both reads.
const executionFactsSQL = `
SELECT j.resource_project_id::bigint, a.release_id, a.application_id
  FROM elitea_runtime.execution_jobs j
  LEFT JOIN elitea_runtime.agent_execution_jobs a
         ON a.execution_id = j.execution_id AND a.generation = j.generation
 WHERE j.execution_id = $1
 ORDER BY j.generation DESC
 LIMIT 1`

// runHeadFactsSQL reads the run's agent and conversation (run_id is the
// execution id; the primary key serves it).
const runHeadFactsSQL = `
SELECT project_id, application_id, conversation_uuid::text
  FROM elitea_runtime.run_step_heads
 WHERE run_id = $1`

// runFacts is what Main's own records say about an execution.
type runFacts struct {
	known          bool
	projectID      int64
	releaseID      *int64
	applicationID  *int64
	conversationID *string
}

// lookupRun resolves an execution id through execution_jobs,
// agent_execution_jobs and run_step_heads. An id none of them holds is
// unknown.
func lookupRun(ctx context.Context, tx pgx.Tx, executionID string) (runFacts, error) {
	var f runFacts
	if executionID == "" {
		return f, nil
	}
	err := tx.QueryRow(ctx, executionFactsSQL, executionID).Scan(&f.projectID, &f.releaseID, &f.applicationID)
	switch {
	case err == nil:
		f.known = true
	case !errors.Is(err, pgx.ErrNoRows):
		return runFacts{}, fmt.Errorf("%w: read execution: %w", ErrAppendFailed, err)
	}
	var (
		headProject int64
		headApp     *int64
	)
	err = tx.QueryRow(ctx, runHeadFactsSQL, executionID).Scan(&headProject, &headApp, &f.conversationID)
	switch {
	case err == nil:
		if headApp != nil {
			f.applicationID = headApp
		}
		if !f.known {
			f.known, f.projectID = true, headProject
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return runFacts{}, fmt.Errorf("%w: read run head: %w", ErrAppendFailed, err)
	}
	return f, nil
}

// attributionOf decides signal.attribution and what of the run is attached. A
// caller's stale_lease, reconciled or unresolved is kept and never
// upgraded. A run of another project than the owning one is not attached
// (its conversation and release are not copied into this partition) and the
// signal is unresolved; the platform partition may name any run.
func attributionOf(p prepared, f runFacts) (string, bool) {
	attach := f.known && (p.projectID == 0 || f.projectID == p.projectID)
	value := p.in.Attribution
	if value == "" || value == AttributionResolved {
		value = AttributionResolved
		if p.in.ExecutionID != "" && !attach {
			value = AttributionUnresolved
		}
	}
	return value, attach
}

// entry builds the ledger entry: surrogates, run facts and keyed digests.
// It writes only the subject mapping rows (SurrogateFor), inside the
// caller's savepoint.
func (i *Ingester) entry(ctx context.Context, tx pgx.Tx, p prepared, f runFacts) (Entry, bool, error) {
	in := p.in
	withheld := false
	subject := ""
	actor := Actor{Type: in.Actor.Type, ID: in.Actor.ID, Role: in.Actor.Role}
	if personActor(in.Actor.Type) {
		s, err := SurrogateFor(ctx, tx, in.Actor.UserID)
		switch {
		case errors.Is(err, ErrSubjectErasurePending):
			actor = Actor{Type: "unknown", ID: WithheldActorID, Role: in.Actor.Role}
			withheld = true
		case err != nil:
			return Entry{}, false, err
		default:
			actor.ID, subject = s, s
		}
	} else if actor.ID == "" {
		actor.ID = "unknown"
	}

	attribution, attach := attributionOf(p, f)
	target := in.Target
	if target != nil {
		t := *target
		target = &t
	}
	correlation := &Correlation{CorrelationID: in.ExecutionID, ConversationID: in.ConversationID, TraceID: in.TraceID}
	if attach {
		if f.conversationID != nil {
			correlation.ConversationID = *f.conversationID
		}
		if f.applicationID != nil {
			app := formatID(*f.applicationID)
			if target == nil {
				target = &Target{Type: "application", ID: app}
			}
			if target.ID == app {
				target.ReleaseID = ""
				if f.releaseID != nil {
					target.ReleaseID = formatID(*f.releaseID)
				}
			}
		}
	}
	if *correlation == (Correlation{}) {
		correlation = nil
	}

	sig := Signal{
		Type: in.Type, TaxonomyVersion: TaxonomyVersion, Category: categoryOf(in.Type),
		Severity: p.severity, DefaultSeverity: p.defaultSeverity, Confidence: p.confidence,
		Disposition: in.Disposition, Detector: in.Detector, Locator: in.Locator,
		Attribution: attribution, Labels: in.Labels, Origin: p.origin,
	}
	if s := in.Summary; s != nil {
		sig.Count, sig.Folded = s.Count, s.Folded
		if !s.FirstSeen.IsZero() {
			sig.FirstSeen = s.FirstSeen.UTC().Truncate(time.Microsecond).Format(timeLayout)
		}
		if !s.LastSeen.IsZero() {
			sig.LastSeen = s.LastSeen.UTC().Truncate(time.Microsecond).Format(timeLayout)
		}
	}
	if pv := in.Provenance; pv != nil {
		out := &SignalProvenance{
			Kind: pv.Kind, Toolkit: pv.Toolkit, MCPServer: pv.MCPServer, DocumentID: pv.DocumentID,
			URLHost: pv.URLHost, SelfSupplied: pv.SelfSupplied, Digest: pv.Digest, Claimed: pv.Claimed,
		}
		if pv.AuthorUserID > 0 {
			author, err := SurrogateFor(ctx, tx, pv.AuthorUserID)
			switch {
			case errors.Is(err, ErrSubjectErasurePending):
				withheld = true
			case err != nil:
				return Entry{}, false, err
			default:
				out.Author = author
			}
		}
		if pv.Content != nil {
			d, err := ContentDigest(i.keys, pv.Content)
			if err != nil {
				return Entry{}, false, reject("digest_key", err)
			}
			out.Digest = d
		}
		sig.Provenance = out
	}
	if ev := in.Evidence; ev != nil {
		out := &SignalEvidence{Digest: ev.Digest, Ref: ev.Ref}
		if ev.Content != nil {
			d, err := ContentDigest(i.keys, ev.Content)
			if err != nil {
				return Entry{}, false, reject("digest_key", err)
			}
			out.Digest = d
		}
		sig.Evidence = out
	}
	agent := ""
	if target != nil {
		agent = target.ID
	}
	dedup, err := DedupKey(i.keys, DedupFields{
		Type: in.Type, ProjectID: p.projectID, Subject: subject, Agent: agent,
		Detector: in.Detector, Disposition: in.Disposition, ClientKey: in.ClientKey,
	})
	if err != nil {
		return Entry{}, false, reject("digest_key", err)
	}
	sig.DedupKey = dedup
	e := Entry{
		EventID: in.EventID, Time: in.Time, ProjectID: p.projectID, Actor: actor,
		Target: target, Correlation: correlation, Signal: sig,
	}
	if in.ClientKey != "" {
		d, err := ClientKeyDigest(i.keys, in.ClientKey)
		if err != nil {
			return Entry{}, false, reject("digest_key", err)
		}
		e.ClientKeyDigest = d
		if subject == "" && !personActor(in.Actor.Type) {
			// The clear key is a side column of a signal with no subject only.
			e.ClientKey = in.ClientKey
		}
	}
	return e, withheld, nil
}

func categoryOf(signalType string) string {
	for n := range len(signalType) {
		if signalType[n] == '.' {
			return signalType[:n]
		}
	}
	return signalType
}

// classify maps a failed write to a refusal or a failure.
func classify(err error) error {
	switch {
	case errors.Is(err, ErrRejected):
		return err
	case errors.Is(err, ErrInvalidEntry):
		return reject("entry", err)
	default:
		return err
	}
}

// store writes one prepared signal under a savepoint.
func (i *Ingester) store(ctx context.Context, tx pgx.Tx, p prepared) (Row, Outcome, error) {
	if row, ok, err := lookupEvent(ctx, tx, p.in.EventID); err != nil {
		return Row{}, Outcome{}, err
	} else if ok {
		return row, Outcome{Duplicate: true}, nil
	}
	facts, err := lookupRun(ctx, tx, p.in.ExecutionID)
	if err != nil {
		return Row{}, Outcome{}, err
	}
	for attempt := 0; ; attempt++ {
		row, withheld, err := i.appendOne(ctx, tx, p, facts)
		if err == nil {
			return row, Outcome{Withheld: withheld}, nil
		}
		switch {
		case errors.Is(err, ErrDuplicateEvent):
			// A concurrent ingest of the same event id committed first.
			stored, ok, lerr := lookupEvent(ctx, tx, p.in.EventID)
			if lerr != nil {
				return Row{}, Outcome{}, lerr
			}
			if !ok {
				return Row{}, Outcome{}, fmt.Errorf("%w: duplicate event id is not readable", ErrAppendFailed)
			}
			return stored, Outcome{Duplicate: true}, nil
		case errors.Is(err, ErrSubjectErasurePending) && attempt == 0:
			// The person was marked between SurrogateFor and the append's
			// lock; the next attempt withholds them.
			continue
		default:
			return Row{}, Outcome{}, classify(err)
		}
	}
}

// appendOne builds and appends one entry under a savepoint, so a failure
// leaves the caller's transaction usable and writes nothing.
func (i *Ingester) appendOne(ctx context.Context, tx pgx.Tx, p prepared, facts runFacts) (Row, bool, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return Row{}, false, fmt.Errorf("%w: savepoint: %w", ErrAppendFailed, err)
	}
	e, withheld, err := i.entry(ctx, sp, p, facts)
	var row Row
	if err == nil {
		row, err = i.appender.Append(ctx, sp, e)
	}
	if err == nil {
		if err = sp.Commit(ctx); err == nil {
			if withheld {
				i.logWithheld(ctx, row)
			}
			return row, withheld, nil
		}
		err = fmt.Errorf("%w: release savepoint: %w", ErrAppendFailed, err)
	}
	_ = sp.Rollback(ctx)
	return Row{}, false, err
}

func (i *Ingester) logWithheld(ctx context.Context, row Row) {
	// Ids only: the event and its partition, never the person.
	i.logger.DebugContext(ctx, "security signal stored with its person withheld (pending erasure)",
		"event_id", row.EventID, "partition", row.Partition)
}

// storeAll writes the prepared inputs of a batch: one AppendAll under a
// savepoint, and, when that meets a refusal or a race (a duplicate event id
// committed meanwhile, a person marked for erasure, an invalid entry), one
// store per input instead. errs holds per-input refusals; err is a database
// failure.
func (i *Ingester) storeAll(ctx context.Context, tx pgx.Tx, all []prepared, ready []int) ([]Row, []Outcome, []error, error) {
	rows := make([]Row, len(ready))
	outs := make([]Outcome, len(ready))
	errs := make([]error, len(ready))
	ok, err := i.tryAppendAll(ctx, tx, all, ready, rows, outs)
	if err != nil {
		return nil, nil, nil, err
	}
	if ok {
		return rows, outs, errs, nil
	}
	for k, n := range ready {
		row, out, err := i.store(ctx, tx, all[n])
		if err != nil {
			if !errors.Is(err, ErrRejected) {
				return nil, nil, nil, err
			}
			errs[k] = err
			continue
		}
		rows[k], outs[k] = row, out
	}
	return rows, outs, errs, nil
}

// tryAppendAll is the fast path of a batch. false with no error: fall back
// to one store per input.
func (i *Ingester) tryAppendAll(ctx context.Context, tx pgx.Tx, all []prepared, ready []int, rows []Row, outs []Outcome) (bool, error) {
	firstOf := map[string]int{} // event id -> index in ready of its first new input
	var (
		fresh   []int // indexes into ready
		entries []Entry
	)
	sp, err := tx.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("%w: savepoint: %w", ErrAppendFailed, err)
	}
	fail := func(err error) (bool, error) {
		_ = sp.Rollback(ctx)
		if errors.Is(err, ErrDuplicateEvent) || errors.Is(err, ErrSubjectErasurePending) ||
			errors.Is(err, ErrInvalidEntry) || errors.Is(err, ErrRejected) {
			return false, nil
		}
		return false, err
	}
	withheld := map[int]bool{}
	for k, n := range ready {
		p := all[n]
		id := uuid.MustParse(p.in.EventID).String()
		if _, dup := firstOf[id]; dup {
			continue
		}
		row, stored, err := lookupEvent(ctx, sp, id)
		if err != nil {
			return fail(err)
		}
		if stored {
			rows[k], outs[k] = row, Outcome{Duplicate: true}
			firstOf[id] = k
			continue
		}
		facts, err := lookupRun(ctx, sp, p.in.ExecutionID)
		if err != nil {
			return fail(err)
		}
		e, w, err := i.entry(ctx, sp, p, facts)
		if err != nil {
			return fail(err)
		}
		firstOf[id] = k
		withheld[k] = w
		fresh = append(fresh, k)
		entries = append(entries, e)
	}
	appended, err := i.appender.AppendAll(ctx, sp, entries)
	if err != nil {
		return fail(err)
	}
	if err := sp.Commit(ctx); err != nil {
		return false, fmt.Errorf("%w: release savepoint: %w", ErrAppendFailed, err)
	}
	for j, k := range fresh {
		rows[k], outs[k] = appended[j], Outcome{Withheld: withheld[k]}
		if withheld[k] {
			i.logWithheld(ctx, appended[j])
		}
	}
	// A repeat of an event id inside the batch is a duplicate of its first.
	for k, n := range ready {
		id := uuid.MustParse(all[n].in.EventID).String()
		if first := firstOf[id]; first != k {
			rows[k], outs[k] = rows[first], Outcome{Duplicate: true}
		}
	}
	return true, nil
}
