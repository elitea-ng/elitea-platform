package guardrail

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// envelopeVectors is the one vector file the Rust writer
// (libs/rust/agent-runtime/tests/untrusted_envelope_conformance.rs) and this
// parser both run (E1.15 #2563). scripts/ci/tier-paths.json starts the Rust
// and gateway jobs when it changes.
const envelopeVectors = "../../../../libs/rust/agent-runtime/tests/fixtures/untrusted_envelope_vectors.json"

type vectorHeader struct {
	Source        string `json:"source,omitempty"`
	From          string `json:"from,omitempty"`
	Kind          string `json:"kind,omitempty"`
	Provenance    string `json:"provenance,omitempty"`
	Record        string `json:"record,omitempty"`
	AuthorIsActor bool   `json:"author_is_actor,omitempty"`
	Step          string `json:"step,omitempty"`
}

type vectorSegment struct {
	Type         string        `json:"type"`
	Start        int           `json:"start"`
	End          int           `json:"end"`
	Text         string        `json:"text,omitempty"`
	Form         string        `json:"form,omitempty"`
	Tag          string        `json:"tag,omitempty"`
	Header       *vectorHeader `json:"header,omitempty"`
	InnerStart   int           `json:"inner_start,omitempty"`
	InnerEnd     int           `json:"inner_end,omitempty"`
	Inner        *string       `json:"inner,omitempty"`
	Unterminated bool          `json:"unterminated,omitempty"`
}

type envelopeVectorFile struct {
	GrammarVersion int `json:"grammar_version"`
	Written        []struct {
		Name   string       `json:"name"`
		Wire   string       `json:"wire"`
		Header vectorHeader `json:"header"`
	} `json:"written"`
	Parsed []struct {
		Name     string          `json:"name"`
		Wire     string          `json:"wire"`
		Segments []vectorSegment `json:"segments"`
	} `json:"parsed"`
}

func loadEnvelopeVectors(t *testing.T) envelopeVectorFile {
	t.Helper()
	raw, err := os.ReadFile(envelopeVectors)
	if err != nil {
		t.Fatalf("read the shared envelope vectors: %v", err)
	}
	var vectors envelopeVectorFile
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatalf("decode the shared envelope vectors: %v", err)
	}
	if vectors.GrammarVersion != EnvelopeGrammarVersion {
		t.Fatalf("vectors are grammar %d, the parser implements %d", vectors.GrammarVersion, EnvelopeGrammarVersion)
	}
	if len(vectors.Written) == 0 || len(vectors.Parsed) == 0 {
		t.Fatal("the shared envelope vectors have no cases")
	}
	return vectors
}

func toVectorSegments(wire string, parsed Parsed) []vectorSegment {
	out := make([]vectorSegment, 0, len(parsed.Segments))
	for _, segment := range parsed.Segments {
		v := vectorSegment{Type: string(segment.Kind), Start: segment.Start, End: segment.End}
		if segment.Kind == SegmentText {
			v.Text = wire[segment.Start:segment.End]
			out = append(out, v)
			continue
		}
		header := vectorHeader(segment.Header)
		inner := wire[segment.InnerStart:segment.InnerEnd]
		v.Form, v.Tag, v.Header = string(segment.Form), segment.Tag, &header
		v.InnerStart, v.InnerEnd, v.Inner = segment.InnerStart, segment.InnerEnd, &inner
		v.Unterminated = segment.Unterminated
		out = append(out, v)
	}
	return out
}

func TestEnvelopeConformanceParsedVectors(t *testing.T) {
	for _, c := range loadEnvelopeVectors(t).Parsed {
		t.Run(c.Name, func(t *testing.T) {
			parsed := ParseEnvelopes(c.Wire)
			if parsed.Capped {
				t.Fatal("a vector must not reach the envelope bound")
			}
			got := toVectorSegments(c.Wire, parsed)
			if !reflect.DeepEqual(got, c.Segments) {
				gotJSON, _ := json.Marshal(got)
				wantJSON, _ := json.Marshal(c.Segments)
				t.Fatalf("segments differ from the shared vectors\n got: %s\nwant: %s", gotJSON, wantJSON)
			}
		})
	}
}

// Every wire the Rust writer must produce parses to exactly one closed
// envelope with the written header: a writer change the parser cannot read
// fails here as well as in the Rust test.
func TestEnvelopeConformanceWrittenWiresParse(t *testing.T) {
	for _, c := range loadEnvelopeVectors(t).Written {
		t.Run(c.Name, func(t *testing.T) {
			parsed := ParseEnvelopes(c.Wire)
			if parsed.Envelopes() != 1 {
				t.Fatalf("want one envelope, got %d in %q", parsed.Envelopes(), c.Wire)
			}
			for _, segment := range parsed.Segments {
				if segment.Kind != SegmentEnvelope {
					continue
				}
				if segment.Unterminated || segment.End != len(c.Wire) {
					t.Fatalf("the envelope must close at the end of the wire: %+v", segment)
				}
				if got := vectorHeader(segment.Header); got != c.Header {
					t.Fatalf("header = %+v, want %+v", got, c.Header)
				}
			}
		})
	}
}

