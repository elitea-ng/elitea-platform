package guardrails

import (
	"reflect"
	"testing"
)

// A rule for the Kubernetes toolkit holds under both names of the type,
// whichever one it was written with, here and in the document the worker reads.
func TestABlockingRuleHoldsUnderEveryNameOfTheType(t *testing.T) {
	names := []string{"k8s", "kubernetes"}
	for _, written := range names {
		blockedTool := NewPolicy(PolicyInput{BlockedTools: map[string][]string{written: {"run_it"}}})
		blockedToolkit := NewPolicy(PolicyInput{BlockedToolkits: []string{written}})
		suspended := Policy{}.WithSuspendedToolkits([]string{written})
		for _, asked := range names {
			if !blockedTool.ToolBlocked(asked, "run_it") || blockedTool.ToolBlocked(asked, "look") {
				t.Errorf("tool rule for %s does not hold as written for %s", written, asked)
			}
			if !blockedToolkit.ToolkitBlocked(asked) {
				t.Errorf("toolkit rule for %s does not hold for %s", written, asked)
			}
			if !suspended.ToolkitSuspended(asked) {
				t.Errorf("suspension of %s does not hold for %s", written, asked)
			}
			if got := blockedTool.Runtime().BlockedTools[asked]; !reflect.DeepEqual(got, []string{"runit"}) {
				t.Errorf("worker document for a rule on %s: %s = %v", written, asked, got)
			}
		}
		if got := blockedToolkit.Runtime().BlockedToolkits; !reflect.DeepEqual(got, names) {
			t.Errorf("worker document blocks %v, want %v", got, names)
		}
	}
	both := NewPolicy(PolicyInput{BlockedTools: map[string][]string{"k8s": {"a"}, "kubernetes": {"b"}}})
	for _, asked := range names {
		if !both.ToolBlocked(asked, "a") || !both.ToolBlocked(asked, "b") {
			t.Errorf("rules under both names are not joined for %s", asked)
		}
	}
	if other := NewPolicy(PolicyInput{BlockedToolkits: []string{"slack"}}).Runtime().BlockedToolkits; !reflect.DeepEqual(other, []string{"slack"}) {
		t.Errorf("a type with one name is stored as %v", other)
	}
}
