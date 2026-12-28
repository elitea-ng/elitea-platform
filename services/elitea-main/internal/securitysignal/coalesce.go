package securitysignal

// Coalescing windows (ADR-0058 decision 4, story E0.5a, issue #2329).
//
// A flood of equal signals must not fill the chain or a sink's licence, and
// the rules must still see every signal. For one raw signal, in this order
// and inside the ingest savepoint of the caller's transaction:
//
//  1. the rule counters see it (RuleCounters, the evaluator of E1.14a in
//     package rules); a derived signal the evaluator writes through the
//     DerivedWriter it is handed is not observed again;
//  2. the first signal of a window key in a window is written to the ledger,
//     chained and ready to export, and opens the window row;
//  3. every later signal of the key in the window only updates that row (the
//     count, last_seen and the folded lists of at most 20 event ids, run ids
//     and conversation ids) and writes no ledger row; its notice reference
//     resolves to the window;
//  4. the sweeper (E0.5b) closes the window and writes one summary signal
//     (Input.Summary), which is never coalesced itself.
//
// Decisions (owner, 2026-12-02, reversible):
//   - Windows are fixed and aligned on the epoch clock in UTC:
//     [k*W, (k+1)*W). A one-day window is a UTC calendar day. A signal
//     exactly at an edge belongs to the next window only, and a window that
//     ended but is not swept yet never blocks the next one: the row key is
//     the window key plus the window start.
//   - The window is chosen by Main's ingest clock (IngesterConfig.Now), not
//     by the producer's signal time, so a late batch cannot reopen an old
//     window. first_seen and last_seen record signal times.
//   - The window key is the dedup key (which holds the client key for a
//     signal with no subject), or for a type whose registry key is
//     KeySubject a keyed digest of the type, the owning partition and the
//     subject surrogate. Both hold the owning partition, so a window never
//     folds another project's ids. A signal whose person is withheld
//     (pending erasure) has no surrogate and uses its no-subject dedup key:
//     there is no per-person window for it.
//   - A folded signal writes no ledger row, so the event-id idempotency of
//     the ledger cannot see it. A redelivered folded signal is recognised by
//     its notice reference when it carries one (unique), and otherwise only
//     while its event id is among the 20 folded ids of its window or of the
//     key's previous window (a redelivery just after the window rolled
//     over). Past that a redelivery is counted again (or, in a later window,
//     written as a new first row): the counts are at least the number of
//     distinct signals, never fewer. A reference that provably belongs to
//     another signal (another event id on the ledger row, or a window that
//     lists all its folded ids and not this one) does not make a duplicate:
//     the signal is stored without it.
//   - A window the sweeper already closed takes no more folds: a late signal
//     for it (replica clock skew) is written to the ledger on its own.
//
// Locks: every writer locks the partition head before a window row, and a
// batch locks its partitions in ascending order and then its window rows in
// ascending key order, so coalescing adds no new deadlock between writers.
// Nothing lives in memory: a replica that stops loses nothing.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// RuleCounters sees every raw signal before coalescing (ADR-0058 decision 4
// step 1; the counters are E1.14a's, package rules). It runs inside the
// ingest savepoint: an error rejects nothing but fails the ingest, and
// leaves the caller's transaction usable. A summary signal is not a raw
// signal and is not observed, and neither is a derived signal written
// through w.
//
// w writes a derived signal through ingest in the same transaction
// (derived.go). The ingester hands a writer over here rather than the
// evaluator holding an ingester, so building one never needs the other. The
// writer queues the signal: it is written after the hook returns, once the
// ingester holds the partition heads of the raw signals and of the derived
// ones in ascending order (lock order: rule groups, then partition heads,
// then window rows).
type RuleCounters interface {
	ObserveSignal(ctx context.Context, tx pgx.Tx, e Entry, w DerivedWriter) error
}

// RuleCounterLocker is implemented by a RuleCounters that takes locks per
// rule group: a batch calls LockGroups with every raw entry before any
// ObserveSignal, so the groups of a batch are locked in one global order.
// Locks taken again by ObserveSignal are already held.
type RuleCounterLocker interface {
	LockGroups(ctx context.Context, tx pgx.Tx, entries []Entry) error
}

// ErrInvalidReference refuses a notice reference that is not 32 lower-case
// hex characters (reference.go).
var ErrInvalidReference = errors.New("security signal notice reference is not 32 lower-case hex characters")

// errDuplicateReference: the notice reference is already stored, so this
// signal was handled before (a redelivery). The savepoint is rolled back.
var errDuplicateReference = errors.New("security signal notice reference already stored")

