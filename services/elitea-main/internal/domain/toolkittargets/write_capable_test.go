package toolkittargets

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
)

// Every family with a list has a tool of a write category in the contract, so
// the scope judges each of them. If a contract change makes one family read
// only, this test names it and the scope stops judging it by itself.
func TestEveryFamilyWithTargetsCanWrite(t *testing.T) {
	for _, toolkitType := range Types() {
		if !WriteCapable(toolkitType) {
			t.Errorf("%s has a list and no tool of a write category", toolkitType)
		}
	}
}

func TestAFamilyWithNoListIsNeverJudged(t *testing.T) {
	if WriteCapable("jira") || MissingRequired("jira", map[string]any{}) {
		t.Fatal("a type with no list was judged")
	}
}

func TestWriteCapableIsDerivedFromTheCategories(t *testing.T) {
	read := func(string) toolcategory.Category { return toolcategory.Read }
	if anyWrite([]string{"get", "list"}, read) {
		t.Fatal("a family of read tools can write")
	}
	mixed := func(tool string) toolcategory.Category {
		if tool == "send" {
			return toolcategory.ExternalSend
		}
		return toolcategory.Read
	}
	if !anyWrite([]string{"get", "send"}, mixed) {
		t.Fatal("a family with an external send tool cannot write")
	}
	// A family with no known tool: every tool not declared is write.
	if !anyWrite(nil, read) {
		t.Fatal("a family with no known tool was read only")
	}
}

func TestMissingRequiredNeedsAnEmptyList(t *testing.T) {
	cases := map[string]struct {
		settings map[string]any
		want     bool
	}{
		"absent":  {map[string]any{}, true},
		"nil":     {nil, true},
		"null":    {map[string]any{SettingKey: nil}, true},
		"empty":   {map[string]any{SettingKey: []any{}}, true},
		"a list":  {map[string]any{SettingKey: []any{"acme/widgets"}}, false},
		"a wrong": {map[string]any{SettingKey: "acme/widgets"}, false},
	}
	for name, tc := range cases {
		if got := MissingRequired("github", tc.settings); got != tc.want {
			t.Errorf("%s: MissingRequired = %v, want %v", name, got, tc.want)
		}
	}
}
