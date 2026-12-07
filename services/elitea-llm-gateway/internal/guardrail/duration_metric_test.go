package guardrail

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
)

// ADR-0058 E8.22 (#2694): one guardrail check is one observation of
// gateway_guardrail_duration_seconds under its stage, and a check that ran
// no detector records none.
func TestGuardrailCheckRecordsItsDurationByStage(t *testing.T) {
	row := mustRow(t, rowData("input", map[string]any{"type": "secrets", "action": "flag"}))
	p := &Pipeline{Stage: StageInput, Rows: []*Row{row}, Collector: NewCollector()}

	before := metrics.GuardrailDuration.Count(StageInput)
	beforeOutput := metrics.GuardrailDuration.Count(StageOutput)
	p.Check(context.Background(), "nothing secret here")
	if got := metrics.GuardrailDuration.Count(StageInput) - before; got != 1 {
		t.Fatalf("an input check moved the input series by %d, want 1", got)
	}
	if got := metrics.GuardrailDuration.Count(StageOutput) - beforeOutput; got != 0 {
		t.Fatalf("an input check moved the output series by %d", got)
	}

	// A pipeline whose filter selects no detector runs nothing: no
	// observation.
	before = metrics.GuardrailDuration.Count(StageInput)
	p.run(context.Background(), "text", func(*Detector) bool { return false }, false)
	if got := metrics.GuardrailDuration.Count(StageInput) - before; got != 0 {
		t.Fatalf("a check that ran no detector moved the series by %d", got)
	}
}
