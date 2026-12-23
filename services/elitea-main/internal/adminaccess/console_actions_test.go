package adminaccess_test

import (
	"regexp"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

var actionID = regexp.MustCompile(`^[a-z]+(_[a-z]+)*$`)

// TestConsoleActionTable holds the action table to the permission table:
// every action maps at least one registered name, ids are unique, sorted and
// name no permission.
func TestConsoleActionTable(t *testing.T) {
	t.Parallel()
	actions := adminaccess.ConsoleActions()
	ids := make([]string, 0, len(actions))
	for _, action := range actions {
		if !actionID.MatchString(action.ID) {
			t.Errorf("action id %q is not a snake_case word list", action.ID)
		}
		if len(action.Permissions) == 0 {
			t.Errorf("action %q maps no permission", action.ID)
		}
		for _, name := range action.Permissions {
			if _, ok := adminaccess.Lookup(name); !ok {
				t.Errorf("action %q maps %q, which is not a row of the permission table", action.ID, name)
			}
			if name == action.ID {
				t.Errorf("action %q is named after a permission", action.ID)
			}
		}
		ids = append(ids, action.ID)
	}
	if !slices.IsSorted(ids) || len(slices.Compact(slices.Clone(ids))) != len(ids) {
		t.Errorf("action ids are not sorted and unique: %v", ids)
	}
}

// TestConsoleActionsHeld answers by the set held, for built-in roles whose
// sets differ in exactly the narrow names the actions exist for.
func TestConsoleActionsHeld(t *testing.T) {
	t.Parallel()
	if got := adminaccess.ConsoleActionsHeld(adminaccess.Set{}); len(got) != 0 {
		t.Errorf("an empty set holds %v, want none", got)
	}
	held := adminaccess.ConsoleActionsHeld(adminaccess.Set{adminaccess.ProjectsProjectCreate: true})
	if !slices.Equal(held, []string{"project_create"}) {
		t.Errorf("project.create alone holds %v, want [project_create]", held)
	}
	// A retired legacy name opens nothing.
	held = adminaccess.ConsoleActionsHeld(adminaccess.Set{"configuration.governance": true})
	if len(held) != 0 {
		t.Errorf("configuration.governance holds %v, want none", held)
	}
	// No console item carries security.export.manage: the action is the
	// Export tab's only gate in the console (ADR-0058 E5.10).
	held = adminaccess.ConsoleActionsHeld(adminaccess.Set{adminaccess.SecurityExportManage: true})
	if !slices.Equal(held, []string{"security_export_manage"}) {
		t.Errorf("security.export.manage holds %v, want [security_export_manage]", held)
	}
	// The signal drawer's controls (ADR-0058 E5.4b, E5.5b): each name opens
	// its own action and nothing else.
	for name, want := range map[string]string{
		adminaccess.SecuritySignalsReview:     "security_signals_review",
		adminaccess.SafetySuspend:             "safety_suspend",
		adminaccess.RunsEvidenceRead:          "runs_evidence_read",
		adminaccess.SecuritySignalsReidentify: "security_signals_reidentify",
		adminaccess.SecuritySignalsManage:     "security_signals_manage",
		adminaccess.LLMPolicyManage:           "llm_policy_manage",
		// Propose and cancel, confirm and decline (ADR-0039 A2.7).
		adminaccess.CredentialGovernanceModeManage:  "credential_governance_mode_manage",
		adminaccess.CredentialGovernanceModeApprove: "credential_governance_mode_approve",
	} {
		if held := adminaccess.ConsoleActionsHeld(adminaccess.Set{name: true}); !slices.Equal(held, []string{want}) {
			t.Errorf("%s holds %v, want [%s]", name, held, want)
		}
	}
	if held := adminaccess.ConsoleActionsHeld(adminaccess.Set{"no.such.permission": true}); len(held) != 0 {
		t.Errorf("an unknown name holds %v, want none", held)
	}

	for _, tc := range []struct {
		role      string
		wants     []string
		wantsNone []string
	}{
		// Both hold break-glass at write; only the auditor reviews and only
		// the emergency persona requests.
		{role: "security_auditor", wants: []string{"break_glass_review", "audit_trail_view", "access_read"}, wantsNone: []string{"break_glass_request", "users_manage"}},
		{role: "emergency_access", wants: []string{"break_glass_request"}, wantsNone: []string{"break_glass_review", "access_read"}},
	} {
		role, ok := adminaccess.LookupBuiltInRole(tc.role)
		if !ok || !role.DeclaresSet() {
			t.Fatalf("built-in role %q declares no set", tc.role)
		}
		set := adminaccess.Set{}
		for _, name := range role.Set() {
			set[name] = true
		}
		held := adminaccess.ConsoleActionsHeld(set)
		for _, want := range tc.wants {
			if !slices.Contains(held, want) {
				t.Errorf("%s holds %v, want %q", tc.role, held, want)
			}
		}
		for _, absent := range tc.wantsNone {
			if slices.Contains(held, absent) {
				t.Errorf("%s holds %q, want it absent", tc.role, absent)
			}
		}
	}
}
