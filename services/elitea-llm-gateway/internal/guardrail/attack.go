package guardrail

// attack.go — the origin, part and provenance of a prompt-attack verdict
// (ADR-0058 decision 3, "Type follows origin, not role"; story E1.6b, issue
// 2647).
//
// A verdict reports a prompt attack when its detector fills the
// prompt_injection slot, or when a finding is labelled prompt_injection
// (guardrailoutcome.IsPromptAttack). On the input stage the pipeline adds
// two labels to such a verdict, from the part list only (SplitInput: the
// verified assembler and the honoured part kinds), never from a finding or
// from request text:
//
//   - origin:server on a request a trusted assembler built,
//     origin:client_attested on one a registered desktop signed (E9.11b,
//     issue 2703; Part.Attested), origin:client on any other;
//   - found_in:<kind> for each honoured kind of part that holds an attack
//     finding (user_turn, tool_result, envelope). On a request that is not
//     trusted every part is a user_turn.
//
// guardrailoutcome.PromptAttack turns the two into the signal type: an
// attack only in untrusted content of a trusted request is
// content.prompt_injection with the actor affected; one in the caller's own
// turn (also together with untrusted content), or anywhere on a request that
// is not trusted, is content.jailbreak with the actor as subject. The labels
// are stored with the verdict row, so the reconcile routine of elitea-main
// types a stored row exactly as the gateway did.
//
// A content.prompt_injection verdict also carries the provenance of the
// first untrusted part with an attack finding (the lowest part, then the
// lowest start): the provenance kind, the toolkit (the envelope's source of
// a tool result or a retrieved chunk), the document id and the source
// record id from the envelope header, and the keyed digest of the part's
// untrusted text (Env.ContentDigest; none when the content digest key is
// missing). A jailbreak typed from the caller's typed turn, or on a request
// that is not trusted, carries none: its text is the caller's, and the
// provenance of a request that is not trusted is only what a client claimed.
//
// Author typing (ADR-0058 decision 3, "Author"; E1.18b, issue 2652): a
// finding inside an envelope whose header says author_is_actor (an
// attachment, a skill or a message of the asking person, marked by Main) is
// found_in:self_supplied, which types as content.jailbreak with the actor as
// subject, like typed text. Such a jailbreak (with no finding in the typed
// turn) carries the provenance of the first self-supplied part with
// SelfSupplied set: Main verifies the claim against the source record.

