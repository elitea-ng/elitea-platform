package guardrail

import (
	"testing"

	"github.com/google/uuid"
)

// TestCollectorMintsOneFreshEventIDPerVerdict: each verdict key gets its own
// random event id, so a verdict's signal never shares the event id of the
// request-log row (the id of the request's provider refusal and resource
// signals) or of another verdict; a later merge keeps it.
func TestCollectorMintsOneFreshEventIDPerVerdict(t *testing.T) {
	c := NewCollector()
	c.add(Verdict{Stage: "output", Row: "r", Detector: "d"}, 0)
	c.add(Verdict{Stage: "input", Row: "r", Detector: "d"}, 0)
	first := map[string]uuid.UUID{}
	for _, v := range c.Verdicts() {
		if v.EventID == uuid.Nil {
			t.Fatalf("verdict %s has no event id", v.Stage)
		}
		first[v.Stage] = v.EventID
	}
	if len(first) != 2 || first["output"] == first["input"] {
		t.Fatalf("event ids %v", first)
	}
	c.add(Verdict{Stage: "output", Row: "r", Detector: "d"}, 0)
	for _, v := range c.Verdicts() {
		if v.EventID != first[v.Stage] {
			t.Fatalf("a merge changed the event id of %s", v.Stage)
		}
	}
}
