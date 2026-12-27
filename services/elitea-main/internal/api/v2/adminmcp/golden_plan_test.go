package adminmcp

// The tools/list golden with writes on (ADR-0064, CI test 5): the plan verbs
// join the list for a person who holds an administration permission, and are
// absent while `writes_enabled` is off (the goldens of golden_test.go are that
// state).
//
// UPDATE_GOLDEN=1 go test ./internal/api/v2/adminmcp -run TestToolsListGolden

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

func TestToolsListGoldenWithWritesOn(t *testing.T) {
	role, _ := adminaccess.LookupBuiltInRole(adminaccess.RoleLLMManager)
	set := role.Set()
	scopes := scopesOfferedFor(set)
	rig := newReadRig(t, set...)
	all := slices.Clone(rig.handRig.tools)
	for _, tool := range rig.tools {
		all = append(all, tool)
	}
	all = append(all, PlanVerbTools(PlanDeps{})...)
	all = append(all, BudgetTools(BudgetDeps{})...)
	all = append(all, OnboardTools(OnboardDeps{})...)
	all = append(all, AccessTools(AccessDeps{})...)
	all = append(all, ProviderTools(ProviderDeps{})...)
	cfg, _ := testConfig(t, all...)
	cfg.Authenticator = fakeAuthenticator{user: person(scopes...)}
	cfg.ToolAccess = func(_ context.Context, _ auth.User) bool { return true }
	cfg.WritesEnabled = func(context.Context) bool { return true }
	body, headers := modern("tools/list", "")
	response := post(cfg, &recorder{}, body, headers)
	if response.Code != http.StatusOK {
		t.Fatalf("tools/list: %d %s", response.Code, response.Body.String())
	}
	result := decode(t, response).Result
	goldenJSON(t, "writes_on_role_llm_manager", map[string]any{"role": role.Name, "granted_scopes": scopes, "tools/list": result})
	for _, name := range []string{ToolShowPlan, ToolDiscardPlan, ToolApplyPlan, ToolPlanSetBudget} {
		if !slices.Contains(listedNames(result), name) {
			t.Errorf("writes on does not list %s", name)
		}
	}

	cfg.WritesEnabled = func(context.Context) bool { return false }
	off := decode(t, post(cfg, &recorder{}, body, headers)).Result
	for _, name := range []string{ToolShowPlan, ToolDiscardPlan, ToolApplyPlan, ToolPlanSetBudget} {
		if slices.Contains(listedNames(off), name) {
			t.Errorf("writes off lists %s", name)
		}
	}
}