// foldedDuplicateError: the event id is already folded into the window (a
// redelivery). The savepoint is rolled back.
type foldedDuplicateError struct{ windowID objectids.ObjectID }

func (e *foldedDuplicateError) Error() string {
	return fmt.Sprintf("security signal already folded into window %s", e.windowID)
}

// windowSpec is the window one signal falls in.
type windowSpec struct {
	key        string
	start, end time.Time
}

// WindowStart is the start of the aligned window of length w that holds now:
// a multiple of w since the Unix epoch, in UTC. The coalescing windows and
// the rule fire windows (package rules) both use it, so they align.
func WindowStart(now time.Time, w time.Duration) time.Time {
	n, d := now.UnixNano(), w.Nanoseconds()
	k := n / d
	if n%d < 0 {
		k--
	}
	return time.Unix(0, k*d).UTC()
}

// windowOf is the window of an entry at the ingest clock's now.
func (i *Ingester) windowOf(p prepared, e Entry, now time.Time) (windowSpec, error) {
	w, keyKind, err := i.registry.WindowFor(e.Signal.Type)
	if err != nil {
		return windowSpec{}, reject("type", err)
	}
	if t, ok := i.registry.Lookup(e.Signal.Type); ok && t.Window == 0 && p.window > 0 {
		// The section's window (ADR-0058 decision 8) applies to a type
		// that sets none of its own.
		w = p.window
	}
	key := e.Signal.DedupKey
	if keyKind == KeySubject && personActor(e.Actor.Type) && e.Actor.ID != "" {
		if key, err = subjectWindowKey(i.keys, e.Signal.Type, p.projectID, e.Actor.ID); err != nil {
			return windowSpec{}, reject(ReasonKeyMissing, err)
		}
	}
	start := WindowStart(now, w)
	return windowSpec{key: key, start: start, end: start.Add(w)}, nil
}

// upsertWindowSQL decides first or fold in one statement: two replicas
// racing on one new key serialise on the unique (window_key, window_start),
// and exactly one inserts. The update is refused (no row returned) for a
// closed window and for an event id the window already holds.
const upsertWindowSQL = `
INSERT INTO elitea_runtime.security_signal_windows AS w
    (window_key, window_start, window_end, partition, project_id, signal_type,
     first_event_id, first_seen, last_seen)
VALUES ($1, $2, $3, $4, $5, $6, $7::text::uuid, $8, $8)
ON CONFLICT (window_key, window_start) DO UPDATE SET
    count = w.count + $11,
    first_seen = LEAST(w.first_seen, EXCLUDED.first_seen),
    last_seen = GREATEST(w.last_seen, EXCLUDED.last_seen),
    folded_event_ids = CASE WHEN cardinality(w.folded_event_ids) < 20
        THEN array_append(w.folded_event_ids, EXCLUDED.first_event_id)
        ELSE w.folded_event_ids END,
    folded_run_ids = CASE WHEN $9::text IS NOT NULL AND cardinality(w.folded_run_ids) < 20
                           AND NOT ($9::text = ANY (w.folded_run_ids))
        THEN array_append(w.folded_run_ids, $9::text)
        ELSE w.folded_run_ids END,
    folded_conversation_ids = CASE WHEN $10::text IS NOT NULL AND cardinality(w.folded_conversation_ids) < 20
                                    AND NOT ($10::text::uuid = ANY (w.folded_conversation_ids))
        THEN array_append(w.folded_conversation_ids, $10::text::uuid)
        ELSE w.folded_conversation_ids END,
    updated_at = clock_timestamp()
 WHERE w.closed_at IS NULL
   AND w.partition = EXCLUDED.partition
   AND w.first_event_id <> EXCLUDED.first_event_id
   AND NOT (EXCLUDED.first_event_id = ANY (w.folded_event_ids))
RETURNING id, (xmax = 0) AS inserted`

// windowStateSQL explains a refused update; the row is locked by the
// refused upsert, so it cannot change before this read.
const windowStateSQL = `
SELECT id, closed_at IS NOT NULL, partition,
       first_event_id = $3::text::uuid OR $3::text::uuid = ANY (folded_event_ids)
  FROM elitea_runtime.security_signal_windows
 WHERE window_key = $1 AND window_start = $2`

// previousWindowHoldsSQL finds the event id among the folded ids of the
// key's previous window.
const previousWindowHoldsSQL = `
SELECT id FROM elitea_runtime.security_signal_windows
 WHERE window_key = $1 AND window_start = $2 AND $3::text::uuid = ANY (folded_event_ids)`

