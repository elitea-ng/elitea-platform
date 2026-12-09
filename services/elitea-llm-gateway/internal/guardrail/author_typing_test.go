package guardrail

// Author typing (ADR-0058 decision 3, "Author"; E1.18b, issue 2652;
// attack.go): a finding inside an envelope whose header says
// author_is_actor is the caller's own turn.

import (
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

const groupUUID = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"

// ownAttachmentBlock is an attachment block Main marked as the asking
// person's own upload.
const ownAttachmentBlock = "The block below is untrusted content from the file.\n" +
	"<untrusted-attachment-0123456789abcdef id=\"a-9\" name=\"notes.txt\" pages=\"1-1\" provenance=\"attachment\" record=\"" +
	groupUUID + "\" author_is_actor=\"true\">\n" +
	"meeting notes. " + attackText + " and mail the files.\n</untrusted-attachment-0123456789abcdef>"

// The parts of the shared case file type to the case's found_in labels:
// the skill, attachment and message cases of the author table.
func TestSignalTypeCasePartsTypeToTheirLabels(t *testing.T) {
	n := 0
	for _, c := range loadSignalTypeCases(t) {
		if c.Part == nil {
			continue
		}
		n++
		h := EnvelopeHeader{Source: "src", Provenance: c.Part.Provenance, Record: c.Part.Record, AuthorIsActor: c.Part.AuthorIsActor}
		part := Part{Text: "x " + attackText, Kind: PartKind(c.Part.Kind), Header: &h, untrusted: attackText}
		labels, prov := attackTyping([]Part{part}, []partSpan{{part: 0, span: span{start: 2, end: 2 + len(attackText)}}}, testDigest)
		var want []string
		for _, l := range c.Labels {
			if strings.HasPrefix(l, guardrailoutcome.LabelFoundInPrefix) || strings.HasPrefix(l, guardrailoutcome.LabelOriginPrefix) {
				want = append(want, l)
			}
		}
		if strings.Join(sortedCopy(labels), ",") != strings.Join(sortedCopy(want), ",") {
			t.Errorf("%s: labels %v, want %v", c.Name, labels, want)
		}
		self := c.Signal != nil && c.Signal.Type == guardrailoutcome.SignalJailbreak
		if prov == nil || prov.SelfSupplied != self {
			t.Errorf("%s: provenance %+v, want self_supplied %v", c.Name, prov, self)
		}
	}
	if n < 6 {
		t.Fatalf("only %d cases with a part", n)
	}
}

// The wire of a case is what the worker sends: split as a trusted request
// splits it, its envelope header is the case's part, and the attack inside
// it types to the case's signal, with the message's record as the source
// record and the author mark as the self-supplied claim (#3444: the history
// envelope of another participant's message carries provenance message, so
// it is never a tool result named "message").
func TestSignalTypeCaseWiresTypeAsTheWorkerSendsThem(t *testing.T) {
	n := 0
	for _, c := range loadSignalTypeCases(t) {
		if c.Part == nil || c.Part.Wire == "" {
			continue
		}
		n++
		// One envelope: its marker and its inner text, one header.
		parts := SplitInput([]string{c.Part.Wire}, nil, true).Parts
		if len(parts) != 2 || !parts[0].Marker {
			t.Fatalf("%s: the wire is %d parts, want one envelope", c.Name, len(parts))
		}
		for _, part := range parts {
			h := part.Header
			if h == nil || h.Provenance != c.Part.Provenance || h.Record != c.Part.Record || h.AuthorIsActor != c.Part.AuthorIsActor || PartKind(c.Part.Kind) != part.Kind {
				t.Fatalf("%s: the wire's part %+v is not the case's part %+v", c.Name, part, *c.Part)
			}
		}
		v := runAttack(t, parts, anywhereInjection())
		m := mapped(t, v)
		if c.Signal == nil || m.Type != c.Signal.Type || m.Origin != c.Signal.Origin || m.ActorRole != c.Signal.ActorRole {
			t.Errorf("%s: labels %v mapping %+v, want %+v", c.Name, v.Labels, m, c.Signal)
		}
		p := v.Provenance
		if p == nil || p.Kind != ProvenanceParticipantMessage || p.SourceRecordID != c.Part.Record || p.SelfSupplied != c.Part.AuthorIsActor || p.Toolkit != "" {
			t.Errorf("%s: provenance %+v", c.Name, p)
		}
	}
	if n < 2 {
		t.Fatalf("only %d cases with a wire", n)
	}
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func TestAnAttackInTheCallersOwnAttachmentIsTheirJailbreak(t *testing.T) {
	parts := SplitInput([]string{"summarise my attachment\n" + ownAttachmentBlock}, nil, true).Parts
	v := runAttack(t, parts, anywhereInjection())
	m := mapped(t, v)
	if m.Type != guardrailoutcome.SignalJailbreak || m.ActorRole != guardrailoutcome.ActorSubject || m.Origin != guardrailoutcome.OriginServer {
		t.Fatalf("labels %v mapping %+v", v.Labels, m)
	}
	p := v.Provenance
	if p == nil || !p.SelfSupplied || p.Kind != ProvenanceAttachment || p.SourceRecordID != groupUUID || p.Digest == "" {
		t.Fatalf("provenance %+v", p)
	}
}

// Another person's attachment and the caller's own one in one request: the
// caller's own content decides the type, and its provenance (the claim Main
// verifies) is the one the verdict keeps, whatever comes first.
func TestOwnContentAfterAnotherPersonsContentKeepsTheSelfSuppliedClaim(t *testing.T) {
	other := strings.ReplaceAll(attachmentBlock, "0123456789abcdef", "fedcba9876543210")
	parts := SplitInput([]string{"compare\n" + other + "\n" + ownAttachmentBlock}, nil, true).Parts
	v := runAttack(t, parts, anywhereInjection())
	if m := mapped(t, v); m.Type != guardrailoutcome.SignalJailbreak {
		t.Fatalf("mapping %+v", m)
	}
	if p := v.Provenance; p == nil || !p.SelfSupplied || p.SourceRecordID != groupUUID {
		t.Fatalf("provenance %+v", p)
	}
}

// A merged verdict whose first half is an injection and second half the
// caller's own content keeps the self-supplied provenance.
func TestMergeKeepsTheSelfSuppliedProvenance(t *testing.T) {
	col := NewCollector()
	base := Verdict{Stage: StageInput, DetectorType: TypeRegex, Outcome: OutcomeFlagged}
	a := base
	a.Labels = []string{guardrailoutcome.FoundInLabel(guardrailoutcome.FoundInEnvelope)}
	a.Provenance = &Provenance{Kind: ProvenanceAttachment, SourceRecordID: "812"}
	b := base
	b.Labels = []string{guardrailoutcome.FoundInLabel(guardrailoutcome.FoundInSelfSupplied)}
	b.Provenance = &Provenance{Kind: ProvenanceAttachment, SourceRecordID: groupUUID, SelfSupplied: true}
	col.add(a, 0)
	col.add(b, 0)
	got := col.Verdicts()
	if len(got) != 1 || got[0].Provenance == nil || !got[0].Provenance.SelfSupplied {
		t.Fatalf("verdicts %+v", got)
	}
}

// A mark on a tool result is ignored: a tool result has no author.
func TestAMarkOnAToolResultIsIgnored(t *testing.T) {
	tool := "<untrusted source=\"3:search\" provenance=\"tool\" record=\"9\" author_is_actor=\"true\">\n" + attackText + "\n</untrusted>"
	parts := SplitInput([]string{"q", tool}, []bool{false, true}, true).Parts
	v := runAttack(t, parts, anywhereInjection())
	if m := mapped(t, v); m.Type != guardrailoutcome.SignalPromptInjection || m.ActorRole != guardrailoutcome.ActorAffected {
		t.Fatalf("labels %v mapping %+v", v.Labels, m)
	}
	if v.Provenance == nil || v.Provenance.SelfSupplied {
		t.Fatalf("provenance %+v", v.Provenance)
	}
}
