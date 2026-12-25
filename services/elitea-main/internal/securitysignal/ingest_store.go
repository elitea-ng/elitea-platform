package securitysignal

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
)

// selectEventSQL reads a stored row by its event id: the idempotency check.
// The unique index of the event id serves it. Epoch link rows are chain
// records, never a signal (epoch_link.go).
const selectEventSQL = `
SELECT id, partition, epoch, partition_seq, event_id::text, canonical, prev_hash, hash, recorded_at
  FROM elitea_runtime.security_signals
 WHERE event_id = $1::text::uuid AND signal_type <> 'chain.epoch_link'`

// selectEventByIDSQL reads a stored row by its ledger id.
const selectEventByIDSQL = `
SELECT id, partition, epoch, partition_seq, event_id::text, canonical, prev_hash, hash, recorded_at
  FROM elitea_runtime.security_signals
 WHERE id = $1 AND signal_type <> 'chain.epoch_link'`

// lookupEvent returns the stored row of an event id, if any.
func lookupEvent(ctx context.Context, tx pgx.Tx, eventID string) (Row, bool, error) {
	return scanEvent(tx.QueryRow(ctx, selectEventSQL, eventID))
}

// lookupEventByID returns the stored row of a ledger id, if any.
func lookupEventByID(ctx context.Context, tx pgx.Tx, id int64) (Row, bool, error) {
	return scanEvent(tx.QueryRow(ctx, selectEventByIDSQL, id))
}