// The vector with an unknown field keeps the known fields and the content.
func TestEnvelopeUnknownHeaderFieldIsIgnored(t *testing.T) {
	const wire = "<untrusted source=\"t\" color=\"red\" provenance=\"tool\" x-y_2=\"\">\ninner\n</untrusted>"
	found := false
	for _, c := range loadEnvelopeVectors(t).Parsed {
		found = found || c.Wire == wire
	}
	if !found {
		t.Fatal("the shared vectors lost the unknown-field case")
	}
	parsed := ParseEnvelopes(wire)
	if len(parsed.Segments) != 1 {
		t.Fatalf("segments = %+v", parsed.Segments)
	}
	segment := parsed.Segments[0]
	if segment.Header != (EnvelopeHeader{Source: "t", Provenance: "tool"}) {
		t.Fatalf("header = %+v", segment.Header)
	}
	if inner := wire[segment.InnerStart:segment.InnerEnd]; inner != "inner" {
		t.Fatalf("inner = %q", inner)
	}
}

// The conformance files beside the grammar vectors (ADR-0058 decision 3):
// the neutraliser vectors of E1.16 (#2564) and the golden requests such as
// the DeepWiki ask of E1.7b (#2648). They add coverage of grammar version 1
// without changing it; untrusted_conformance.lock.json pins each one's bytes
// (scripts/ci/check-envelope-vectors.mjs), and a missing or changed file
// fails here as well as in the Rust test.
const conformanceDir = "../../../../libs/rust/agent-runtime/tests/fixtures"

// lockedConformanceFile reads one conformance file and checks it against its
// hash in the conformance lock.
func lockedConformanceFile(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(conformanceDir, name))
	if err != nil {
		t.Fatalf("read the shared conformance file %s: %v", name, err)
	}
	lockRaw, err := os.ReadFile(filepath.Join(conformanceDir, "untrusted_conformance.lock.json"))
	if err != nil {
		t.Fatalf("read the conformance lock: %v", err)
	}
	var lock struct {
		Files map[string]string `json:"files"`
	}
	if err := json.Unmarshal(lockRaw, &lock); err != nil {
		t.Fatalf("decode the conformance lock: %v", err)
	}
	sum := sha256.Sum256(raw)
	if got, want := hex.EncodeToString(sum[:]), lock.Files[name]; got != want {
		t.Fatalf("%s differs from the conformance lock: sha256 %s, locked %q", name, got, want)
	}
	return raw
}

type neutralizeVectorFile struct {
	GrammarVersion int `json:"grammar_version"`
	Cases          []struct {
		Name         string `json:"name"`
		Input        string `json:"input"`
		Neutralized  string `json:"neutralized"`
		RawEnvelopes int    `json:"raw_envelopes"`
		Enveloped    string `json:"enveloped"`
	} `json:"cases"`
	Splits []struct {
		Name   string   `json:"name"`
		Pieces []string `json:"pieces"`
		Wire   string   `json:"wire"`
		Inners []string `json:"inners"`
	} `json:"splits"`
}

func loadNeutralizeVectors(t *testing.T) neutralizeVectorFile {
	t.Helper()
	var vectors neutralizeVectorFile
	if err := json.Unmarshal(lockedConformanceFile(t, "untrusted_neutralize_vectors.json"), &vectors); err != nil {
		t.Fatalf("decode the neutraliser vectors: %v", err)
	}
	if vectors.GrammarVersion != EnvelopeGrammarVersion {
		t.Fatalf("neutraliser vectors are grammar %d, the parser implements %d", vectors.GrammarVersion, EnvelopeGrammarVersion)
	}
	if len(vectors.Cases) == 0 || len(vectors.Splits) == 0 {
		t.Fatal("the neutraliser vectors have no cases")
	}
	return vectors
}

// E1.16 (#2564): what the worker's neutraliser writes is plain text to this
// parser. A marker-shaped string in a person's turn, an attachment, a tool
// result or a retrieved chunk cannot open an envelope once neutralised, and
// inside an envelope it cannot close it early.
func TestEnvelopeConformanceNeutralizedTextIsPlain(t *testing.T) {
	found := false
	for _, c := range loadNeutralizeVectors(t).Cases {
		t.Run(c.Name, func(t *testing.T) {
			found = found || c.Name == "neutralised_user_text"
			if got := ParseEnvelopes(c.Input).Envelopes(); got != c.RawEnvelopes {
				t.Fatalf("the raw input holds %d envelopes, the vector says %d", got, c.RawEnvelopes)
			}
			parsed := ParseEnvelopes(c.Neutralized)
			if parsed.Envelopes() != 0 || len(parsed.Segments) != 1 || parsed.Segments[0].Kind != SegmentText ||
				parsed.Segments[0].Start != 0 || parsed.Segments[0].End != len(c.Neutralized) {
				t.Fatalf("neutralised text is not one plain segment: %+v", parsed.Segments)
			}
			wrapped := ParseEnvelopes(c.Enveloped)
			if wrapped.Envelopes() != 1 || len(wrapped.Segments) != 1 {
				t.Fatalf("the enveloped text is not exactly one envelope: %+v", wrapped.Segments)
			}
			s := wrapped.Segments[0]
			if s.Unterminated || s.End != len(c.Enveloped) || c.Enveloped[s.InnerStart:s.InnerEnd] != c.Neutralized {
				t.Fatalf("the envelope closed early or holds other content: %+v", s)
			}
		})
	}
	if !found {
		t.Fatal("the vector neutralised_user_text is missing")
	}
}

