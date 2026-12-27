package projectskills

import (
	"strings"
	"testing"
)

func TestEnabledIsTrueOnlyForTrue(t *testing.T) {
	for name, tc := range map[string]struct {
		meta map[string]any
		want bool
	}{
		"absent (a version from before the amendment)": {map[string]any{}, false},
		"nil meta": {nil, false},
		"false":    {map[string]any{MetaKey: false}, false},
		"a string": {map[string]any{MetaKey: "true"}, false},
		"true":     {map[string]any{MetaKey: true}, true},
	} {
		if got := Enabled(tc.meta); got != tc.want {
			t.Errorf("%s: Enabled = %v, want %v", name, got, tc.want)
		}
	}
}

func TestCheckRefusesANonBoolean(t *testing.T) {
	if err := Check(map[string]any{}); err != nil {
		t.Fatalf("absent: %v", err)
	}
	if err := Check(map[string]any{MetaKey: false}); err != nil {
		t.Fatalf("false: %v", err)
	}
	for _, bad := range []any{"on", 1, nil, map[string]any{}} {
		if err := Check(map[string]any{MetaKey: bad}); err == nil {
			t.Errorf("%v: accepted", bad)
		}
	}
}

func TestDefaultNewTurnsItOnUnlessStated(t *testing.T) {
	fresh := map[string]any{}
	DefaultNew(fresh)
	if fresh[MetaKey] != true {
		t.Fatalf("a new agent's draft: %v", fresh)
	}
	stated := map[string]any{MetaKey: false}
	DefaultNew(stated)
	if stated[MetaKey] != false {
		t.Fatalf("a stated off was overwritten: %v", stated)
	}
	DefaultNew(nil)
}

func TestSearchTermsAreTheWordsThatTellSkillsApart(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"", nil},
		{"  ", nil},
		{"Deploy the Release", []string{"deploy", "release"}},
		{"sea poem, sea!", []string{"sea", "poem"}},
		{"use skills for a PR", nil},
		{"deploy-helper (staging)", []string{"deploy", "helper", "staging"}},
	} {
		got := SearchTerms(tc.query)
		if len(got) != len(tc.want) {
			t.Fatalf("SearchTerms(%q) = %v, want %v", tc.query, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("SearchTerms(%q) = %v, want %v", tc.query, got, tc.want)
			}
		}
	}
	long := strings.Repeat("alpha beta gamma delta epsilon zeta eta theta iota kappa lambda omega zulu ", 2)
	if got := SearchTerms(long); len(got) != searchMaxTerms {
		t.Fatalf("a long query holds %d terms, want %d", len(got), searchMaxTerms)
	}
}
