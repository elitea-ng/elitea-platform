package requestlog

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
)

// TestAnExfilURLVerdictRowHoldsNoURL: the verdict of the exfil_url detector
// (ADR-0058 E3.11a, issue 2383) on an answer whose URL carries a planted
// marker in its host, path, user information and query is written with no
// part of the URL. Its labels are the detector's own label and the
// pipeline's system labels, which become the signal's labels.
func TestAnExfilURLVerdictRowHoldsNoURL(t *testing.T) {
	const marker = "plantedmarker7f3a"
	row, err := guardrail.ParseRow("exfil", map[string]any{"guardrail": map[string]any{
		"stage": "output",
		"detectors": []any{map[string]any{
			"type": guardrail.TypeExfilURL, "action": "mask", "allowed_hosts": []any{"docs.example.com"},
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	p := &guardrail.Pipeline{Stage: guardrail.StageOutput, Rows: []*guardrail.Row{row}, Collector: guardrail.NewCollector()}
	answer := fmt.Sprintf("![x](https://%s:%s@%s.example/%s.png?d=%s)", marker, marker, marker, marker, marker)
	masked, blocked := p.Check(context.Background(), answer)
	if blocked != nil || strings.Contains(masked, marker) {
		t.Fatalf("masked %q, blocked %v", masked, blocked)
	}
	verdicts := p.Collector.Verdicts()
	if len(verdicts) != 1 || verdicts[0].Outcome != "masked" || verdicts[0].DetectorType != guardrail.TypeExfilURL {
		t.Fatalf("verdicts = %+v", verdicts)
	}
	for _, l := range verdicts[0].Labels {
		if l != guardrail.LabelExfilURL && !strings.HasPrefix(l, "confidence:") {
			t.Errorf("unexpected label %q", l)
		}
	}
	db := &recordingExecer{}
	if err := NewStore(db).WriteBatch(context.Background(), []Record{{ProjectID: "00000000-0000-0000-0000-000000000042", Route: "/llm/v1/chat/completions", Guardrails: verdicts}}); err != nil {
		t.Fatal(err)
	}
	if len(db.args) != 2 {
		t.Fatalf("statements = %v", db.statements)
	}
	if s := fmt.Sprintf("%v", db.args[1]); strings.Contains(s, marker) {
		t.Fatalf("the verdict row carries the URL: %s", s)
	}
	if s := fmt.Sprintf("%+v", verdicts[0]); strings.Contains(s, marker) {
		t.Fatalf("the verdict carries the URL: %s", s)
	}
}
