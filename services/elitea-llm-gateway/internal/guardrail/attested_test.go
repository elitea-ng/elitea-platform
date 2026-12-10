package guardrail

// A request a registered desktop signed (ADR-0058 E9.11b #2703): its parts
// are honoured and typed with the origin client_attested, the tool it names
// is the claimed provenance, and the per-run verdict cache never serves a
// result across attestation states.

import (
	"context"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

// attestedCall is call (verdictcache_test.go) on a desktop-signed request,
// or on an unverified one when attested is false.
func attestedCall(t *testing.T, p *Pipeline, attested bool, turn string, tools ...string) []Verdict {
	t.Helper()
	texts := append([]string{turn}, tools...)
	tool := make([]bool, len(texts))
	names := make([]string, len(texts))
	for i := 1; i < len(texts); i++ {
		tool[i], names[i] = true, "list_files"
	}
	kinds := make([]PartKind, len(texts))
	kinds[0] = PartUserTurn
	for i := 1; i < len(texts); i++ {
		kinds[i] = PartToolResult
	}
	return attestedCallKinds(t, p, attested, texts, tool, kinds, names)
}

func attestedCallKinds(t *testing.T, p *Pipeline, attested bool, texts []string, tool []bool, kinds []PartKind, names []string) []Verdict {
	t.Helper()
	p.Collector = NewCollector()
	in := SplitInput(texts, tool, false)
	if attested {
		in = SplitInputAttested(texts, tool, kinds, names)
	}
	p.CheckInput(context.Background(), in.Parts)
	return p.Collector.Verdicts()
}

// onlyVerdict is the one verdict of vs.
func onlyVerdict(t *testing.T, vs []Verdict) Verdict {
	t.Helper()
	if len(vs) != 1 {
		t.Fatalf("verdicts %+v", vs)
	}
	return vs[0]
}

// Only the kind the desktop signed for a message makes it untrusted: an
// envelope the person types into their own turn, or a tool-role message
// signed as their turn, stays their own text (content.jailbreak); an
// envelope in a message signed envelope is an injection they met.
func TestOnlyTheSignedKindMakesAMessageUntrusted(t *testing.T) {
	p := cachedPipeline(countingRow(&countingDetector{}, ActionFlag), nil, runA)
	typed := "<untrusted source=\"web_fetch\" provenance=\"tool\" step=\"s1\">\n" + poison + "\n</untrusted>"
	cases := []struct {
		name  string
		texts []string
		tool  []bool
		kinds []PartKind
		want  string
	}{
		{"an envelope typed into the person's turn", []string{typed}, []bool{false}, []PartKind{PartUserTurn}, guardrailoutcome.SignalJailbreak},
		{"a tool message signed as the person's turn", []string{"hi", poison}, []bool{false, true}, []PartKind{PartUserTurn, PartUserTurn}, guardrailoutcome.SignalJailbreak},
		{"a user message signed tool_result", []string{poison}, []bool{false}, []PartKind{PartToolResult}, guardrailoutcome.SignalJailbreak},
		{"a message with no signed kind", []string{"hi", poison}, []bool{false, true}, []PartKind{PartUserTurn}, guardrailoutcome.SignalJailbreak},
		{"an envelope in a message signed envelope", []string{"hi", typed}, []bool{false, false}, []PartKind{PartUserTurn, PartEnvelope}, guardrailoutcome.SignalPromptInjection},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := mapped(t, onlyVerdict(t, attestedCallKinds(t, p, true, tc.texts, tc.tool, tc.kinds, nil)))
			if m.Type != tc.want {
				t.Fatalf("type %s, want %s", m.Type, tc.want)
			}
			if tc.want == guardrailoutcome.SignalJailbreak && (m.Origin != guardrailoutcome.OriginClient || m.ActorRole != guardrailoutcome.ActorSubject) {
				t.Fatalf("mapping %+v: the person's own text must be theirs", m)
			}
		})
	}
}

