package chatdiscovery

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// TestWeakDescriptionMatchesBenchGolden holds the rule to its port in
// tools/discovery-bench (lib/governed.mjs). When it fails, change the port and
// write the file with `node tools/discovery-bench/bench.mjs golden --write`.
func TestWeakDescriptionMatchesBenchGolden(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../../../tools/discovery-bench/fixtures/golden/governed-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Limits struct{ Searches, Describes, Launches int }
		Weak   struct {
			MinCharacters    int      `json:"min_characters"`
			PlaceholderWords []string `json:"placeholder_words"`
			Cases            []struct {
				Name, Description string
				Weak              bool
			}
		}
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	if golden.Weak.MinCharacters != MinDescriptionRunes || !slices.Equal(golden.Weak.PlaceholderWords, strings.Fields(placeholderWords)) {
		t.Error("the shortest description or the placeholder words differ from the bench golden file")
	}
	limits := DefaultLimits()
	if golden.Limits.Searches != limits.SearchesPerTurn || golden.Limits.Describes != limits.DescribesPerTurn || golden.Limits.Launches != limits.LaunchesPerTurn {
		t.Errorf("the limits %+v differ from the bench golden file: %+v", limits, golden.Limits)
	}
	if len(golden.Weak.Cases) == 0 {
		t.Fatal("the bench golden file holds no case")
	}
	for _, c := range golden.Weak.Cases {
		if got := WeakDescription(c.Name, c.Description); got != c.Weak {
			t.Errorf("WeakDescription(%q, %q) = %v, the bench golden file has %v", c.Name, c.Description, got, c.Weak)
		}
	}
}
