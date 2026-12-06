package guardrail

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

type detectorConfidenceCase struct {
	Type       string `json:"type"`
	FillsSlot  bool   `json:"fills_slot"`
	Confidence string `json:"confidence"`
}

// TestDetectorConfidenceCaseFile: the shared case file names every detector
// type once, with the confidence typeConfidence declares and whether the
// slot rule lets it fill the prompt_injection slot (ADR-0058 E1.12, issue
// 2353). elitea-main reads the same file for its inspection posture.
func TestDetectorConfidenceCaseFile(t *testing.T) {
	raw, err := os.ReadFile("testdata/detector_confidence.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []detectorConfidenceCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, c := range doc.Cases {
		types = append(types, c.Type)
		if got := typeConfidence(c.Type); got != c.Confidence {
			t.Errorf("%s: typeConfidence %q, the case file says %q", c.Type, got, c.Confidence)
		}
		d := &Detector{Type: c.Type, Action: ActionFlag}
		fills := parseDetectorScope(d, map[string]any{"slot": SlotPromptInjection}) == nil
		if fills != c.FillsSlot {
			t.Errorf("%s: fills the slot %v, the case file says %v", c.Type, fills, c.FillsSlot)
		}
	}
	want := DetectorTypes()
	slices.Sort(want)
	slices.Sort(types)
	if !slices.Equal(types, want) {
		t.Fatalf("case file types %q, the gateway's detector types %q", types, want)
	}
}
