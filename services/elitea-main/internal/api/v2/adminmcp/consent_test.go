package adminmcp

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func TestTheOfferPreselectsReadScopesOnly(t *testing.T) {
	var all []string
	for _, area := range adminaccess.Areas() {
		all = append(all, adminaccess.AgentScopeMembers(adminaccess.AgentScopeName(area, adminaccess.ScopeRead))...)
		if areaTitles[area] == "" {
			t.Errorf("the area %s has no title", area)
		}
	}
	offer := offerFor(all)
	var names []string
	for _, scope := range offer.Scopes {
		names = append(names, scope.Name)
		_, access, isArea := adminaccess.ParseAgentScope(scope.Name)
		if want := isArea && access == adminaccess.ScopeRead; scope.Preselected != want {
			t.Errorf("%s preselected = %t", scope.Name, scope.Preselected)
		}
	}
	if !slices.Equal(names, adminaccess.AgentScopes()) || len(offer.Notes) != 0 {
		t.Fatalf("offer = %v, notes %v", names, offer.Notes)
	}
}

func TestTheOfferLeavesOutSeededOnlyAndLegacyPermissions(t *testing.T) {
	offer := offerFor([]string{"admin.auth.users.super_admin", "identity.sso.trust.manage"})
	if len(offer.Scopes) != 0 {
		t.Fatalf("seeded-only permissions offered %v", offer.Scopes)
	}
	for _, legacy := range adminaccess.LegacyNames() {
		offer := offerFor([]string{legacy})
		if len(offer.Scopes) != 0 {
			t.Errorf("%s offered %v", legacy, offer.Scopes)
		}
		for _, hint := range adminaccess.AgentScopeHints([]string{legacy}) {
			if !slices.ContainsFunc(offer.Notes, func(note string) bool {
				return strings.Contains(note, legacy) && strings.Contains(note, hint.Narrow[0])
			}) {
				t.Errorf("%s: no note names %s in %v", legacy, hint.Narrow[0], offer.Notes)
			}
		}
	}
}

func TestTheOfferIsOfThisEndpointOnly(t *testing.T) {
	if _, err := (Consent{}).Offer(t.Context(), nativeauth.Resource{Path: "/llm"}, auth.User{}); !errors.Is(err, nativeauth.ErrInvalidTarget) {
		t.Fatalf("another resource: %v", err)
	}
	if _, err := (Consent{}).Offer(t.Context(), nativeauth.Resource{Path: nativeauth.AdminMCPPath}, auth.User{}); err == nil {
		t.Fatal("no resolver composed, and an offer was made")
	}
}

func TestTheClassOfAGrantIsItsWidestScope(t *testing.T) {
	read := adminaccess.AgentScopeName(adminaccess.AreaSecurity, adminaccess.ScopeRead)
	write := adminaccess.AgentScopeName(adminaccess.AreaSecurity, adminaccess.ScopeWrite)
	for want, scopes := range map[string][]string{
		securitysignal.ScopeClassRead:         {read},
		securitysignal.ScopeClassWrite:        {write, read},
		securitysignal.ScopeClassPersonalData: {write, adminaccess.AgentScopePersonalData, read},
	} {
		if got := (Consent{}).Class(scopes); got != want {
			t.Errorf("%v = %s, want %s", scopes, got, want)
		}
	}
	if got := (Consent{}).Class([]string{"unknown"}); got != securitysignal.ScopeClassWrite {
		t.Errorf("an unknown scope = %s, want the wider class", got)
	}
}
