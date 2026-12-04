package guardrail

import (
	"strings"
	"testing"
	"time"
)

// A hostile part of about 1 MB costs little and yields at most
// MaxEnvelopesPerPart envelopes, whatever its shape.
func TestParseEnvelopesIsLinearAndBounded(t *testing.T) {
	const size = 1 << 20
	shapes := map[string]string{
		"closed envelopes":           "<untrusted source=\"x\">\ny\n</untrusted>",
		"openings without a close":   "<untrusted source=\"x\">\n",
		"openings with no end":       "<untrusted source=\"",
		"bare tags":                  "<untrusted ",
		"attachment openings":        "<untrusted-attachment-0123456789abcdef id=\"1\">",
		"near-miss closing markers":  "</untrusted >",
		"long header without an end": "<untrusted source=\"x\" a=\"" + strings.Repeat("v", 512),
	}
	for name, unit := range shapes {
		t.Run(name, func(t *testing.T) {
			part := strings.Repeat(unit, size/len(unit)+1)
			started := time.Now()
			parsed := ParseEnvelopes(part)
			elapsed := time.Since(started)
			if parsed.Envelopes() > MaxEnvelopesPerPart {
				t.Fatalf("%d envelopes, bound %d", parsed.Envelopes(), MaxEnvelopesPerPart)
			}
			// Generous for -race on a shared runner; a quadratic scan of
			// 1 MB takes minutes.
			if elapsed > 2*time.Second {
				t.Fatalf("parsing 1 MB took %s", elapsed)
			}
			assertSegmentsCover(t, part, parsed)
		})
	}
}

func TestParseEnvelopesCapsAndKeepsTheRestAsText(t *testing.T) {
	unit := "<untrusted source=\"x\">\ny\n</untrusted>"
	part := strings.Repeat(unit, MaxEnvelopesPerPart+3)
	parsed := ParseEnvelopes(part)
	if !parsed.Capped || parsed.Envelopes() != MaxEnvelopesPerPart {
		t.Fatalf("capped=%v envelopes=%d", parsed.Capped, parsed.Envelopes())
	}
	last := parsed.Segments[len(parsed.Segments)-1]
	if last.Kind != SegmentText || last.Start != MaxEnvelopesPerPart*len(unit) || last.End != len(part) {
		t.Fatalf("last segment = %+v", last)
	}
	assertSegmentsCover(t, part, parsed)

	exact := ParseEnvelopes(strings.Repeat(unit, MaxEnvelopesPerPart))
	if exact.Capped || exact.Envelopes() != MaxEnvelopesPerPart {
		t.Fatalf("a part at the bound: capped=%v envelopes=%d", exact.Capped, exact.Envelopes())
	}
}

func TestParseEnvelopesEmptyPart(t *testing.T) {
	if parsed := ParseEnvelopes(""); len(parsed.Segments) != 0 || parsed.Capped {
		t.Fatalf("parsed = %+v", parsed)
	}
}

func TestParseEnvelopesRejectsAnOverlongHeader(t *testing.T) {
	long := "<untrusted source=\"" + strings.Repeat("a", maxEnvelopeHeaderBytes) + "\">\nx\n</untrusted>"
	if parsed := ParseEnvelopes(long); parsed.Envelopes() != 0 {
		t.Fatalf("an overlong header became an envelope: %+v", parsed.Segments)
	}
	fits := "<untrusted source=\"" + strings.Repeat("a", 128) + "\">\nx\n</untrusted>"
	if parsed := ParseEnvelopes(fits); parsed.Envelopes() != 1 {
		t.Fatalf("a header within the bound was refused: %+v", parsed.Segments)
	}
	// The bound counts the marker from '<' to '>' inclusive.
	const markerOverhead = len("<untrusted source=\"\">")
	exact := "<untrusted source=\"" + strings.Repeat("a", maxEnvelopeHeaderBytes-markerOverhead) + "\">\nx\n</untrusted>"
	if parsed := ParseEnvelopes(exact); parsed.Envelopes() != 1 {
		t.Fatalf("a marker of exactly %d bytes was refused", maxEnvelopeHeaderBytes)
	}
	over := "<untrusted source=\"" + strings.Repeat("a", maxEnvelopeHeaderBytes-markerOverhead+1) + "\">\nx\n</untrusted>"
	if parsed := ParseEnvelopes(over); parsed.Envelopes() != 0 {
		t.Fatalf("a marker of %d bytes became an envelope", maxEnvelopeHeaderBytes+1)
	}
}

// The segments cover the part in order, without gaps or overlaps.
func assertSegmentsCover(t *testing.T, part string, parsed Parsed) {
	t.Helper()
	position := 0
	for _, segment := range parsed.Segments {
		if segment.Start != position || segment.End <= segment.Start {
			t.Fatalf("segment %+v does not follow offset %d", segment, position)
		}
		position = segment.End
	}
	if position != len(part) {
		t.Fatalf("segments end at %d, part is %d bytes", position, len(part))
	}
}
