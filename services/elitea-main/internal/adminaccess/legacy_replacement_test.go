package adminaccess

import (
	"slices"
	"testing"
)

const (
	retiredRuntimePluginsName = "runtime.plugins"
	retiredGovernanceName     = "configuration.governance"
)

func TestLegacyReplacementIsRegisteredGrantableAndSorted(t *testing.T) {
	if got := LegacyNames(); !slices.Equal(got, []string{retiredGovernanceName, retiredRuntimePluginsName}) {
		t.Fatalf("LegacyNames() = %v", got)
	}
	for _, legacy := range LegacyNames() {
		got := LegacyReplacement(legacy)
		if len(got) == 0 || !slices.IsSorted(got) {
			t.Fatalf("%s: replacement %v is empty or not sorted", legacy, got)
		}
		for _, name := range got {
			row, ok := Lookup(name)
			if !ok || row.Grantable != GrantableAny {
				t.Errorf("%s: %s is not a registered, grantable name", legacy, name)
			}
		}
		if _, ok := Lookup(legacy); ok {
			t.Errorf("%s is still in the registry", legacy)
		}
	}
	for _, name := range []string{AgentsGovernanceView, AgentsGovernanceManage, LLMCatalogueManage} {
		if !slices.Contains(LegacyReplacement(retiredGovernanceName), name) {
			t.Errorf("%s replacement lacks %s", retiredGovernanceName, name)
		}
	}
	if LegacyReplacement(AccessRolesView) != nil {
		t.Errorf("a name that is not legacy has a replacement")
	}
}

func TestPlanLegacyReplacement(t *testing.T) {
	plan := PlanLegacyReplacement([]string{retiredRuntimePluginsName, PlatformConfigView, AccessRolesView})
	if !slices.Equal(plan.Remove, []string{retiredRuntimePluginsName}) {
		t.Fatalf("remove = %v", plan.Remove)
	}
	if !slices.Equal(plan.Proposed, LegacyReplacement(retiredRuntimePluginsName)) {
		t.Fatalf("proposed = %v", plan.Proposed)
	}
	if slices.Contains(plan.Add, PlatformConfigView) || len(plan.Add) != len(plan.Proposed)-1 {
		t.Fatalf("add = %v: must leave out the held %s", plan.Add, PlatformConfigView)
	}
	both := PlanLegacyReplacement([]string{retiredGovernanceName, retiredRuntimePluginsName})
	if !slices.Equal(both.Remove, []string{retiredGovernanceName, retiredRuntimePluginsName}) {
		t.Fatalf("remove = %v", both.Remove)
	}
	for _, name := range append(LegacyReplacement(retiredRuntimePluginsName), LegacyReplacement(retiredGovernanceName)...) {
		if !slices.Contains(both.Proposed, name) {
			t.Errorf("union lacks %s", name)
		}
	}
	none := PlanLegacyReplacement([]string{AccessRolesView})
	if len(none.Remove) != 0 || len(none.Proposed) != 0 || len(none.Add) != 0 {
		t.Fatalf("plan for a role without legacy names = %+v", none)
	}
}

// No registry row narrows a retired name any more.
func TestNoRowNarrowsARetiredName(t *testing.T) {
	for _, row := range Registry().Rows() {
		for _, legacy := range LegacyNames() {
			if slices.Contains(row.Narrows, legacy) {
				t.Errorf("%s narrows the retired name %s", row.Name, legacy)
			}
		}
	}
}