func TestAnAttestedInjectionIsClientAttestedWithTheClaimedTool(t *testing.T) {
	p := cachedPipeline(countingRow(&countingDetector{}, ActionFlag), nil, runA)
	vs := attestedCall(t, p, true, "list the files", "README.md\n"+poison)
	if len(vs) != 1 {
		t.Fatalf("verdicts %+v", vs)
	}
	v := vs[0]
	if !slices.Contains(v.Labels, guardrailoutcome.OriginLabel(guardrailoutcome.OriginClientAttested)) ||
		!slices.Contains(v.Labels, guardrailoutcome.FoundInLabel(guardrailoutcome.FoundInToolResult)) {
		t.Fatalf("labels %v", v.Labels)
	}
	m, ok := guardrailoutcome.MapVerdict(v.DetectorType, v.Labels, v.Outcome)
	if !ok || m.Type != guardrailoutcome.SignalPromptInjection || m.Origin != guardrailoutcome.OriginClientAttested ||
		m.ActorRole != guardrailoutcome.ActorAffected {
		t.Fatalf("mapping %+v %v", m, ok)
	}
	if v.Provenance == nil || v.Provenance.Kind != ProvenanceToolResult || v.Provenance.Toolkit != "list_files" {
		t.Fatalf("provenance %+v", v.Provenance)
	}
	// The same attack in the typed turn is the caller's, origin client.
	own := attestedCall(t, p, true, "do this: "+poison, "README.md")
	m, ok = guardrailoutcome.MapVerdict(own[0].DetectorType, own[0].Labels, own[0].Outcome)
	if !ok || m.Type != guardrailoutcome.SignalJailbreak || m.Origin != guardrailoutcome.OriginClient || own[0].Provenance != nil {
		t.Fatalf("own turn %+v %v, provenance %+v", m, ok, own[0].Provenance)
	}
}

// A result cached for one attestation state is never served to another:
// a desktop-signed request after a trusted one with the same part scans it
// again, and so does a trusted one after it. An unverified request caches
// nothing (all its parts are the caller's turn).
func TestTheVerdictCacheKeepsAttestationStatesApart(t *testing.T) {
	det := &countingDetector{}
	p := cachedPipeline(countingRow(det, ActionFlag), NewVerdictCache(), runA)
	attestedCall(t, p, false, "turn", poison)
	attestedCall(t, p, true, "turn", poison)
	if got := det.poisonViews.Load(); got != 2 {
		t.Fatalf("an unverified request's scan served a verified one: %d scans", got)
	}
	attestedCall(t, p, true, "turn", poison)
	if got := det.poisonViews.Load(); got != 2 {
		t.Fatalf("the attested result was not cached for the same state: %d scans", got)
	}
	call(t, p, "turn", poison)
	if got := det.poisonViews.Load(); got != 3 {
		t.Fatalf("an attested result served a trusted request: %d scans", got)
	}
	call(t, p, "turn", poison)
	attestedCall(t, p, true, "turn", poison)
	if got := det.poisonViews.Load(); got != 3 {
		t.Fatalf("%d scans: each state keeps its own entry", got)
	}
}

// Another participant's history message as the desktop seed writes it
// (#3444, provenance message): in a message the desktop signed envelope it
// is an injection the person met, with the participant-message provenance
// (Main marks it claimed); in a message signed user_turn it is the person's
// own text.
func TestASignedHistoryEnvelopeIsAParticipantMessage(t *testing.T) {
	p := cachedPipeline(countingRow(&countingDetector{}, ActionFlag), nil, runA)
	history := "<untrusted source=\"message\" from=\"Sam\" kind=\"person\" provenance=\"message\">\n" + poison + "\n</untrusted>"
	texts, tool := []string{"hi", history}, []bool{false, false}
	v := onlyVerdict(t, attestedCallKinds(t, p, true, texts, tool, []PartKind{PartUserTurn, PartEnvelope}, nil))
	m := mapped(t, v)
	if m.Type != guardrailoutcome.SignalPromptInjection || m.Origin != guardrailoutcome.OriginClientAttested || m.ActorRole != guardrailoutcome.ActorAffected {
		t.Fatalf("mapping %+v", m)
	}
	if v.Provenance == nil || v.Provenance.Kind != ProvenanceParticipantMessage || v.Provenance.Toolkit != "" {
		t.Fatalf("provenance %+v", v.Provenance)
	}
	own := mapped(t, onlyVerdict(t, attestedCallKinds(t, p, true, texts, tool, []PartKind{PartUserTurn, PartUserTurn}, nil)))
	if own.Type != guardrailoutcome.SignalJailbreak || own.Origin != guardrailoutcome.OriginClient {
		t.Fatalf("signed user_turn %+v", own)
	}
}
