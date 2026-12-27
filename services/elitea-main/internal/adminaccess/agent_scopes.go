package adminaccess

// # The area scopes of an admin MCP session (ADR-0064 decision 4, "Scopes")
//
// An `mcp` credential acts as one person: the person's STANDING set, cut to
// the scopes granted to the client at consent. There are two scopes for each
// of the six console areas and one scope for personal data:
//
//   - `admin:<area>:read`: read tools, and the planning tools of routes gated
//     by any permission the person holds in the area, whatever its class.
//     Several areas have no read permission (the Users list is gated by
//     admin.auth.users), so the scope is per AREA, not per permission class.
//     It opens reads and planning; it never opens an apply.
//   - `admin:<area>:write`: applying a plan step in the area, under the
//     person's permissions.
//   - `admin:personal_data`: the read views that return personal data. It
//     carries no permission: it is checked by the tools that return such data.
//
// No new permission is added. The scopes cover only the permissions a token
// may hold (Permission.Token, set by tokenScopeEligible in permissions.go): a
// seeded-only name (identity trust, the global administrator's own name, the
// break-glass set) and a legacy name are never a member of any scope, so
// they are never in an `mcp` administration set. A person who holds an area
// only through a legacy name gets no scope for it; AgentScopeHints names the
// narrow permission that would grant it.
//
// An elevation never counts: the set is cut from the STANDING set (the
// resolver's mcp case), and the admission function refuses a person under an
// active elevation.

import (
	"slices"
	"strings"
)

// ScopeAccess is the half of an area a scope opens.
type ScopeAccess string

// The two halves of an area.
const (
	ScopeRead  ScopeAccess = "read"
	ScopeWrite ScopeAccess = "write"
)

const (
	agentScopePrefix = "admin:"
	// AgentScopePersonalData is the personal data scope (ADR-0064 decision
	// 7). It is never preselected on the consent page.
	AgentScopePersonalData = agentScopePrefix + "personal_data"
)

// PersonalData is the answer of the two rules of ADR-0064 decision 7.
type PersonalData string

// The answers: the personal data may be shown, or which of the two rules
// withholds it.
const (
	PersonalDataShown        PersonalData = ""
	PersonalDataScopeMissing PersonalData = "scope_missing"
	PersonalDataExternalOff  PersonalData = "external_off"
)

// DecidePersonalData is the one decision of whether a client may be shown names and
// addresses: the client holds the personal data scope, and the platform allows
// personal data for external clients (every administration MCP client is one).
// The read tools, the answer to the creation of a plan and the lookups of the plan
// tools all use it, so they cannot disagree.
func DecidePersonalData(scopes []string, externalAllowed bool) PersonalData {
	switch {
	case !slices.Contains(scopes, AgentScopePersonalData):
		return PersonalDataScopeMissing
	case !externalAllowed:
		return PersonalDataExternalOff
	}
	return PersonalDataShown
}

// AgentScopeName answers the scope that opens one half of an area.
func AgentScopeName(area Area, access ScopeAccess) string {
	return agentScopePrefix + string(area) + ":" + string(access)
}

// AgentScopes lists every scope of the admin MCP endpoint: the read and write
// scope of each area in console order, then the personal data scope.
func AgentScopes() []string {
	var scopes []string
	for _, area := range Areas() {
		scopes = append(scopes, AgentScopeName(area, ScopeRead), AgentScopeName(area, ScopeWrite))
	}
	return append(scopes, AgentScopePersonalData)
}

// ParseAgentScope reads an area scope. It answers false for the personal data
// scope and for any string that is not a scope.
func ParseAgentScope(scope string) (Area, ScopeAccess, bool) {
	rest, ok := strings.CutPrefix(scope, agentScopePrefix)
	if !ok {
		return "", "", false
	}
	name, access, ok := strings.Cut(rest, ":")
	if !ok {
		return "", "", false
	}
	switch ScopeAccess(access) {
	case ScopeRead, ScopeWrite:
	default:
		return "", "", false
	}
	for _, area := range Areas() {
		if string(area) == name {
			return area, ScopeAccess(access), true
		}
	}
	return "", "", false
}

// KnownAgentScope reports whether scope is one of AgentScopes.
func KnownAgentScope(scope string) bool {
	if scope == AgentScopePersonalData {
		return true
	}
	_, _, ok := ParseAgentScope(scope)
	return ok
}