func scanEvent(r pgx.Row) (Row, bool, error) {
	var (
		row        Row
		prev, hash []byte
	)
	err := r.Scan(&row.ID, &row.Partition, &row.Epoch, &row.PartitionSeq,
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
SELECT j.resource_project_id, a.release_id, a.application_id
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
	projectID      objectids.ProjectID
	releaseID      *objectids.ReleaseID
	applicationID  *objectids.ApplicationID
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
		headProject objectids.ProjectID
		headApp     *objectids.ApplicationID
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
// upgraded. A run of another project than the one the producer named is not
// attached (its conversation and release are not copied) and the signal is
// unresolved.
func attributionOf(p prepared, f runFacts) (string, bool) {
	// The run is attached only when the producer named the run's own
	// project; in the platform partition too, so a platform signal never
	// carries a conversation or release of a project it does not name.
	attach := f.known && p.in.ProjectID.Valid() && f.projectID == p.in.ProjectID
	value := p.in.Attribution
	if value == "" || value == AttributionResolved {
		value = AttributionResolved
		if p.in.ExecutionID != "" && !attach {
			value = AttributionUnresolved
		}
	}
	if value == AttributionUnresolved {
		// unresolved means nothing of the run is attached.
		attach = false
	}
	return value, attach
}

// entryNotes is what building an entry learnt beyond the entry itself.
type entryNotes struct {
	// withheld: a person pending erasure was withheld.
	withheld bool
	// drops: the producer's drops plus an account identifier that matched
	// no account.
	drops []FieldDrop
}

// entry builds the ledger entry: the account, the author, surrogates, run
// facts and keyed digests. It writes only the subject mapping rows
// (SurrogateFor), inside the caller's savepoint.
func (i *Ingester) entry(ctx context.Context, tx pgx.Tx, p prepared, f runFacts) (Entry, entryNotes, error) {
	if p.in.summaryOf != nil {
		return summaryEntry(ctx, tx, p)
	}
	in := p.in
	notes := entryNotes{drops: p.drops}
	if in.AccountIdentifier != "" {
		// Kept only when it matched an existing account, and then only as
		// that person's surrogate; never invented, never echoed.
		// A failed lookup costs the account, never the signal.
		userID, ok, err := resolveAccount(ctx, tx, i.accounts, in.AccountIdentifier)
		switch {
		case err != nil:
			i.logger.WarnContext(ctx, "security signal account lookup failed; stored without an account",
				"event_id", in.EventID)
			notes.drops = append(slices.Clone(notes.drops), FieldDrop{Field: FieldAccount, Reason: DropLookupFailed})
		case ok && in.AccountIsTarget:
			// The affected account, never the actor (Input.AccountIsTarget).
			in.TargetUserID = userID
		case ok:
			in.Actor = InputActor{Type: "user", UserID: userID, Role: in.Actor.Role}
		default:
			notes.drops = append(slices.Clone(notes.drops), FieldDrop{Field: FieldAccount, Reason: DropNoMatch})
		}
	}
	var (
		authorID     authorRef
		lookupFailed bool
	)
	if p.author != nil {
		// Read in prepare (author_claim.go).
		authorID, lookupFailed = p.author.ref, p.author.lookupFailed
	} else {
		authorID, lookupFailed = i.authorOf(ctx, tx, p)
	}
	if lookupFailed {
		notes.drops = append(slices.Clone(notes.drops), FieldDrop{Field: FieldSourceRecordID, Reason: DropLookupFailed})
	}
	var persons []objectids.UserID
	if personActor(in.Actor.Type) {
		persons = append(persons, in.Actor.UserID)
	}
	if in.TargetUserID.Valid() {
		persons = append(persons, in.TargetUserID)
	}
	if authorID.userID.Valid() {
		persons = append(persons, authorID.userID)
	}
	surrogates, err := issueSurrogates(ctx, tx, persons...)
	if err != nil {
		return Entry{}, entryNotes{}, err
	}
	withheld := false
	subject := ""
	actor := Actor{Type: in.Actor.Type, ID: in.Actor.ID, Role: in.Actor.Role}
	if personActor(in.Actor.Type) {
		s, err := surrogates.of(in.Actor.UserID)
		switch {
		case errors.Is(err, ErrSubjectErasurePending):
			actor = Actor{Type: "unknown", ID: WithheldActorID, Role: in.Actor.Role}
			withheld = true
		case err != nil:
			return Entry{}, entryNotes{}, err
		default:
			actor.ID, subject = s, s
		}
	} else if actor.ID == "" {
		actor.ID = "unknown"
	}
	if d := in.derived; d != nil && d.subject != "" {
		// A derived signal names its group's subject by the surrogate the
		// evaluator counted; Append checks that the table issued it.
		actor, subject = Actor{Type: d.subjectType, ID: d.subject, Role: d.subjectRole}, d.subject
	}

	attribution, attach := attributionOf(p, f)
	target := in.Target
	if target != nil {
		t := *target
		target = &t
	}
	if in.TargetUserID.Valid() {
		// The account the signal is about, by its surrogate; never the user
		// id. A person pending erasure is withheld (policy A): the target is
		// left out and the outcome says so.
		s, err := surrogates.of(in.TargetUserID)
		switch {
		case errors.Is(err, ErrSubjectErasurePending):
			withheld = true
		case err != nil:
			return Entry{}, entryNotes{}, err
		default:
			target = &Target{Type: "user", ID: s}
		}
	}
	correlation := &Correlation{CorrelationID: in.ExecutionID, ConversationID: in.ConversationID, TraceID: in.TraceID}
	if attach {
		if f.conversationID != nil {
			correlation.ConversationID = *f.conversationID
		}
		if f.applicationID != nil {
			app := f.applicationID.String()
			if target == nil {
				target = &Target{Type: "application", ID: app}
			}
			// Only an application target gets the run's release; a release
			// a producer named is kept when Main's record has none.
			if target.Type == "application" && target.ID == app && f.releaseID != nil {
				target.ReleaseID = f.releaseID.String()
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
		Attribution: attribution, Labels: in.Labels, Origin: p.origin, API: in.API,
	}
	if in.SourceService != "" {
		sig.SrcEndpoint = &SignalEndpoint{SvcName: in.SourceService}
	}
	if a := in.aggregated; a != nil && a.count > 1 && in.Summary == nil {
		// A pre-authentication aggregation entry (preauth.go): how many
		// equal signals it stands for, and when they came. No folded list:
		// that marks a window summary.
		sig.Count = a.count
		sig.FirstSeen = a.first.UTC().Truncate(time.Microsecond).Format(timeLayout)
		sig.LastSeen = a.last.UTC().Truncate(time.Microsecond).Format(timeLayout)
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
		if authorID.decides() {
			// The author decides self_supplied: a named record replaces the
			// producer's author and flag, and an unknown record leaves both
			// unset.
			out.SelfSupplied = nil
		}
		if authorID.userID.Valid() {
			author, err := surrogates.of(authorID.userID)
			switch {
			case errors.Is(err, ErrSubjectErasurePending):
				withheld = true
				out.SelfSupplied = nil
			case err != nil:
				return Entry{}, entryNotes{}, err
			default:
				out.Author = author
				self := personActor(in.Actor.Type) && in.Actor.UserID == authorID.userID
				out.SelfSupplied = &self
			}
		}
		if d := in.derived; d != nil && d.author != "" {
			out.Author = d.author
		}
		if pv.Content != nil {
			d, err := ContentDigest(i.keys, pv.Content)
			if err != nil {
				return Entry{}, entryNotes{}, reject(ReasonKeyMissing, err)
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
				return Entry{}, entryNotes{}, reject(ReasonKeyMissing, err)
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
		Labels: i.dedupLabels(in),
	})
	if err != nil {
		if in.fallback == "" {
			return Entry{}, entryNotes{}, reject(ReasonKeyMissing, err)
		}
		// The raise of a dropped episode while the key is missing
		// (dropped.go): an unkeyed marker of its type and reason, with no
		// subject.
		dedup = fallbackDedupKey(in.Type, in.fallback)
	}
	sig.DedupKey = dedup
	e := Entry{
		EventID: in.EventID, Time: in.Time, ProjectID: p.projectID, Actor: actor,
		Target: target, Correlation: correlation, Signal: sig,
	}
	if in.ClientKey != "" {
		d, err := ClientKeyDigest(i.keys, in.ClientKey)
		if err != nil {
			return Entry{}, entryNotes{}, reject(ReasonKeyMissing, err)
		}
		e.ClientKeyDigest = d
		if levels, ok := browserapp.ClientKeyLevelsOf(in.ClientKey); ok {
			if levels.Prefix == levels.Key {
				e.ClientKeyPrefixDigest = d
			} else if prefix, err := ClientKeyDigest(i.keys, levels.Prefix); err == nil {
				e.ClientKeyPrefixDigest = prefix
			} else {
				// The prefix digest is for the rule counters only: the signal
				// is stored, its prefix-level rule counts are not (said, not
				// silent). The key digest above used the same key, so this
				// is not expected.
				i.logger.WarnContext(ctx, "security signal client prefix digest failed; the prefix-level rules skip this signal",
					"event_id", in.EventID, "type", in.Type)
			}
		}
		if keepsClearClientKey(in.Type) {
			// The clear key is a side column of an access.* signal only,
			// whether or not it names a person (ADR-0058 decision 7,
			// "Addresses appear only on access.* signals"; owner decision
			// of 2026-12-04). Erasure nulls it on the person's rows
			// (Delete); E7.4 truncates it after the longest rule window.
			e.ClientKey = in.ClientKey
		}
	}
	notes.withheld = withheld
	return e, notes, nil
}

// authorRef is the author ingest decided. named: a source record was named
// and Main's record decides (userID 0 when it knows no author). Otherwise
// userID is the producer's AuthorUserID: an in-process Main producer that
// read the record itself (still Main's own records). A producer outside Main
// (the gateway, the worker) names the source record and never a user id;
// its decoder must not fill AuthorUserID from the wire.
type authorRef struct {
	named  bool
	userID objectids.UserID
}

// decides reports an author decision that replaces the producer's
// self_supplied: a named record, or a producer's author.
func (a authorRef) decides() bool { return a.named || a.userID.Valid() }

// authorOf resolves the provenance's source record to its author (origin
// server only: prepare cleared the record of any other origin), or keeps
// the producer's author when no record is named. lookupFailed: the read
// failed; the signal is kept with no author.
func (i *Ingester) authorOf(ctx context.Context, tx pgx.Tx, p prepared) (ref authorRef, lookupFailed bool) {
	pv := p.in.Provenance
	if pv == nil {
		return authorRef{}, false
	}
	if pv.SourceRecordID == "" {
		return authorRef{userID: pv.AuthorUserID}, false
	}
	record, ok := ParseSourceRecord(pv.SourceRecordID)
	resolver := i.authors[pv.Kind]
	if !ok || resolver == nil || p.projectID.IsZero() {
		// A kind with no author record (a tool result, a sub-agent brief)
		// or a platform-partition signal: no author.
		return authorRef{named: true}, false
	}
	userID, known, err := resolveAuthor(ctx, tx, resolver, p.projectID, record)
	if err != nil {
		i.logger.WarnContext(ctx, "security signal author lookup failed; stored without an author",
			"event_id", p.in.EventID, "kind", pv.Kind)
		return authorRef{named: true}, true
	}
	if !known {
		return authorRef{named: true}, false
	}
	return authorRef{named: true, userID: userID}, false
}

// issuedSurrogates are the surrogates of one signal's persons, by user id:
// the surrogate, or the error SurrogateFor gave (ErrSubjectErasurePending).
type issuedSurrogates map[objectids.UserID]issuedSurrogate

type issuedSurrogate struct {
	surrogate string
	err       error
}

func (m issuedSurrogates) of(userID objectids.UserID) (string, error) {
	v := m[userID]
	return v.surrogate, v.err
}

// issueSurrogates issues the surrogates of one signal's persons (the actor,
// the target person, the author) in ascending user id order. SurrogateFor
// holds each person's lock until the transaction ends, so two transactions
// that name the same two people in opposite roles (two administrators who
// add each other to a project at the same moment) take the locks in one
// order and never deadlock. An erasure-pending person is kept in the result
// for the caller's policy; any other error is returned.
func issueSurrogates(ctx context.Context, tx pgx.Tx, userIDs ...objectids.UserID) (issuedSurrogates, error) {
	ids := slices.Clone(userIDs)
	slices.SortFunc(ids, objectids.UserID.Compare)
	out := issuedSurrogates{}
	for _, id := range slices.Compact(ids) {
		s, err := SurrogateFor(ctx, tx, id)
		if err != nil && !errors.Is(err, ErrSubjectErasurePending) {
			return nil, err
		}
		out[id] = issuedSurrogate{surrogate: s, err: err}
	}
	return out, nil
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

// store writes one prepared signal. Every statement, the reads included,
// runs under a savepoint, so a failure of any of them leaves the caller's
// transaction usable and writes nothing.
func (i *Ingester) store(ctx context.Context, tx pgx.Tx, p prepared) (Row, Outcome, error) {
	for attempt := 0; ; attempt++ {
		row, out, err := i.storeOnce(ctx, tx, p)
		if err == nil {
			return row, out, nil
		}
		switch {
		case errors.Is(err, ErrDuplicateEvent):
			// A concurrent ingest of the same event id committed first; a
			// new statement under READ COMMITTED sees its row.
			stored, ok, lerr := i.readEvent(ctx, tx, p.in.EventID)
			if lerr != nil {
				return Row{}, Outcome{}, lerr
			}
			if !ok {
				return Row{}, Outcome{}, fmt.Errorf("%w: the duplicate event id is not visible (ingest needs a READ COMMITTED transaction)", ErrAppendFailed)
			}
			return stored, Outcome{Duplicate: true}, nil
		case errors.As(err, new(*foldedDuplicateError)):
			var fd *foldedDuplicateError
			errors.As(err, &fd)
			return Row{}, Outcome{Duplicate: true, Coalesced: true, WindowID: fd.windowID}, nil
		case errors.Is(err, errDuplicateReference):
			// The notice reference is stored. A redelivery of the signal
			// that holds it is a duplicate; another signal that reuses it
			// (a producer fault) is stored without it, never dropped.
			row, out, dup, err := i.referencedDuplicate(ctx, tx, p.in.EventID, p.in.NoticeReference)
			if err != nil || dup {
				return row, out, err
			}
			i.logger.WarnContext(ctx, "security signal notice reference belongs to another signal; stored without it",
				"event_id", p.in.EventID)
			p.in.NoticeReference = ""
			continue
		case errors.Is(err, ErrSubjectErasurePending) && attempt == 0:
			// The person was marked between SurrogateFor and the append's
			// lock; the next attempt withholds them.
			continue
		default:
			return Row{}, Outcome{}, classify(err)
		}
	}
}

// referencedDuplicate decides whether a signal whose notice reference is
// already stored is a redelivery. dup true: the stored ledger row, or the
// window it was folded into. dup false: the reference provably belongs to
// another signal (the ledger row has another event id, or the window holds
// every folded event id, count <= 20, and not this one). Past the folded
// cap a window cannot tell, and the reference decides: a redelivery
// (ADR-0058 E0.5a, owner decision of 2026-12-02).
func (i *Ingester) referencedDuplicate(ctx context.Context, tx pgx.Tx, eventID, reference string) (Row, Outcome, bool, error) {
	var (
		row  Row
		ref  Reference
		ok   bool
		held bool
	)
	err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		var err error
		if ref, ok, err = ResolveReference(ctx, sp, reference); err != nil || !ok {
			return err
		}
		if ref.WindowID.Valid() {
			return sp.QueryRow(ctx, windowHoldsEventSQL, ref.WindowID, eventID).Scan(&held)
		}
		row, ok, err = lookupEventByID(ctx, sp, ref.SignalID)
		return err
	})
	switch {
	case err != nil:
		return Row{}, Outcome{}, false, fmt.Errorf("%w: notice reference: %w", ErrAppendFailed, err)
	case !ok:
		return Row{}, Outcome{}, false, fmt.Errorf("%w: the stored notice reference or its signal is not visible (ingest needs a READ COMMITTED transaction)", ErrAppendFailed)
	case ref.WindowID.Valid():
		return Row{}, Outcome{Duplicate: true, Coalesced: true, WindowID: ref.WindowID}, held, nil
	case row.EventID != eventID:
		return Row{}, Outcome{}, false, nil
	default:
		return row, Outcome{Duplicate: true}, true, nil
	}
}

// windowHoldsEventSQL: the event id is the window's first or folded one, or
// the window folded more than its 20 listed ids and cannot tell.
const windowHoldsEventSQL = `
SELECT first_event_id = $2::text::uuid OR $2::text::uuid = ANY (folded_event_ids) OR count > cardinality(folded_event_ids)
  FROM elitea_runtime.security_signal_windows
 WHERE id = $1`

// readEvent is lookupEvent under its own savepoint.
func (i *Ingester) readEvent(ctx context.Context, tx pgx.Tx, eventID string) (Row, bool, error) {
	var (
		row Row
		ok  bool
	)
	err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		var err error
		row, ok, err = lookupEvent(ctx, sp, eventID)
		return err
	})
	return row, ok, err
}

// storeOnce is one attempt under one savepoint: the idempotency read, the
// run facts, the entry, the rule counters and the window (coalesce.go), and
// the append of a first row with its notice reference.
func (i *Ingester) storeOnce(ctx context.Context, tx pgx.Tx, p prepared) (Row, Outcome, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return Row{}, Outcome{}, fmt.Errorf("%w: savepoint: %w", ErrAppendFailed, err)
	}
	row, out, err := func() (Row, Outcome, error) {
		stored, ok, err := lookupEvent(ctx, sp, p.in.EventID)
		if err != nil || ok {
			return stored, Outcome{Duplicate: ok}, err
		}
		facts, err := lookupRun(ctx, sp, p.in.ExecutionID)
		if err != nil {
			return Row{}, Outcome{}, err
		}
		e, notes, err := i.entry(ctx, sp, p, facts)
		if err != nil {
			return Row{}, Outcome{}, err
		}
		withheld := notes.withheld
		d, err := i.coalesceOne(ctx, sp, p, e)
		if err != nil {
			return Row{}, Outcome{}, err
		}
		at := i.now()
		if d.capped != "" {
			// The row cap refused a row: the rules saw the signal, the
			// counters count it, nothing is written (rowcap.go).
			return Row{}, Outcome{Withheld: withheld, Capped: d.capped, Dropped: notes.drops}, nil
		}
		if !d.first && !d.standalone {
			err := writeFoldedReference(ctx, sp, p.in, d.windowID, at)
			return Row{}, Outcome{Withheld: withheld, Coalesced: true, WindowID: d.windowID, Dropped: notes.drops}, err
		}
		row, err := i.appender.Append(ctx, sp, e)
		if err != nil {
			return Row{}, Outcome{}, err
		}
		if err := writeReference(ctx, sp, p.in.NoticeReference, row.ID, objectids.ObjectID{}, at); err != nil {
			return Row{}, Outcome{}, err
		}
		err = i.queueContactMail(ctx, sp, p, row, e)
		return row, Outcome{Withheld: withheld, WindowID: d.windowID, Dropped: notes.drops}, err
	}()
	if err == nil {
		if err = sp.Commit(ctx); err == nil {
			if out.Withheld {
				i.logWithheld(ctx, p.in.EventID, PartitionFor(p.projectID), out.WindowID)
			}
			return row, out, nil
		}
		err = fmt.Errorf("%w: release savepoint: %w", ErrAppendFailed, err)
	}
	_ = sp.Rollback(ctx)
	return Row{}, Outcome{}, err
}

func (i *Ingester) logWithheld(ctx context.Context, eventID, partition string, windowID objectids.ObjectID) {
	// Ids only: the event, its partition and its window, never the person.
	i.logger.DebugContext(ctx, "security signal recorded with its person withheld (pending erasure)",
		"event_id", eventID, "partition", partition, "window_id", windowID)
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
			errors.Is(err, ErrInvalidEntry) || errors.Is(err, ErrRejected) ||
			errors.Is(err, errDuplicateReference) || errors.As(err, new(*foldedDuplicateError)) {
			return false, nil
		}
		return false, err
	}
	withheld := map[int]bool{}
	dropped := map[int][]FieldDrop{}
	var freshPrepared []prepared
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
		e, notes, err := i.entry(ctx, sp, p, facts)
		if err != nil {
			return fail(err)
		}
		firstOf[id] = k
		withheld[k] = notes.withheld
		dropped[k] = notes.drops
		fresh = append(fresh, k)
		entries = append(entries, e)
		freshPrepared = append(freshPrepared, p)
	}
	decisions, err := i.coalesceBatch(ctx, sp, freshPrepared, entries)
	if err != nil {
		return fail(err)
	}
	at := i.now()
	var (
		toAppend []Entry
		appendOf []int // indexes into fresh of toAppend
	)
	for j, d := range decisions {
		if d.capped != "" {
			continue
		}
		if d.first || d.standalone {
			toAppend = append(toAppend, entries[j])
			appendOf = append(appendOf, j)
			continue
		}
		if err := writeFoldedReference(ctx, sp, freshPrepared[j].in, d.windowID, at); err != nil {
			return fail(err)
		}
	}
	var appended []Row
	if len(toAppend) > 0 {
		if appended, err = i.appender.AppendAll(ctx, sp, toAppend); err != nil {
			return fail(err)
		}
	}
	rowOf := make([]Row, len(fresh))
	for n, j := range appendOf {
		rowOf[j] = appended[n]
		if err := writeReference(ctx, sp, freshPrepared[j].in.NoticeReference, appended[n].ID, objectids.ObjectID{}, at); err != nil {
			return fail(err)
		}
		if err := i.queueContactMail(ctx, sp, freshPrepared[j], appended[n], entries[j]); err != nil {
			return fail(err)
		}
	}
	if err := sp.Commit(ctx); err != nil {
		return false, fmt.Errorf("%w: release savepoint: %w", ErrAppendFailed, err)
	}
	for j, k := range fresh {
		d := decisions[j]
		out := Outcome{Withheld: withheld[k], WindowID: d.windowID, Coalesced: !d.first && !d.standalone && d.capped == "", Capped: d.capped, Dropped: dropped[k]}
		rows[k], outs[k] = rowOf[j], out
		if withheld[k] {
			i.logWithheld(ctx, freshPrepared[j].in.EventID, PartitionFor(freshPrepared[j].projectID), d.windowID)
		}
	}
	// A repeat of an event id inside the batch is a duplicate of its first.
	for k, n := range ready {
		id := uuid.MustParse(all[n].in.EventID).String()
		if first := firstOf[id]; first != k {
			// A repeat of a folded first carries its window.
			rows[k], outs[k] = rows[first], Outcome{Duplicate: true, Coalesced: outs[first].Coalesced, WindowID: outs[first].WindowID}
		}
	}
	return true, nil
}

// keepsClearClientKey reports whether a signal of signalType keeps the clear
// client key in the ledger's side column: the access.* types only. Every
// other type keeps only the chained keyed digest.
func keepsClearClientKey(signalType string) bool {
	return strings.HasPrefix(signalType, "access.")
}

// dedupLabels are the labels of in that its type names as part of its dedup
// key (Type.DedupLabels), sorted; nil for a type that names none.
func (i *Ingester) dedupLabels(in Input) []string {
	t, ok := i.registry.Lookup(in.Type)
	if !ok || len(t.DedupLabels) == 0 {
		return nil
	}
	var out []string
	for _, label := range in.Labels {
		for _, prefix := range t.DedupLabels {
			if strings.HasPrefix(label, prefix) {
				out = append(out, label)
				break
			}
		}
	}
	slices.Sort(out)
	return out
}
