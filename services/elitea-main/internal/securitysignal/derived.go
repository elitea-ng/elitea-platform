package securitysignal

// Derived signals (ADR-0058 decision 5, story E1.14a, issue #2355).
//
// The rule evaluator (package rules) writes a derived.* signal through the
// same ingest as any other signal, in the transaction of the raw signal that
// made the rule fire. It receives the writer as the DerivedWriter argument of
// RuleCounters.ObserveSignal: the Ingester passes itself, so the evaluator
// never holds an Ingester and neither needs the other to be built.
//
// A derived signal differs from a producer's signal in three ways:
//   - its actor is a subject surrogate the evaluator already holds (the group
//     it counted), never a user id: the evaluator sees entries, which carry
//     surrogates only. Append still checks that the subjects table issued
//     the surrogate. A surrogate pending erasure is withheld, as ingest does
//     for a producer's signal, and only that one: a pending subject becomes
//     {unknown, erased-subject}, a pending author or person target is left
//     out;
//   - it is never observed by the rule counters, so no rule counts it and
//     the hook never recurses;
//   - it carries the count of distinct members, the first and last time a
//     member was seen and at most 20 contributing event ids in the
//     coalescing fields (count, first_seen, last_seen, folded), and is never
//     coalesced.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// DerivedCategory is the category of every derived signal type.
const DerivedCategory = "derived"

// DerivedActorID is the actor of a derived signal whose group names no
// subject (a provenance, a digest, the deployment): the rule evaluator.
const DerivedActorID = "security-signal-rules"

// ErrNotDerived refuses a derived write of a type outside derived.*.
var ErrNotDerived = errors.New("security signal type is not a derived.* type")

// DerivedWriter writes one derived signal through ingest inside tx. It is
// idempotent on Derived.EventID, like every ingest. The writer the ingester
// hands to the rule counter hook queues the signal and returns an empty Row:
// the signal is written when the hook has returned, after the partition
// heads are locked (flushDerived), and Derived.Release runs if it could not
// be written.
type DerivedWriter interface {
	WriteDerived(ctx context.Context, tx pgx.Tx, d Derived) (Row, Outcome, error)
}

// Derived is one derived signal as the rule evaluator reports it.
type Derived struct {
	// EventID is deterministic (rule, group, window), so a retry stores one.
	EventID string
	Time    time.Time
	// Type is the rule's derived.* type; the registry must hold it.
	Type string
	// ProjectID is the one project of the members; SpansProjects puts the
	// signal in the platform partition.
	ProjectID     objectids.ProjectID
	SpansProjects bool
	// SubjectType and Subject name the group's subject: a person ("user" or
	// "principal") by its surrogate, or a system actor by its id. Empty:
	// the actor is the evaluator ({system, security-signal-rules}).
	SubjectType string
	Subject     string
	// SubjectAffected names the group's person as affected, not as the
	// subject: the person an injection reached, never its author
	// (derived.local_injection, ADR-0058 E9.11b).
	SubjectAffected bool
	// Target is the group's target, if the group has one.
	Target *Target
	// ExecutionID is the group's run, for a rule that groups by run
	// (derived.egress_probe): the signal's correlation names it. Empty
	// otherwise.
	ExecutionID string
	// Provenance is the group's provenance (kind, toolkit, MCP server,
	// document id, URL host, digest) and Author its author surrogate; never
	// self_supplied or claimed.
	Provenance *SignalProvenance
	// Count is the number of distinct members; FirstSeen and LastSeen span
	// them. Contributing lists at most 20 contributing event ids.
	Count        int64
	FirstSeen    time.Time
	LastSeen     time.Time
	Contributing []string
	Labels       []string
	// Release, when set, runs in tx when the signal could not be written
	// (the evaluator gives up its fire claim, so a later signal retries). An
	// error of Release fails the raw signal's ingest.
	Release func(ctx context.Context, tx pgx.Tx) error
}

// derivedQueue is the DerivedWriter of one ingest: it collects the derived
// signals the hook asks for.
type derivedQueue struct{ items []Derived }

func (q *derivedQueue) WriteDerived(_ context.Context, _ pgx.Tx, d Derived) (Row, Outcome, error) {
	q.items = append(q.items, d)
	return Row{}, Outcome{}, nil
}

// derivedProject is the owning project of a derived signal.
func derivedProject(d Derived) objectids.ProjectID {
	if d.SpansProjects || !d.ProjectID.Valid() {
		return objectids.ProjectID{}
	}
	return d.ProjectID
}