// AgentScopeMembers lists the permissions an area scope can admit, sorted:
// the permissions of the scope's area that a token may hold. The personal
// data scope admits none. An unknown scope admits none.
func AgentScopeMembers(scope string) []string {
	area, _, ok := ParseAgentScope(scope)
	if !ok {
		return nil
	}
	var members []string
	for _, row := range registry.rows {
		if row.Area == area && row.Token {
			members = append(members, row.Name)
		}
	}
	return members
}

// AgentScopeCovers answers whether a permission name may be in the
// administration set of an `mcp` credential granted scopes: a registry
// permission that a token may hold, in an area the scopes name (either half).
// Any other name, a seeded-only or legacy one included, is never covered.
func AgentScopeCovers(scopes []string) func(string) bool {
	areas := grantedAreas(scopes, func(ScopeAccess) bool { return true })
	return func(name string) bool {
		row, ok := registry.Lookup(name)
		return ok && row.Token && areas[row.Area]
	}
}

// AgentScopeOpens answers whether scopes open the half of the area the
// permission belongs to. A permission outside the registry, or one a token
// may not hold, is opened by no scope.
func AgentScopeOpens(scopes []string, permission string, access ScopeAccess) bool {
	row, ok := registry.Lookup(permission)
	if !ok || !row.Token {
		return false
	}
	return grantedAreas(scopes, func(a ScopeAccess) bool { return a == access })[row.Area]
}

// AgentScopeAny answers whether scopes hold any scope that a step of the
// access needs when the step names no permission: for a read, any known scope
// (an area scope of either half, or personal data); for a write, an area write
// scope.
func AgentScopeAny(scopes []string, access ScopeAccess) bool {
	for _, scope := range scopes {
		if access == ScopeWrite {
			if _, half, ok := ParseAgentScope(scope); ok && half == ScopeWrite {
				return true
			}
			continue
		}
		if KnownAgentScope(scope) {
			return true
		}
	}
	return false
}

// grantedAreas answers the areas that scopes name with an access the filter
// accepts.
func grantedAreas(scopes []string, accept func(ScopeAccess) bool) map[Area]bool {
	areas := map[Area]bool{}
	for _, scope := range scopes {
		if area, access, ok := ParseAgentScope(scope); ok && accept(access) {
			areas[area] = true
		}
	}
	return areas
}

// AgentScopeHint says, for an area the person reaches only through a legacy
// name, which narrow permission would grant a scope for it.
type AgentScopeHint struct {
	Area Area
	// Legacy is the legacy name the person holds in the area's place.
	Legacy string
	// Narrow lists the permissions of the area, each of which narrows Legacy
	// and may be a scope member: grant one to a role of the person.
	Narrow []string
}

// AgentScopeHints answers one hint per area where the standing set holds no
// permission a scope can admit, yet holds a legacy name that a permission of
// that area narrows. The consent page states it, so the person knows why an
// area is not offered and what would offer it.
func AgentScopeHints(standing []string) []AgentScopeHint {
	var hints []AgentScopeHint
	for _, area := range Areas() {
		if holdsScopeMember(standing, area) {
			continue
		}
		legacy := map[string][]string{}
		// A legacy name is retired (R4.7): no standing set holds one after
		// the removal migration, except a restored backup's. The narrow set
		// that replaced it is the retired table's.
		for _, name := range LegacyNames() {
			if !slices.Contains(standing, name) {
				continue
			}
			for _, narrow := range LegacyReplacement(name) {
				if row, ok := registry.Lookup(narrow); ok && row.Area == area && row.Token {
					legacy[name] = append(legacy[name], narrow)
				}
			}
		}
		names := make([]string, 0, len(legacy))
		for name := range legacy {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			narrow := legacy[name]
			slices.Sort(narrow)
			hints = append(hints, AgentScopeHint{Area: area, Legacy: name, Narrow: narrow})
		}
	}
	return hints
}

// holdsScopeMember reports whether the set holds a permission a scope of area
// can admit.
func holdsScopeMember(set []string, area Area) bool {
	return slices.ContainsFunc(set, func(name string) bool {
		row, ok := registry.Lookup(name)
		return ok && row.Token && row.Area == area
	})
}
