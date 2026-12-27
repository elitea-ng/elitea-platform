package adminaccess

import (
	"slices"
	"testing"
)

func roleNames(roles []BuiltInRole) []string {
	names := make([]string, 0, len(roles))
	for _, role := range roles {
		names = append(names, role.Name)
	}
	return names
}

func TestNarrowRolesExcludeTheAdministratorRoles(t *testing.T) {
	got := roleNames(NarrowRoles())
	want := []string{RoleLLMManager, RoleProjectAdministrator, RoleSecurityAuditor, RoleEmergencyAccess}
	if !slices.Equal(got, want) {
		t.Fatalf("narrow roles = %v, want %v", got, want)
	}
}

func TestLLMActionsAreCoveredByTheLLMManager(t *testing.T) {
	got := SuggestNarrowRoles([]RecordedAction{
		{Method: "POST", Route: "/api/v2/console/gateway/providers", Action: "POST /api/v2/console/gateway/providers", Count: 3},
		{Method: "DELETE", Route: "/api/v2/console/gateway/providers/{configID}", Count: 1},
	})
	if got.State != SuggestionCovered {
		t.Fatalf("state = %q, want covered (%+v)", got.State, got)
	}
	if names := roleNames(got.Roles); !slices.Equal(names, []string{RoleLLMManager}) {
		t.Fatalf("roles = %v, want [llm_manager]", names)
	}
	if got.Actions != 4 || !slices.Equal(got.Permissions, []string{LLMCatalogueManage}) {
		t.Fatalf("actions = %d permissions = %v", got.Actions, got.Permissions)
	}
}

func TestTwoAreasNeedTwoNarrowRoles(t *testing.T) {
	got := SuggestNarrowRoles([]RecordedAction{
		{Method: "POST", Route: "/api/v2/console/gateway/providers", Count: 1},
		{Method: "POST", Route: "/api/v2/console/users/console/{projectID}", Count: 1},
	})
	want := []string{RoleLLMManager, RoleProjectAdministrator}
	if got.State != SuggestionCovered || !slices.Equal(roleNames(got.Roles), want) {
		t.Fatalf("got %q %v, want covered by %v", got.State, roleNames(got.Roles), want)
	}
}

func TestAnIdentityProviderEditIsOutsideEveryNarrowRole(t *testing.T) {
	got := SuggestNarrowRoles([]RecordedAction{
		{Method: "POST", Route: "/api/v2/console/gateway/providers", Count: 2},
		{Method: "PUT", Route: IdentityProviderSavePattern, Action: "PUT " + IdentityProviderSavePattern, Count: 1},
	})
	if got.State != SuggestionNotCovered {
		t.Fatalf("state = %q, want not_covered (%+v)", got.State, got)
	}
	if len(got.Roles) != 0 {
		t.Fatalf("roles = %v, want none", roleNames(got.Roles))
	}
	if len(got.Outside) != 1 || got.Outside[0].Route != IdentityProviderSavePattern {
		t.Fatalf("outside = %+v, want the identity provider save", got.Outside)
	}
}

func TestAnActionWithNoEntryIsUnknownAndCounted(t *testing.T) {
	got := SuggestNarrowRoles([]RecordedAction{
		{Method: "POST", Route: "/api/v2/console/no_such_route", Count: 2},
	})
	if got.State != SuggestionUnresolved || got.Actions != 2 || len(got.Unknown) != 1 {
		t.Fatalf("got %+v, want unresolved with the action listed", got)
	}
	mixed := SuggestNarrowRoles([]RecordedAction{
		{Method: "POST", Route: "/api/v2/console/gateway/providers", Count: 1},
		{Method: "POST", Route: "/api/v2/console/no_such_route", Count: 1},
	})
	if mixed.State != SuggestionCovered || len(mixed.Unknown) != 1 || mixed.Actions != 2 {
		t.Fatalf("got %+v, want covered with one unknown action", mixed)
	}
}

func TestNoActionsIsItsOwnAnswer(t *testing.T) {
	got := SuggestNarrowRoles(nil)
	if got.State != SuggestionNoActions || got.Actions != 0 || got.Roles == nil || got.Unknown == nil {
		t.Fatalf("got %+v, want no_actions with empty lists", got)
	}
}

func TestAMultiplexedRoutePicksTheEntryByTheRecordedAction(t *testing.T) {
	got := ResolveRecordedAction("POST", AuthUsersActionPattern, "set_admin_role")
	if !slices.Equal(got, []string{AdminAuthUsers}) {
		t.Fatalf("permissions = %v, want [%s]", got, AdminAuthUsers)
	}
}