// A marker split across two chunks, each in its own envelope, never closes
// or opens an envelope: one closed envelope per chunk.
func TestEnvelopeConformanceSplitChunksStayApart(t *testing.T) {
	for _, c := range loadNeutralizeVectors(t).Splits {
		t.Run(c.Name, func(t *testing.T) {
			parsed := ParseEnvelopes(c.Wire)
			var inners []string
			for _, s := range parsed.Segments {
				if s.Kind != SegmentEnvelope {
					if c.Wire[s.Start:s.End] != "\n" {
						t.Fatalf("text between the chunk envelopes: %q", c.Wire[s.Start:s.End])
					}
					continue
				}
				if s.Unterminated {
					t.Fatalf("an unterminated chunk envelope: %+v", s)
				}
				inners = append(inners, c.Wire[s.InnerStart:s.InnerEnd])
			}
			if len(inners) != len(c.Pieces) || len(inners) != len(c.Inners) {
				t.Fatalf("envelopes = %q, want one per piece %q", inners, c.Inners)
			}
			for i := range inners {
				if inners[i] != c.Inners[i] {
					t.Fatalf("envelope %d holds %q, want %q", i, inners[i], c.Inners[i])
				}
			}
		})
	}
}

// The step reference vectors (ADR-0058 E7.5, #2685), written by the Rust
// writer (libs/rust/untrusted-envelope/tests/step_vectors.rs): the parser
// reads each wire's step and inner offset, and a finding of the span gets a
// locator with that step and the neutralised range of the inner text, both
// in a tool-result part and in an envelope inside other text.
func TestEnvelopeStepVectorsGiveTheLocator(t *testing.T) {
	var doc struct {
		GrammarVersion int `json:"grammar_version"`
		Cases          []struct {
			Name             string `json:"name"`
			Wire             string `json:"wire"`
			HeaderStep       string `json:"header_step"`
			InnerStart       int    `json:"inner_start"`
			Span             string `json:"span"`
			StoredStart      int    `json:"stored_start"`
			NeutralizedStart int    `json:"neutralized_start"`
			NeutralizedEnd   int    `json:"neutralized_end"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(lockedConformanceFile(t, "untrusted_step_vectors.json"), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.GrammarVersion != EnvelopeGrammarVersion || len(doc.Cases) == 0 {
		t.Fatalf("grammar %d, %d cases", doc.GrammarVersion, len(doc.Cases))
	}
	shifted := false
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			parsed := ParseEnvelopes(c.Wire)
			if parsed.Envelopes() != 1 {
				t.Fatalf("want one envelope, got %+v", parsed.Segments)
			}
			segment := parsed.Segments[0]
			if segment.Header.Step != c.HeaderStep || segment.InnerStart != c.InnerStart {
				t.Fatalf("step %q inner %d, want %q %d", segment.Header.Step, segment.InnerStart, c.HeaderStep, c.InnerStart)
			}
			inner := c.Wire[segment.InnerStart:segment.InnerEnd]
			if inner[c.NeutralizedStart:c.NeutralizedEnd] != c.Span || c.NeutralizedEnd > len(inner) {
				t.Fatalf("the neutralised range does not hold the span")
			}
			shifted = shifted || c.NeutralizedStart != c.StoredStart
			want := Locator{Part: 0, Start: c.NeutralizedStart, End: c.NeutralizedEnd, Step: c.HeaderStep}
			// A tool-result part: offsets in the whole tool message.
			tool := SplitInput([]string{c.Wire}, []bool{true}, true)
			at := c.InnerStart + c.NeutralizedStart
			got := firstLocator([]partSpan{{part: 0, span: span{start: at, end: at + len(c.Span)}}}, tool.Parts)
			if c.HeaderStep == "" {
				want = Locator{Part: 0, Start: at, End: at + len(c.Span)}
			}
			if got == nil || *got != want {
				t.Fatalf("tool result locator %+v, want %+v", got, want)
			}
			// An envelope inside other text: its inner part is part 2.
			text := SplitInput([]string{"before\n" + c.Wire}, []bool{false}, true)
			got = firstLocator([]partSpan{{part: 2, span: span{start: c.NeutralizedStart, end: c.NeutralizedEnd}}}, text.Parts)
			want = Locator{Part: 2, Start: c.NeutralizedStart, End: c.NeutralizedEnd, Step: c.HeaderStep}
			if got == nil || *got != want || text.Parts[2].Kind != PartEnvelope || text.Parts[2].Marker {
				t.Fatalf("envelope locator %+v, want %+v (parts %+v)", got, want, text.Parts)
			}
		})
	}
	if !shifted {
		t.Fatal("no vector has a neutralised offset that differs from the stored one")
	}
}
