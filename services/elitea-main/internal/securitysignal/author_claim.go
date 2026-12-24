package securitysignal

// The author claim check at ingest (ADR-0058 decision 3, "Author"; story
// E1.18b, issue #2652).
//
// Main marks each attachment, skill and message of a run input with its
// source record and author_is_actor (E1.18a, #2566); the worker copies both
// into the envelope header and the gateway types a finding inside an
// envelope marked author_is_actor as the person's own turn: a
// content.jailbreak with the person as subject whose provenance names the
// record and claims self_supplied (found_in:self_supplied). The gateway
// believes the header because the worker is a trusted assembler. Main does
// not: a worker that sets the mark on a part Main did not mark would make a
// reader the actor of an attack they only read.
//
// So ingest recomputes the mark from its own record before anything reads
// the type: the record's author (the resolvers of author.go, in the owning
// project's tenant schema) must be the signal's actor. Records, not a copy
// of the run input: the author of a stored record does not change, so the
// recomputation is the value Main marked; a record deleted since the run
// cannot be verified.
//
// A claim that does not verify is refused:
//   - the signal is stored as content.prompt_injection with the actor
//     affected, as for any other envelope;
//   - the claim is removed: the self_supplied flag, the found_in:self_supplied
//     label and the source record (so the refused signal names no author: a
//     claim a worker made up never names a person);
//   - elitea_security_signals_author_claim_refused_total moves, with reason
//     not_author (the record names another person) or unverifiable (no
//     record, a record Main does not know, a kind with no author record, a
//     failed read, or a reconciled verdict row, which keeps no record).
//
// The refusal is counted, never signalled: a hostile worker cannot produce
// signals by lying. The check runs on the ingest path, off the model
// request; its errors never reach a model call.
//
// The other direction is only counted (owner decision for #2652): an
// injection whose record names the actor as its author, on an envelope the
// worker did not mark, keeps its type (reason mark_missing). Naming a person
// as the actor of a jailbreak needs a positive claim that Main verifies,
// never Main's records alone.

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// MetricAuthorClaimRefused counts the author claims ingest refused, and the
// author marks it found missing.
const MetricAuthorClaimRefused = "elitea_security_signals_author_claim_refused_total"

// The reasons of elitea_security_signals_author_claim_refused_total.
const (
	// AuthorClaimNotAuthor: the record names another person.
	AuthorClaimNotAuthor = "not_author"
	// AuthorClaimUnverifiable: no record Main can read names an author.
	AuthorClaimUnverifiable = "unverifiable"
	// AuthorClaimMarkMissing: an injection whose record names the actor,
	// on an envelope the worker did not mark (counted only, the type is
	// kept).
	AuthorClaimMarkMissing = "mark_missing"
)

// AuthorClaimReasons is the closed set of the reason label.
var AuthorClaimReasons = []string{AuthorClaimNotAuthor, AuthorClaimUnverifiable, AuthorClaimMarkMissing}

// resolvedAuthor is the author ingest read for a source record in prepare,
// handed to entry so the record is read once.
type resolvedAuthor struct {
	ref          authorRef
	lookupFailed bool
}

// verifyAuthorClaim checks the author claim of in (Input.authorClaim) and
// returns the input to store, the claim outcome to count ("" when the claim
// verified) and the author it read.
//
// With no transaction there is no record to read: the claim is refused as
// unverifiable.
func (i *Ingester) verifyAuthorClaim(ctx context.Context, tx pgx.Tx, in Input) (Input, string, *resolvedAuthor) {
	var (
		ref    authorRef
		failed = true
	)
	if tx != nil {
		ref, failed = i.recordAuthor(ctx, tx, in)
	}
	resolved := &resolvedAuthor{ref: ref, lookupFailed: failed}
	if personActor(in.Actor.Type) && ref.userID > 0 && ref.userID == in.Actor.UserID {
		return in, "", resolved
	}
	reason := AuthorClaimUnverifiable
	if ref.userID > 0 {
		reason = AuthorClaimNotAuthor
	}
	i.logger.WarnContext(ctx, "security signal author claim refused at ingest; stored as an injection",
		"event_id", in.EventID, "reason", reason)
	in.Type = TypePromptInjection
	in.Actor.Role = "affected"
	in.authorClaim = false
	self := guardrailoutcome.FoundInLabel(guardrailoutcome.FoundInSelfSupplied)
	in.Labels = slices.DeleteFunc(slices.Clone(in.Labels), func(l string) bool { return l == self })
	if pv := in.Provenance; pv != nil {
		c := *pv
		c.SourceRecordID, c.SelfSupplied, c.AuthorUserID = "", nil, 0
		in.Provenance = &c
	}
	// The record is dropped: entry resolves no author.
	return in, reason, &resolvedAuthor{ref: authorRef{named: true}}
}

// markMissing reports an injection of the gateway whose record names the
// actor as its author: the mark the worker should have copied is missing.
func markMissing(in Input, author *resolvedAuthor) bool {
	return author != nil && in.producer == "gateway" && in.Type == TypePromptInjection &&
		personActor(in.Actor.Type) && author.ref.userID > 0 && author.ref.userID == in.Actor.UserID
}

// recordAuthor reads the author of the provenance's source record. It is
// authorOf for an input that is not prepared yet: the owning project of a
// prompt attack is the signal's project (content.* is never platform).
func (i *Ingester) recordAuthor(ctx context.Context, tx pgx.Tx, in Input) (authorRef, bool) {
	projectID := in.ProjectID
	if in.SpansProjects {
		projectID = objectids.ProjectID{}
	}
	return i.authorOf(ctx, tx, prepared{in: in, projectID: projectID})
}

// countAuthorClaim counts one claim outcome (deferred like countSignal).
func (m *SignalMetrics) countAuthorClaim(ctx context.Context, reason string) {
	if m == nil || reason == "" {
		return
	}
	if d := deferredFrom(ctx, m); d != nil {
		d.add(func() { m.addClosed(m.authorClaims, reason, 1) })
		return
	}
	m.addClosed(m.authorClaims, reason, 1)
}
