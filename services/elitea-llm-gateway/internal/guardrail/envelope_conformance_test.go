package guardrail

import (
	"encoding/json"
	"os"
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
