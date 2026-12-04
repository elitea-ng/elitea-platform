package adminaccess

import (
	"slices"
	"testing"
)

func TestLegacyReplacementIsEveryGrantableNarrowName(t *testing.T) {
	for _, legacy := range LegacyNames() {
		got := LegacyReplacement(legacy)
		if len(got) == 0 {
			t.Fatalf("%s: no replacement", legacy)
		}
		if !slices.IsSorted(got) {
			t.Errorf("%s: replacement not sorted: %v", legacy, got)
		}
		for _, row := range Registry().Rows() {
			narrows := slices.Contains(row.Narrows, legacy)
			want := narrows && row.Grantable == GrantableAny && !row.Legacy
			if slices.Contains(got, row.Name) != want {
				t.Errorf("%s: %s in the replacement = %v, want %v", legacy, row.Name, !want, want)
			}
			if row.Grantable == GrantableSeededOnly && slices.Contains(got, row.Name) {
				t.Errorf("%s: seeded_only %s proposed for a custom role", legacy, row.Name)
			}
		}
	}
	// The agent governance pair of R0.15 replaces configuration.governance.
	governance := LegacyReplacement(ConfigurationGovernance)
	for _, name := range []string{AgentsGovernanceView, AgentsGovernanceManage, LLMCatalogueManage} {
		if !slices.Contains(governance, name) {
			t.Errorf("configuration.governance replacement lacks %s: %v", name, governance)
		}
	}
	if LegacyReplacement(AccessRolesView) != nil {
		t.Errorf("a name that is not legacy has a replacement")
	}
}

func TestPlanLegacyReplacement(t *testing.T) {
	plan := PlanLegacyReplacement([]string{RuntimePlugins, PlatformConfigView, AccessRolesView})
	if !slices.Equal(plan.Remove, []string{RuntimePlugins}) {
		t.Fatalf("remove = %v", plan.Remove)
	}
	if !slices.Equal(plan.Proposed, LegacyReplacement(RuntimePlugins)) {
		t.Fatalf("proposed = %v", plan.Proposed)
	}
	if slices.Contains(plan.Add, PlatformConfigView) || len(plan.Add) != len(plan.Proposed)-1 {
		t.Fatalf("add = %v: must leave out the held %s", plan.Add, PlatformConfigView)
	}

	both := PlanLegacyReplacement([]string{ConfigurationGovernance, RuntimePlugins})
	if !slices.Equal(both.Remove, []string{ConfigurationGovernance, RuntimePlugins}) {
		t.Fatalf("remove = %v", both.Remove)
	}
	for _, name := range append(LegacyReplacement(RuntimePlugins), LegacyReplacement(ConfigurationGovernance)...) {
		if !slices.Contains(both.Proposed, name) {
			t.Errorf("union lacks %s", name)
		}
	}

	none := PlanLegacyReplacement([]string{AccessRolesView})
	if len(none.Remove) != 0 || len(none.Proposed) != 0 || len(none.Add) != 0 {
		t.Fatalf("plan for a role without legacy names = %+v", none)
	}
}

// The replacement leaves nothing of the narrowing relation out: no row that a
// custom role cannot receive (seeded_only, or a legacy name) narrows a legacy
// name. If one ever did, the replacement would drop what that row opens, and
// the Access page would have to say so before the replacement.
func TestNoUngrantableRowNarrowsALegacyName(t *testing.T) {
	for _, row := range Registry().Rows() {
		if row.Grantable == GrantableAny && !row.Legacy {
			continue
		}
		for _, legacy := range LegacyNames() {
			if slices.Contains(row.Narrows, legacy) {
				t.Errorf("%s (grantable %v, legacy %v) narrows %s: LegacyReplacement drops it",
					row.Name, row.Grantable, row.Legacy, legacy)
			}
		}
	}
}