import (
	"slices"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

// The provenance kinds of ADR-0058 decision 1 (signal.provenance.kind) that
// the gateway names.
const (
	ProvenanceToolResult         = "tool_result"
	ProvenanceRetrieval          = "retrieval"
	ProvenanceAttachment         = "attachment"
	ProvenanceSkill              = "skill"
	ProvenanceParticipantMessage = "participant_message"
	ProvenanceSubagentBrief      = "subagent_brief"
)

// headerProvenanceKinds maps the envelope header's provenance field (the
// worker's untrusted::Provenance) to the ADR's provenance kind.
var headerProvenanceKinds = map[string]string{
	"tool":       ProvenanceToolResult,
	"chunk":      ProvenanceRetrieval,
	"attachment": ProvenanceAttachment,
	"skill":      ProvenanceSkill,
	"message":    ProvenanceParticipantMessage,
	"brief":      ProvenanceSubagentBrief,
}

// Provenance is where the content of a prompt-injection finding came from.
// Every value is a header field of the envelope (bounded by the envelope
// grammar and checked again by the signal's grammar) or a keyed digest;
// never the content.
type Provenance struct {
	Kind           string
	Toolkit        string
	DocumentID     string
	SourceRecordID string
	// Digest is the keyed digest of the part's untrusted text, "<key
	// id>:<64 hex>"; empty without the content digest key.
	Digest string
	// SelfSupplied is the claim of a content.jailbreak found only in
	// content the asking person supplied (the envelope header's
	// author_is_actor, which Main wrote into the run input): Main checks it
	// against the source record at ingest and refuses it when the record
	// does not name the actor (E1.18b, issue 2652).
	SelfSupplied bool
}

// attackFinding reports whether a finding of d reports a prompt attack.
func attackFinding(d *Detector, f Finding) bool {
	return d.Slot == SlotPromptInjection || f.Label == guardrailoutcome.LabelPromptInjection
}

// attackTyping is the origin and found_in labels of a prompt-attack verdict
// with the attack spans found, and the provenance when the attack is only in
// untrusted content of a trusted request. kinds nil (an output, a single
// content) types nothing.
func attackTyping(kinds []Part, found []partSpan, digest func(string) string) ([]string, *Provenance) {
	if len(kinds) == 0 {
		return nil, nil
	}
	if slices.ContainsFunc(kinds, func(p Part) bool { return p.Claimed != "" }) {
		// No trusted assembler built the request: every part is the
		// caller's own turn whatever the client claimed (claimed_part).
		return []string{guardrailoutcome.OriginLabel(guardrailoutcome.OriginClient),
			guardrailoutcome.FoundInLabel(guardrailoutcome.FoundInUserTurn)}, nil
	}
	if len(found) == 0 {
		// Nothing placed in a part: no typing, so no signal, rather than
		// blaming the caller (origin server with no found_in would type as
		// the caller's jailbreak).
		return nil, nil
	}
	origin := guardrailoutcome.OriginServer
	if slices.ContainsFunc(kinds, func(p Part) bool { return p.Attested }) {
		// A registered desktop signed the request (E9.11b): its parts are
		// honoured, and attested is never server. guardrailoutcome types
		// a finding only in its untrusted parts as an injection the person
		// met (client_attested), and any other as their own (client).
		origin = guardrailoutcome.OriginClientAttested
	}
	labels := []string{guardrailoutcome.OriginLabel(origin)}
	var (
		seen        = map[string]bool{}
		first, self *partSpan
	)
	for i := range found {
		s := found[i]
		k := string(partAt(kinds, s.part).kind())
		if k != string(PartUserTurn) && selfSupplied(envelopeAt(partAt(kinds, s.part), s.start)) {
			k = guardrailoutcome.FoundInSelfSupplied
			if self == nil || s.before(*self) {
				self = &s
			}
		}
		if !seen[k] {
			seen[k] = true
			labels = append(labels, guardrailoutcome.FoundInLabel(k))
		}
		if k != string(PartUserTurn) && k != guardrailoutcome.FoundInSelfSupplied && (first == nil || s.before(*first)) {
			first = &s
		}
	}
	switch {
	case seen[string(PartUserTurn)]:
		// The caller's typed text: no provenance (it is theirs).
		return labels, nil
	case self != nil:
		// The caller's own content in an envelope Main marked
		// author_is_actor: a jailbreak whose provenance names the part
		// and claims self_supplied, which Main verifies at ingest
		// against its own record (E1.18b, issue 2652).
		p := partProvenance(envelopeAt(partAt(kinds, self.part), self.start), digest)
		p.SelfSupplied = true
		return labels, p
	case first == nil:
		return labels, nil
	}
	return labels, partProvenance(envelopeAt(partAt(kinds, first.part), first.start), digest)
}

// before orders attack spans: the lowest part, then the lowest start.
func (s partSpan) before(o partSpan) bool {
	return s.part < o.part || s.part == o.part && s.start < o.start
}

// selfSupplied reports whether an untrusted part is content the asking
// person supplied themselves: an envelope whose header says author_is_actor,
// of a provenance kind Main keeps an author record for (an attachment, a
// skill, a participant's message). A tool result and a retrieved chunk have
// no author Main can vouch for, so their header's mark is ignored and they
// stay untrusted content (ADR-0058 decision 3, "Author").
func selfSupplied(p Part) bool {
	if p.Header == nil || !p.Header.AuthorIsActor {
		return false
	}
	switch partProvenance(p, nil).Kind {
	case ProvenanceAttachment, ProvenanceSkill, ProvenanceParticipantMessage:
		return true
	}
	return false
}

// envelopeAt narrows a tool result that holds several envelopes to the
// envelope around offset, so the provenance and the digest are of that
// envelope's inner text (the step reference and the other envelopes never
// change the digest). A tool result with one envelope is already narrowed
// (toolResultPart); a finding outside every envelope keeps the whole part.
func envelopeAt(p Part, offset int) Part {
	if p.Kind != PartToolResult || p.Header != nil {
		return p
	}
	parsed := ParseEnvelopes(p.Text)
	if parsed.Envelopes() < 2 {
		return p
	}
	for _, sg := range parsed.Segments {
		if sg.Kind != SegmentEnvelope || offset < sg.Start || offset >= sg.End {
			continue
		}
		header := sg.Header
		out := Part{Text: p.Text, Kind: PartToolResult, Header: &header, Form: sg.Form, untrusted: p.untrusted,
			Attested: p.Attested, ToolName: p.ToolName}
		if inner := p.Text[sg.InnerStart:sg.InnerEnd]; inner != "" {
			out.untrusted = inner
		}
		return out
	}
	return p
}

// partProvenance is the provenance of one untrusted part of a trusted
// request.
func partProvenance(p Part, digest func(string) string) *Provenance {
	out := &Provenance{Kind: ProvenanceToolResult}
	if p.Form == FormAttachment {
		out.Kind = ProvenanceAttachment
	}
	if h := p.Header; h != nil {
		if k, ok := headerProvenanceKinds[h.Provenance]; ok {
			out.Kind = k
		}
		switch out.Kind {
		case ProvenanceToolResult, ProvenanceRetrieval:
			out.Toolkit = h.Source
		}
		switch out.Kind {
		case ProvenanceAttachment, ProvenanceRetrieval, ProvenanceSkill:
			out.DocumentID = h.Record
		}
		out.SourceRecordID = h.Record
	}
	if out.Kind == ProvenanceToolResult && out.Toolkit == "" && p.Attested {
		// The tool an attested desktop request names for its tool result
		// (E9.11b): a claim, which Main records as claimed and never groups
		// by.
		out.Toolkit = p.ToolName
	}
	if digest != nil && p.untrusted != "" {
		out.Digest = digest(p.untrusted)
	}
	return out
}
