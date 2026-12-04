package guardrail

import (
	"testing"

	"github.com/google/uuid"
)

// ADR-0058 E1.1 (#2342): the collector mints one event id per (stage, row,
// detector) when it first sees the key, and a merged verdict keeps it, so one
// verdict row is one future signal.
func TestCollectorMintsOneEventIDPerVerdictAndKeepsItAcrossMerges(t *testing.T) {
	c := NewCollector()
	c.add(Verdict{Stage: "output", Row: "r", Detector: "secrets", Outcome: OutcomeFlagged}, 0)
	first := c.Verdicts()[0].EventID
	if first == uuid.Nil {
		t.Fatal("no event id minted")
	}
	// A second window of the same stream merges into the same verdict.
	c.add(Verdict{Stage: "output", Row: "r", Detector: "secrets", Outcome: OutcomeBlocked, EventID: uuid.New()}, 0)
	c.add(Verdict{Stage: "output", Row: "r", Detector: "pii", Outcome: OutcomePass}, 0)
	verdicts := c.Verdicts()
	if len(verdicts) != 2 {
		t.Fatalf("verdicts = %d, want 2", len(verdicts))
	}
	if verdicts[0].EventID != first || verdicts[0].Runs != 2 {
		t.Fatalf("merged verdict id = %v (runs %d), want the first id %v", verdicts[0].EventID, verdicts[0].Runs, first)
	}
	if verdicts[1].EventID == uuid.Nil || verdicts[1].EventID == first {
		t.Fatalf("second verdict id = %v, want its own", verdicts[1].EventID)
	}
}