// flushDerived writes the queued derived signals. It first locks the
// partition heads of the raw signals (outer) and of the derived signals in
// ascending order, the order every writer takes them in. A derived signal
// that cannot be written is logged (ingest counted it), its Release runs and
// the raw signal goes on.
func (i *Ingester) flushDerived(ctx context.Context, tx pgx.Tx, q *derivedQueue, outer []objectids.ProjectID) error {
	if len(q.items) == 0 {
		return nil
	}
	projects := slices.Clone(outer)
	for _, d := range q.items {
		projects = append(projects, derivedProject(d))
	}
	slices.SortFunc(projects, objectids.ProjectID.Compare)
	for _, project := range slices.Compact(projects) {
		if err := i.appender.lockPartitionHead(ctx, tx, PartitionFor(project)); err != nil {
			return err
		}
	}
	items := q.items
	q.items = nil
	for _, d := range items {
		if _, _, err := i.WriteDerived(ctx, tx, d); err != nil {
			i.logger.WarnContext(ctx, "security signal rule fired but its derived signal was not written",
				"signal_type", d.Type, "event_id", d.EventID, "error", err)
			if d.Release != nil {
				if rerr := d.Release(ctx, tx); rerr != nil {
					return fmt.Errorf("%w: release a rule fire: %w", ErrAppendFailed, rerr)
				}
			}
		}
	}
	return nil
}

// derivedFacts marks an Input written by WriteDerived: the subject and the
// author are surrogates already, and the rule counters do not observe it.
type derivedFacts struct {
	subjectType string
	subject     string
	// subjectRole is the role the group's person has on the signal:
	// "subject", or "affected" for a rule that groups the person an
	// injection reached (Derived.SubjectAffected).
	subjectRole string
	author      string
}

// WriteDerived implements DerivedWriter.
func (i *Ingester) WriteDerived(ctx context.Context, tx pgx.Tx, d Derived) (Row, Outcome, error) {
	if categoryOf(d.Type) != DerivedCategory {
		err := reject("type", fmt.Errorf("%w: %s", ErrNotDerived, d.Type))
		i.countErr(ctx, err)
		return Row{}, Outcome{}, err
	}
	in := derivedInput(d)
	personTarget := ""
	if t := in.Target; t != nil && personActor(t.Type) {
		personTarget = t.ID
	}
	pending, err := pendingSurrogates(ctx, tx, in.derived.subject, in.derived.author, personTarget)
	if err != nil {
		i.countErr(ctx, err)
		return Row{}, Outcome{}, err
	}
	withheld := false
	if s := in.derived.subject; s != "" && pending[s] {
		// The group's person is pending erasure: the signal is stored with
		// the person withheld, never dropped.
		in.derived.subject, in.derived.subjectType = "", ""
		in.Actor = InputActor{Type: "unknown", ID: WithheldActorID, Role: in.derived.subjectRole}
		withheld = true
	}
	if a := in.derived.author; a != "" && pending[a] {
		// Only the author is withheld: the subject (if any) stays.
		in.derived.author = ""
		withheld = true
	}
	if personTarget != "" && pending[personTarget] {
		// Only the target person is withheld: the target is left out.
		in.Target = nil
		withheld = true
	}
	row, out, err := i.IngestWithOutcome(ctx, tx, in)
	out.Withheld = out.Withheld || (withheld && err == nil)
	return row, out, err
}

const pendingSurrogatesSQL = `
SELECT surrogate::text FROM elitea_runtime.security_signal_subjects
 WHERE surrogate::text = ANY ($1::text[]) AND erasure_pending`

// pendingSurrogates answers which of the surrogates are pending erasure, in
// a savepoint (a failed read leaves tx usable).
func pendingSurrogates(ctx context.Context, tx pgx.Tx, surrogates ...string) (map[string]bool, error) {
	var ask []string
	for _, s := range surrogates {
		if s != "" {
			ask = append(ask, s)
		}
	}
	out := map[string]bool{}
	if len(ask) == 0 {
		return out, nil
	}
	err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		rows, err := sp.Query(ctx, pendingSurrogatesSQL, ask)
		if err != nil {
			return err
		}
		pending, err := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, s := range pending {
			out[s] = true
		}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("%w: read subject erasure state: %w", ErrAppendFailed, err)
	}
	return out, nil
}

// derivedInput builds the Input of a derived signal.
func derivedInput(d Derived) Input {
	facts := &derivedFacts{subjectRole: "subject"}
	actor := InputActor{Type: "system", ID: DerivedActorID, Role: "subject"}
	switch {
	case d.Subject != "" && personActor(d.SubjectType):
		facts.subjectType, facts.subject = d.SubjectType, d.Subject
		if d.SubjectAffected {
			facts.subjectRole = "affected"
		}
	case d.Subject != "" && d.SubjectType != "":
		actor = InputActor{Type: d.SubjectType, ID: d.Subject, Role: "subject"}
	}
	in := Input{
		EventID: d.EventID, Time: d.Time, ProjectID: d.ProjectID, SpansProjects: d.SpansProjects,
		ExecutionID: d.ExecutionID, Actor: actor, Type: d.Type, Disposition: DispositionObserved, Labels: d.Labels,
		Origin: OriginServer, derived: facts,
		Summary: &Summary{Count: d.Count, FirstSeen: d.FirstSeen, LastSeen: d.LastSeen, Folded: d.Contributing},
	}
	if t := d.Target; t != nil {
		c := *t
		in.Target = &c
	}
	if p := d.Provenance; p != nil {
		in.Provenance = &InputProvenance{
			Kind: p.Kind, Toolkit: p.Toolkit, MCPServer: p.MCPServer, DocumentID: p.DocumentID,
			URLHost: p.URLHost, Digest: p.Digest,
		}
		facts.author = p.Author
	}
	return in
}
