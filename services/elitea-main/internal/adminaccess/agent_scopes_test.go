package adminaccess_test

import (
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// V4 (ADR-0064 verification, "Scopes"): a registry permission is a possible
// member of an area scope exactly when a token may hold it; a seeded-only or
// legacy name is never a member of any scope and never in an mcp set.
func TestAPermissionIsAScopeMemberOnlyWhenATokenMayHoldIt(t *testing.T) {
	members := map[string]string{}
	for _, scope := range adminaccess.AgentScopes() {
		for _, name := range adminaccess.AgentScopeMembers(scope) {
			if other, dup := members[name]; dup && !sameArea(scope, other) {
				t.Errorf("%s is a member of the scopes %s and %s", name, scope, other)
			}
			members[name] = scope
		}
	}
	covers := adminaccess.AgentScopeCovers(adminaccess.AgentScopes())
	for _, row := range adminaccess.Registry().Rows() {
		_, isMember := members[row.Name]
		if isMember != row.Token {
			t.Errorf("%s: scope member = %v, token-eligible = %v", row.Name, isMember, row.Token)
		}
		if covers(row.Name) != row.Token {
			t.Errorf("%s: covered by every scope = %v, token-eligible = %v", row.Name, covers(row.Name), row.Token)
		}
		if isMember && (row.Grantable == adminaccess.GrantableSeededOnly || adminaccess.IsLegacy(row.Name)) {
			t.Errorf("%s is seeded-only or legacy and is a scope member", row.Name)
		}
	}
	if covers("not.a.permission") {
		t.Error("a name outside the registry is covered")
	}
	if len(adminaccess.AgentScopeMembers(adminaccess.AgentScopePersonalData)) != 0 {
		t.Error("the personal data scope admits permissions")
	}
}

func sameArea(a, b string) bool {
	areaA, _, _ := adminaccess.ParseAgentScope(a)
	areaB, _, _ := adminaccess.ParseAgentScope(b)
	return areaA == areaB
}

func TestScopeNamesRoundTrip(t *testing.T) {
	scopes := adminaccess.AgentScopes()
	if got, want := len(scopes), 2*len(adminaccess.Areas())+1; got != want {
		t.Fatalf("%d scopes, want %d (two per area and personal data)", got, want)
	}
	for _, scope := range scopes {
		if !adminaccess.KnownAgentScope(scope) {
			t.Errorf("%s is not known", scope)
		}
		if scope == adminaccess.AgentScopePersonalData {
			continue
		}
		area, access, ok := adminaccess.ParseAgentScope(scope)
		if !ok || adminaccess.AgentScopeName(area, access) != scope {
			t.Errorf("%s does not round-trip", scope)
		}
	}
	for _, bad := range []string{"", "admin:", "admin:security", "admin:security:rw", "admin:nowhere:read", "security:read"} {
		if adminaccess.KnownAgentScope(bad) {
			t.Errorf("%q is a scope", bad)
		}
	}
}

func TestAReadScopeOpensReadsAndAWriteScopeOpensApplies(t *testing.T) {
	var name string
	for _, row := range adminaccess.Registry().Rows() {
		if row.Token {
			name = row.Name
			break
		}
	}
	row, _ := adminaccess.Lookup(name)
	read := []string{adminaccess.AgentScopeName(row.Area, adminaccess.ScopeRead)}
	write := []string{adminaccess.AgentScopeName(row.Area, adminaccess.ScopeWrite)}
	if !adminaccess.AgentScopeOpens(read, name, adminaccess.ScopeRead) || adminaccess.AgentScopeOpens(read, name, adminaccess.ScopeWrite) {
		t.Error("a read scope must open reads and nothing else")
	}
	if !adminaccess.AgentScopeOpens(write, name, adminaccess.ScopeWrite) || adminaccess.AgentScopeOpens(write, name, adminaccess.ScopeRead) {
		t.Error("a write scope must open applies and nothing else")
	}
	other := adminaccess.AreaPlatform
	if row.Area == other {
		other = adminaccess.AreaSecurity
	}
	if adminaccess.AgentScopeOpens([]string{adminaccess.AgentScopeName(other, adminaccess.ScopeRead)}, name, adminaccess.ScopeRead) {
		t.Error("a scope of another area opens the permission")
	}
}

// A person who holds an area only through a legacy name gets no scope for it,
// and the helper names the narrow permission that would grant it.
func TestALegacyOnlyHolderGetsNoScopeAndTheHelperNamesTheNarrowPermission(t *testing.T) {
	legacy := adminaccess.LegacyNames()
	if len(legacy) == 0 {
		t.Skip("no legacy name is left in the registry: the hint has nothing to say")
	}
	hinted := 0
	for _, name := range legacy {
		if adminaccess.AgentScopeCovers(adminaccess.AgentScopes())(name) {
			t.Errorf("legacy name %s is covered by a scope", name)
		}
		hints := adminaccess.AgentScopeHints([]string{name})
		for _, hint := range hints {
			hinted++
			if hint.Legacy != name || len(hint.Narrow) == 0 {
				t.Errorf("hint %+v does not name the legacy holder's permission", hint)
			}
			for _, narrow := range hint.Narrow {
				row, ok := adminaccess.Lookup(narrow)
				if !ok || !row.Token || row.Area != hint.Area || !slices.Contains(adminaccess.LegacyReplacement(name), narrow) {
					t.Errorf("%s is not a scope member of %s that narrows %s", narrow, hint.Area, name)
				}
			}
			// Holding the narrow permission instead ends the hint for the area.
			for _, h := range adminaccess.AgentScopeHints([]string{name, hint.Narrow[0]}) {
				if h.Area == hint.Area {
					t.Errorf("area %s is still hinted for a holder of %s", hint.Area, hint.Narrow[0])
				}
			}
		}
	}
	if hinted == 0 {
		t.Error("no legacy holder got a hint: the registry has no narrow permission for a legacy name")
	}
	// A holder of an area through a narrow permission is not hinted for it.
	if got := adminaccess.AgentScopeHints([]string{adminaccess.SecuritySignalsReview}); len(got) != 0 {
		t.Errorf("hints for a holder of a narrow permission: %+v", got)
	}
}
