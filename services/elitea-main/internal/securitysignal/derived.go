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
//     for a producer's signal (actor {unknown, erased-subject}, no author);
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
// idempotent on Derived.EventID, like every ingest.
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
	ProjectID     int64
	SpansProjects bool
	// SubjectType and Subject name the group's subject: a person ("user" or
	// "principal") by its surrogate, or a system actor by its id. Empty:
	// the actor is the evaluator ({system, security-signal-rules}).
	SubjectType string
	Subject     string
	// Target is the group's target, if the group has one.
	Target *Target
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
}

// derivedFacts marks an Input written by WriteDerived: the subject and the
// author are surrogates already, and the rule counters do not observe it.
type derivedFacts struct {
	subjectType string
	subject     string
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
	row, out, err := i.IngestWithOutcome(ctx, tx, in)
	if errors.Is(err, ErrSubjectErasurePending) {
		// The group's person (or the author) is pending erasure: store the
		// signal with the person withheld, never drop it.
		in.derived = &derivedFacts{}
		in.Actor = InputActor{Type: "unknown", ID: WithheldActorID, Role: "subject"}
		row, out, err = i.IngestWithOutcome(ctx, tx, in)
		out.Withheld = err == nil
	}
	return row, out, err
}

// derivedInput builds the Input of a derived signal.
func derivedInput(d Derived) Input {
	facts := &derivedFacts{}
	actor := InputActor{Type: "system", ID: DerivedActorID, Role: "subject"}
	switch {
	case d.Subject != "" && personActor(d.SubjectType):
		facts.subjectType, facts.subject = d.SubjectType, d.Subject
	case d.Subject != "" && d.SubjectType != "":
		actor = InputActor{Type: d.SubjectType, ID: d.Subject, Role: "subject"}
	}
	in := Input{
		EventID: d.EventID, Time: d.Time, ProjectID: d.ProjectID, SpansProjects: d.SpansProjects,
		Actor: actor, Type: d.Type, Disposition: DispositionObserved, Labels: d.Labels,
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
