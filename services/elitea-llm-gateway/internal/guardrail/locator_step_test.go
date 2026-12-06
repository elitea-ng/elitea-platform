package guardrail

// The step of a locator (ADR-0058 E7.5, #2685): only a valid step of the
// envelope that holds the finding, with the range clipped to its inner text.

import (
	"strings"
	"testing"
)

func toolLocator(t *testing.T, wire string, start, end int) *Locator {
	t.Helper()
	parts := SplitInput([]string{wire}, []bool{true}, true).Parts
	return firstLocator([]partSpan{{part: 0, span: span{start: start, end: end}}}, parts)
}

func TestAStepOutsideTheHeaderRuleGivesNoStep(t *testing.T) {
	for _, step := range []string{"a b", "ü:outputs", "x/y", strings.Repeat("a", maxStepRefBytes+1), ""} {
		wire := `<untrusted source="t" step="` + step + `">` + "\nneedle\n</untrusted>"
		at := strings.Index(wire, "needle")
		got := toolLocator(t, wire, at, at+6)
		if got == nil || got.Step != "" || got.Start != at {
			t.Errorf("step %q: locator %+v", step, got)
		}
	}
	long := strings.Repeat("a", maxStepRefBytes)
	if !validStepRef(long) || validStepRef(long+"a") {
		t.Error("the 128-byte bound is wrong")
	}
}

func TestAStepRangeIsClippedToTheInnerText(t *testing.T) {
	wire := `<untrusted source="t" step="s-1:outputs">` + "\nabcdef\n</untrusted>"
	inner := strings.Index(wire, "abcdef")
	// A whole-part finding (a classifier) keeps the step and covers exactly
	// the inner text.
	got := toolLocator(t, wire, 0, len(wire))
	if got == nil || *got != (Locator{Start: 0, End: 6, Step: "s-1:outputs"}) {
		t.Fatalf("whole part: %+v", got)
	}
	// A finding only in the opening marker or the closing marker is not in
	// the stored content: no step, range in the part.
	if got := toolLocator(t, wire, 1, 10); got == nil || got.Step != "" || got.Start != 1 {
		t.Fatalf("marker: %+v", got)
	}
	closing := strings.Index(wire, "</untrusted>")
	if got := toolLocator(t, wire, closing, closing+5); got == nil || got.Step != "" {
		t.Fatalf("closing marker: %+v", got)
	}
	// A finding that starts in the marker and ends in the inner text.
	if got := toolLocator(t, wire, inner-3, inner+2); got == nil || *got != (Locator{Start: 0, End: 2, Step: "s-1:outputs"}) {
		t.Fatalf("straddling: %+v", got)
	}
	// The opening marker part of an envelope inside other text has no step.
	parts := SplitInput([]string{"x " + wire}, []bool{false}, true).Parts
	if !parts[1].Marker {
		t.Fatalf("parts = %+v", parts)
	}
	if got := firstLocator([]partSpan{{part: 1, span: span{start: 0, end: 3}}}, parts); got == nil || got.Step != "" {
		t.Fatalf("marker part: %+v", got)
	}
	// A request that is not trusted honours no header.
	untrusted := SplitInput([]string{wire}, []bool{true}, false).Parts
	if got := firstLocator([]partSpan{{part: 0, span: span{start: inner, end: inner + 2}}}, untrusted); got == nil || got.Step != "" {
		t.Fatalf("untrusted request: %+v", got)
	}
}
