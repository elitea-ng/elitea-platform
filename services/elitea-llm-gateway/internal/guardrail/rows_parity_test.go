package guardrail

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

type rowCase struct {
	Name  string `json:"name"`
	Valid bool   `json:"valid"`
	// EffectiveFailMode is the fail mode the valid row compiles to;
	// elitea-main computes the same value from the stored row
	// (governance_guardrail_test.go).
	EffectiveFailMode string         `json:"effective_fail_mode"`
	Data              map[string]any `json:"data"`
}

// TestRowCases runs ParseRow over testdata/rows.json. elitea-main runs its
// write-side check over the same file (governance_guardrail_test.go).
func TestRowCases(t *testing.T) {
	raw, err := os.ReadFile("testdata/rows.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []rowCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) < 10 {
		t.Fatalf("only %d cases", len(doc.Cases))
	}
	for _, c := range doc.Cases {
		row, err := ParseRow("r", c.Data)
		if c.Valid && err != nil {
			t.Errorf("%s: ParseRow refused a valid row: %v", c.Name, err)
		}
		if c.Valid && err == nil && row.FailMode != c.EffectiveFailMode {
			t.Errorf("%s: compiled fail mode %q, the case file says %q", c.Name, row.FailMode, c.EffectiveFailMode)
		}
		if !c.Valid && err == nil {
			t.Errorf("%s: ParseRow accepted an invalid row", c.Name)
		}
	}
}

// TestBaselineMigrationRowsParse: the three rows the shared migration
// inserts on a fresh install (ADR-0058 E1.12, issue 2353) parse, flag only,
// and compile to fail open; elitea-main runs its write-side check over the
// same file (governance_guardrail_test.go).
func TestBaselineMigrationRowsParse(t *testing.T) {
	matches, err := filepath.Glob("../../../elitea-main/migrations/shared/*_guardrail_baseline_row.sql")
	if err != nil || len(matches) != 1 {
		t.Fatalf("the baseline migration: %v %v", matches, err)
	}
	raw, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	bodies := regexp.MustCompile(`'(\{"guardrail".*?\})'::jsonb`).FindAllStringSubmatch(string(raw), -1)
	if len(bodies) != 3 {
		t.Fatalf("%d row bodies, want 3", len(bodies))
	}
	slot := 0
	for _, b := range bodies {
		var data map[string]any
		if err := json.Unmarshal([]byte(b[1]), &data); err != nil {
			t.Fatal(err)
		}
		row, err := ParseRow("baseline", data)
		if err != nil {
			t.Fatalf("%s: %v", b[1], err)
		}
		if row.FailMode != "open" {
			t.Errorf("%s: fail mode %q, want open", b[1], row.FailMode)
		}
		for _, d := range row.Detectors {
			if d.Action != ActionFlag {
				t.Errorf("%s: detector %s action %q, want flag", b[1], d.Type, d.Action)
			}
			if d.Slot == SlotPromptInjection {
				slot++
			}
		}
	}
	if slot != 1 {
		t.Fatalf("%d detectors fill the prompt_injection slot, want 1", slot)
	}
}