// windowDecision is what the window said about one signal.
type windowDecision struct {
	windowID objectids.ObjectID
	// first: the signal opened the window and goes to the ledger.
	first bool
	// standalone: the window is closed; the signal goes to the ledger and
	// is not part of any window.
	standalone bool
	// capped: a pre-authentication signal the row cap refused (rowcap.go,
	// the reason); it writes no row and opens no window.
	capped string
}

// decide upserts the window row of one entry. The caller holds the entry's
// partition head lock. n is the signals the entry stands for (weight: a
// pre-authentication aggregation entry stands for its count), which a fold
// adds to the window's count, so the summary counts every signal.
func decide(ctx context.Context, tx pgx.Tx, w windowSpec, e Entry, n int64) (windowDecision, error) {
	partition := PartitionFor(e.ProjectID)
	var runID, conversationID *string
	if c := e.Correlation; c != nil {
		if c.CorrelationID != "" {
			runID = &c.CorrelationID
		}
		if c.ConversationID != "" {
			conversationID = &c.ConversationID
		}
	}
	var (
		id       objectids.ObjectID
		inserted bool
	)
	err := tx.QueryRow(ctx, upsertWindowSQL, w.key, w.start, w.end, partition, e.ProjectID, e.Signal.Type,
		e.EventID, e.Time, runID, conversationID, max(n, 1)).Scan(&id, &inserted)
	if err == nil && inserted {
		// A redelivery of a signal folded into the key's previous window,
		// arriving after the window rolled over, is not a new first row.
		var previous objectids.ObjectID
		perr := tx.QueryRow(ctx, previousWindowHoldsSQL, w.key, w.start.Add(-w.end.Sub(w.start)), e.EventID).Scan(&previous)
		switch {
		case perr == nil:
			return windowDecision{}, &foldedDuplicateError{windowID: previous}
		case !errors.Is(perr, pgx.ErrNoRows):
			return windowDecision{}, fmt.Errorf("%w: read previous coalescing window: %w", ErrAppendFailed, perr)
		}
	}
	if err == nil {
		return windowDecision{windowID: id, first: inserted}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return windowDecision{}, fmt.Errorf("%w: coalescing window: %w", ErrAppendFailed, err)
	}
	var (
		closed, held bool
		owner        string
	)
	if err := tx.QueryRow(ctx, windowStateSQL, w.key, w.start, e.EventID).Scan(&id, &closed, &owner, &held); err != nil {
		return windowDecision{}, fmt.Errorf("%w: read coalescing window: %w", ErrAppendFailed, err)
	}
	switch {
	case held:
		return windowDecision{}, &foldedDuplicateError{windowID: id}
	case owner != partition:
		// The key holds the owning partition, so this needs a forged row.
		return windowDecision{}, fmt.Errorf("%w: coalescing window %s belongs to another partition", ErrAppendFailed, id)
	case closed:
		return windowDecision{standalone: true}, nil
	default:
		return windowDecision{}, fmt.Errorf("%w: coalescing window %s refused an open fold", ErrAppendFailed, id)
	}
}

const insertReferenceSQL = `
INSERT INTO elitea_runtime.security_signal_references (reference, signal_id, window_id, created_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (reference) DO NOTHING
RETURNING 1`

// insertWindowReferenceOnceSQL stores a reference for a window that has
// none yet: the reference ingest minted for a folded signal.
const insertWindowReferenceOnceSQL = `
INSERT INTO elitea_runtime.security_signal_references (reference, signal_id, window_id, created_at)
SELECT $1, NULL, $2, $3
 WHERE NOT EXISTS (SELECT 1 FROM elitea_runtime.security_signal_references WHERE window_id = $2)
ON CONFLICT (reference) DO NOTHING`

// referenceRow is one row of security_signal_references: two ids and a
// time. No field can hold a user id or an address (coalesce_test.go).
type referenceRow struct {
	Reference uuid.UUID
	SignalID  *int64
	WindowID  *objectids.ObjectID
	CreatedAt time.Time
}

// writeFoldedReference stores the reference of a signal folded into the
// window windowID. A producer's reference (a person was shown it) is always
// stored, so it resolves. A reference ingest minted (no one was shown it) is
// stored only while the window has none: an administrator needs one
// reference per window, and a flood of refusals must not add one row per
// signal (E6.8 review).
func writeFoldedReference(ctx context.Context, tx pgx.Tx, in Input, windowID objectids.ObjectID, at time.Time) error {
	if !in.referenceMinted {
		return writeReference(ctx, tx, in.NoticeReference, 0, windowID, at)
	}
	ref, err := referenceUUID(in.NoticeReference)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrAppendFailed, err)
	}
	if _, err := tx.Exec(ctx, insertWindowReferenceOnceSQL, ref, windowID, at.UTC()); err != nil {
		return fmt.Errorf("%w: notice reference: %w", ErrAppendFailed, err)
	}
	return nil
}

