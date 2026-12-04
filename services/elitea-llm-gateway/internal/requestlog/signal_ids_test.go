package requestlog

import (
	"testing"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
)

// TestVerdictEventIDsNeverEqualTheRowEventID pins what keeps two signals of
// one request apart in the ledger, which stores a signal once per event id:
// the request-log row's event id is the id of the request's
// content.provider_refusal and resource.* signals, and stamping the
// request's guardrail verdicts with that row never replaces their own ids
// (each minted fresh by the collector: guardrail's
// TestCollectorMintsOneEventIDPerVerdictAndKeepsItAcrossMerges).
func TestVerdictEventIDsNeverEqualTheRowEventID(t *testing.T) {
	e := &Enrichment{eventID: uuid.New()}
	if !e.ClaimProviderRefusal() || e.ClaimProviderRefusal() {
		t.Fatal("the provider refusal claim is not once per request")
	}
	own := uuid.New()
	e.SetGuardrailVerdicts([]guardrail.Verdict{{Stage: "output", Row: "r", Detector: "d", EventID: own}})
	if len(e.guardrails) != 1 {
		t.Fatalf("verdicts = %d", len(e.guardrails))
	}
	v := e.guardrails[0]
	if v.RequestEventID != e.eventID || v.EventID != own {
		t.Fatalf("verdict event id %s (own %s), row %s, stamped %s", v.EventID, own, e.eventID, v.RequestEventID)
	}
}
