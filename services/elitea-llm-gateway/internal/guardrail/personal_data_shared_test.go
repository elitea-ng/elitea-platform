package guardrail

// The personal data cases shared with elitea-main's excerpt masker (ADR-0058
// E7.2b, issue 2683): the masker ports this pack, and both suites read
// testdata/personal_data_cases.json, so the two agree on what a finding is.

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"sort"
	"testing"
)

type personalDataCase struct {
	Name     string `json:"name"`
	Text     string `json:"text"`
	Findings []struct {
		Rule  string `json:"rule"`
		Value string `json:"value"`
	} `json:"findings"`
}

func readPersonalDataCases(t *testing.T) (map[string]int, []personalDataCase) {
	t.Helper()
	raw, err := os.ReadFile("testdata/personal_data_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		IBANLengths map[string]int     `json:"iban_lengths"`
		Cases       []personalDataCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) < 20 {
		t.Fatalf("only %d cases", len(doc.Cases))
	}
	return doc.IBANLengths, doc.Cases
}

func TestPersonalDataMatchesTheSharedCases(t *testing.T) {
	lengths, cases := readPersonalDataCases(t)
	if !maps.Equal(lengths, ibanLengths) {
		t.Errorf("iban_lengths of the shared file differs from ibanLengths")
	}
	d, err := newPersonalDataDetector(map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, c := range cases {
		found, err := d.detect(context.Background(), Env{}, StageInput, c.Text)
		if err != nil {
			t.Fatal(err)
		}
		sort.Slice(found, func(i, j int) bool { return found[i].Start < found[j].Start })
		var got, want []string
		for _, f := range found {
			got = append(got, f.Label+"="+c.Text[f.Start:f.End])
		}
		for _, f := range c.Findings {
			want = append(want, f.Rule+"="+f.Value)
			kinds[f.Rule] = true
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %q, the shared case says %q", c.Name, got, want)
		}
	}
	for _, id := range PersonalDataRuleIDs() {
		if !kinds[id] {
			t.Errorf("no shared case finds %s", id)
		}
	}
}