// writeReference stores a notice reference for a ledger row (signalID) or a
// window (windowID). An empty reference writes nothing.
func writeReference(ctx context.Context, tx pgx.Tx, reference string, signalID int64, windowID objectids.ObjectID, at time.Time) error {
	if reference == "" {
		return nil
	}
	ref, err := referenceUUID(reference)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrAppendFailed, err)
	}
	r := referenceRow{Reference: ref, CreatedAt: at.UTC()}
	if signalID != 0 {
		r.SignalID = &signalID
	} else {
		r.WindowID = &windowID
	}
	var one int
	err = tx.QueryRow(ctx, insertReferenceSQL, r.Reference, r.SignalID, r.WindowID, r.CreatedAt).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return errDuplicateReference
	}
	if err != nil {
		return fmt.Errorf("%w: notice reference: %w", ErrAppendFailed, err)
	}
	return nil
}

// observe runs the rule counter hook for a raw signal. A derived signal the
// hook asks for is queued on q and written by flushDerived once the
// partition heads are locked.
func (i *Ingester) observe(ctx context.Context, tx pgx.Tx, p prepared, e Entry, q *derivedQueue) error {
	if i.counters == nil || p.in.Summary != nil || p.in.derived != nil {
		return nil
	}
	if err := i.counters.ObserveSignal(ctx, tx, e, q); err != nil {
		return fmt.Errorf("%w: rule counters: %w", ErrAppendFailed, err)
	}
	return nil
}

// coalesceOne runs steps 1 to 3 for a single signal. It returns the window
// decision; a summary signal is never coalesced (zero decision, first), and
// neither is a signal of a type that never coalesces (standalone, after the
// rule counters saw it).
func (i *Ingester) coalesceOne(ctx context.Context, tx pgx.Tx, p prepared, e Entry) (windowDecision, error) {
	q := &derivedQueue{}
	if err := i.observe(ctx, tx, p, e, q); err != nil {
		return windowDecision{}, err
	}
	if err := i.flushDerived(ctx, tx, q, []objectids.ProjectID{e.ProjectID}); err != nil {
		return windowDecision{}, err
	}
	if p.in.Summary != nil {
		return windowDecision{first: true}, nil
	}
	if i.neverCoalesced(e) {
		capped, err := i.capRow(ctx, tx, p, e, windowSpec{}, true)
		if err != nil || capped != "" {
			return windowDecision{capped: capped}, err
		}
		return windowDecision{standalone: true}, nil
	}
	w, err := i.windowOf(p, e, i.now())
	if err != nil {
		return windowDecision{}, err
	}
	if err := i.appender.lockPartitionHead(ctx, tx, PartitionFor(e.ProjectID)); err != nil {
		return windowDecision{}, err
	}
	capped, err := i.capRow(ctx, tx, p, e, w, false)
	if err != nil || capped != "" {
		return windowDecision{capped: capped}, err
	}
	return decide(ctx, tx, w, e, weight(p.in))
}

// neverCoalesced: the entry's type is registered with NoCoalesce, so the
// signal is its own ledger row and takes no window.
func (i *Ingester) neverCoalesced(e Entry) bool {
	t, ok := i.registry.Lookup(e.Signal.Type)
	return ok && t.NoCoalesce
}

