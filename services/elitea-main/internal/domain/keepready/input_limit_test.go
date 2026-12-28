package keepready

import (
	"encoding/json"
	"os"
	"testing"
)

type inputLimitFixture struct {
	Cases []struct {
		Name          string `json:"name"`
		ContextWindow int    `json:"context_window"`
		MaxOutput     int    `json:"max_output"`
		MaxInput      *int   `json:"max_input"`
		InputLimit    int    `json:"input_limit"`
	} `json:"cases"`
	Invalid []struct {
		Name          string `json:"name"`
		ContextWindow int    `json:"context_window"`
		MaxOutput     int    `json:"max_output"`
		MaxInput      *int   `json:"max_input"`
	} `json:"invalid"`
}

// The same fixture is read by the Rust context budget's test: the page and the
// worker count the same input.
func TestInputLimitMatchesTheSharedFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/input_limits.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture inputLimitFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) == 0 || len(fixture.Invalid) == 0 {
		t.Fatal("the fixture has no cases")
	}
	for _, c := range fixture.Cases {
		got, ok := InputLimit(c.ContextWindow, c.MaxOutput, c.MaxInput)
		if !ok || got != c.InputLimit {
			t.Errorf("%s: got %d (%v), want %d", c.Name, got, ok, c.InputLimit)
		}
	}
	for _, c := range fixture.Invalid {
		if got, ok := InputLimit(c.ContextWindow, c.MaxOutput, c.MaxInput); ok {
			t.Errorf("%s: got %d, want no limit", c.Name, got)
		}
	}
}
