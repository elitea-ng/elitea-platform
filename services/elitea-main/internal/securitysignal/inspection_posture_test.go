package securitysignal

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// detectorConfidenceCases is the gateway's shared case file.
const detectorConfidenceCases = "../../../elitea-llm-gateway/internal/guardrail/testdata/detector_confidence.json"

// The table of declared detector confidence equals the gateway's case file
// (ADR-0058 E1.12): the gateway owns the mapping, Main keeps a copy.
func TestPromptAttackDetectorTableIsTheGatewayCaseFile(t *testing.T) {
	raw, err := os.ReadFile(detectorConfidenceCases)
	if err != nil {
		t.Fatalf("read the gateway's case file: %v (if it moved, update the path; do not delete the guard)", err)
	}
	var doc struct {
		Cases []struct {
			Type       string `json:"type"`
			FillsSlot  bool   `json:"fills_slot"`
			Confidence string `json:"confidence"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) != len(promptAttackDetectors) {
		t.Fatalf("%d cases, %d types in Main's table", len(doc.Cases), len(promptAttackDetectors))
	}
	for _, c := range doc.Cases {
		conf, fills, ok := PromptAttackDetectorConfidence(c.Type)
		if !ok || string(conf) != c.Confidence || fills != c.FillsSlot {
			t.Errorf("%s: Main says %q fills %v (known %v), the gateway %q fills %v", c.Type, conf, fills, ok, c.Confidence, c.FillsSlot)
		}
	}
}

func guardRow(name string, enabled bool, body string) GuardrailRow {
	return GuardrailRow{Name: name, Enabled: enabled, Data: []byte(body)}
}

// baselineRows are the three rows of the shared migration.
var baselineRows = []GuardrailRow{
	guardRow("baseline-secrets-input", true, `{"guardrail": {"stage": "input", "detectors": [{"type": "secrets", "action": "flag"}]}}`),
	guardRow("baseline-secrets-output", true, `{"guardrail": {"stage": "output", "detectors": [{"type": "secrets", "action": "flag"}]}}`),
	guardRow("baseline-prompt-injection", true, `{"guardrail": {"stage": "input", "detectors": [{"type": "injection_heuristic", "action": "flag", "content": "all", "slot": "prompt_injection"}]}}`),
}

func reasons(entries []InspectionPostureEntry) []string {
	var out []string
	for _, e := range entries {
		out = append(out, e.Reason)
	}
	return out
}

func TestInspectionPosture(t *testing.T) {
	classifier := guardRow("classifier", true, `{"guardrail": {"stage": "input", "detectors": [{"type": "llama_guard", "action": "block", "slot": "prompt_injection", "url": "https://guard.example.invalid"}]}}`)
	for _, c := range []struct {
		name string
		rows []GuardrailRow
		want []string
	}{
		{"no row", nil, []string{PostureInspectionDisabled, PostureNoPromptAttackDetector}},
		{"rows disabled", []GuardrailRow{guardRow("x", false, `{"guardrail": {"stage": "input", "detectors": [{"type": "secrets", "action": "flag"}]}}`)},
			[]string{PostureInspectionDisabled, PostureNoPromptAttackDetector}},
		{"a row with no detector", []GuardrailRow{guardRow("x", true, `{"guardrail": {"stage": "input", "detectors": []}}`)},
			[]string{PostureInspectionDisabled, PostureNoPromptAttackDetector}},
		{"baseline only", baselineRows, []string{PostureNoPromptAttackDetector}},
		{"baseline and a classifier adapter in the slot", append(slices.Clone(baselineRows), classifier), nil},
		{"a classifier outside the slot", []GuardrailRow{guardRow("c", true, `{"guardrail": {"stage": "input", "detectors": [{"type": "llama_guard", "action": "flag"}]}}`)},
			[]string{PostureNoPromptAttackDetector}},
		{"the classifier row disabled", append(slices.Clone(baselineRows), GuardrailRow{Name: "c", Enabled: false, Data: classifier.Data}),
			[]string{PostureNoPromptAttackDetector}},
	} {
		if got := reasons(InspectionPostureOf(c.rows)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