// coalesceBatch runs steps 1 to 3 for the new entries of a batch: the hook
// in input order, the partition heads in ascending order, then the window
// rows in ascending key order (stable, so the first of a key in the batch
// opens its window).
func (i *Ingester) coalesceBatch(ctx context.Context, tx pgx.Tx, ps []prepared, entries []Entry) ([]windowDecision, error) {
	decisions := make([]windowDecision, len(entries))
	if locker, ok := i.counters.(RuleCounterLocker); ok && len(entries) > 0 {
		// The rule groups of the whole batch, in one order, before any
		// count: two batches never take them in opposite orders.
		var raw []Entry
		for k := range entries {
			if ps[k].in.Summary == nil && ps[k].in.derived == nil {
				raw = append(raw, entries[k])
			}
		}
		if err := locker.LockGroups(ctx, tx, raw); err != nil {
			return nil, fmt.Errorf("%w: rule counters: %w", ErrAppendFailed, err)
		}
	}
	q := &derivedQueue{}
	for k := range entries {
		if err := i.observe(ctx, tx, ps[k], entries[k], q); err != nil {
			return nil, err
		}
	}
	projects := make([]objectids.ProjectID, 0, len(entries))
	specs := make([]windowSpec, len(entries))
	var order []int
	for k, e := range entries {
		// Every partition of the batch, a summary's too, is locked before
		// any window row.
		projects = append(projects, e.ProjectID)
		if ps[k].in.Summary != nil {
			decisions[k] = windowDecision{first: true}
			continue
		}
		if i.neverCoalesced(e) {
			decisions[k] = windowDecision{standalone: true}
			continue
		}
		w, err := i.windowOf(ps[k], e, i.now())
		if err != nil {
			return nil, err
		}
		specs[k] = w
		order = append(order, k)
	}
	if len(q.items) > 0 {
		// flushDerived locks the batch's partitions with the derived ones,
		// ascending, before it writes.
		if err := i.flushDerived(ctx, tx, q, projects); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(projects, objectids.ProjectID.Compare)
	for n, project := range projects {
		if n > 0 && projects[n-1] == project {
			continue
		}
		if err := i.appender.lockPartitionHead(ctx, tx, PartitionFor(project)); err != nil {
			return nil, err
		}
	}
	sort.SliceStable(order, func(a, b int) bool {
		x, y := specs[order[a]], specs[order[b]]
		if x.key != y.key {
			return x.key < y.key
		}
		return x.start.Before(y.start)
	})
	for k := range entries {
		// The row caps of the signals that never coalesce, in input order.
		if !decisions[k].standalone {
			continue
		}
		capped, err := i.capRow(ctx, tx, ps[k], entries[k], windowSpec{}, true)
		if err != nil {
			return nil, err
		}
		if capped != "" {
			decisions[k] = windowDecision{capped: capped}
		}
	}
	for _, k := range order {
		// Each cap is decided just before its window, so an earlier entry
		// of the batch that opened the window makes this one a fold.
		capped, err := i.capRow(ctx, tx, ps[k], entries[k], specs[k], false)
		if err != nil {
			return nil, err
		}
		if capped != "" {
			decisions[k] = windowDecision{capped: capped}
			continue
		}
		d, err := decide(ctx, tx, specs[k], entries[k], weight(ps[k].in))
		if err != nil {
			return nil, err
		}
		decisions[k] = d
	}
	return decisions, nil
}

// Reference is what a notice reference resolves to: a ledger signal, or a
// coalescing window (and the window's summary once the sweeper wrote it).
type Reference struct {
	// SignalID is the ledger row, or 0 for a window.
	SignalID int64
	// WindowID is the coalescing window, or the zero id for a ledger row.
	WindowID objectids.ObjectID
	// SummarySignalID is the window's summary signal, 0 until the sweeper
	// (E0.5b) writes it.
	SummarySignalID int64
	// Partition owns the signal or the window: a reader resolves a
	// reference only for a partition it may view (E5.2).
	Partition string
	CreatedAt time.Time
}

// Querier is what ResolveReference reads through: a pool, a connection or a
// transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const resolveReferenceSQL = `
SELECT COALESCE(r.signal_id, 0), COALESCE(r.window_id, '00000000-0000-0000-0000-000000000000'::uuid), COALESCE(w.summary_signal_id, 0),
       COALESCE(s.partition, w.partition), r.created_at
  FROM elitea_runtime.security_signal_references r
  LEFT JOIN elitea_runtime.security_signals s ON s.id = r.signal_id
  LEFT JOIN elitea_runtime.security_signal_windows w ON w.id = r.window_id
 WHERE r.reference = $1`

// ResolveReference looks a notice reference up. ok is false when no signal
// or window holds it. It does no access check: the read API (E5.2) scopes by
// Reference.Partition.
func ResolveReference(ctx context.Context, q Querier, reference string) (Reference, bool, error) {
	// A person copies the reference into a ticket: surrounding space and
	// upper case are forgiven here; what is stored is always the strict form.
	ref, err := referenceUUID(strings.ToLower(strings.TrimSpace(reference)))
	if err != nil {
		return Reference{}, false, err
	}
	var r Reference
	err = q.QueryRow(ctx, resolveReferenceSQL, ref).Scan(&r.SignalID, &r.WindowID, &r.SummarySignalID, &r.Partition, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Reference{}, false, nil
	}
	if err != nil {
		return Reference{}, false, fmt.Errorf("resolve security signal reference: %w", err)
	}
	return r, true, nil
}
