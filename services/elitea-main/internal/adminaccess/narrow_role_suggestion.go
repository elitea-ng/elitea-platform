package adminaccess

// Which narrow role would cover an administrator's recent actions (ADR-0059
// decision 4, "What is not automatic"; story R3.16, issue 2620).
//
// Moving a person from `admin` to a narrow role is a decision of the
// deployment. The Access page helps with it: from the person's admin audit
// rows, it shows the smallest set of built-in narrow roles that holds every
// permission those actions needed. Nothing assigns a role from the answer.
//
// This file is the pure half: it resolves each recorded (method, route,
// action) to an entry of the action table, and finds the cover. The audit read
// is internal/api/v2/adminaccess (suggestion.go).
//
// The rules:
//
//   - A row resolves to the permission of its action-table entry. On a route
//     that multiplexes actions, the row's recorded action picks the entry.
//     When it does not, and the entries need different permissions, the row
//     is outside every narrow role when no narrow role holds any of them, and
//     unknown otherwise.
//   - A row that resolves to no entry is UNKNOWN. It is counted and listed,
//     never dropped.
//   - The narrow roles are the built-in roles with a declared set, other than
//     super_admin and admin, in console order.
//   - The cover is the smallest set of narrow roles whose sets hold every
//     resolved permission; among covers of one size, the first in console
//     order. A permission that no narrow role holds makes the answer
//     "not covered", with the actions that need it.

import (
	"slices"
	"strings"
)

// The states of a narrow role suggestion.
const (
	// SuggestionCovered: the roles of the answer hold every permission that
	// the resolved actions needed.
	SuggestionCovered = "covered"
	// SuggestionNotCovered: at least one resolved action needs a permission
	// that no narrow role holds.
	SuggestionNotCovered = "not_covered"
	// SuggestionNoActions: the person has no administrative action in the
	// period.
	SuggestionNoActions = "no_actions"
	// SuggestionUnresolved: the person has actions, and none of them resolves
	// to an entry of the action table.
	SuggestionUnresolved = "unresolved"
)

// RecordedAction is one (method, route, action) of the audit trail, with the
// number of rows that recorded it.
type RecordedAction struct {
	Method string
	// Route is the matched route pattern the row recorded.
	Route string
	// Action is the row's action label: "METHOD route", or the action a
	// handler annotated.
	Action string
	Count  int
}

// SuggestedAction is one recorded action of an answer, with the permissions
// it may have needed: one for an action the table resolves, each candidate
// for a multiplexed route whose recorded action does not pick an entry, none
// for an unknown action.
type SuggestedAction struct {
	Method      string
	Route       string
	Action      string
	Permissions []string
	Count       int
}

// NarrowRoleSuggestion is the answer for one person.
type NarrowRoleSuggestion struct {
	State string
	// Roles is the cover, in console order. Empty unless State is covered.
	Roles []BuiltInRole
	// Permissions are the permissions the resolved actions needed, sorted.
	Permissions []string
	// Outside are the resolved actions whose permission no narrow role holds.
	Outside []SuggestedAction
	// Unknown are the actions that resolve to no entry of the action table.
	Unknown []SuggestedAction
	// Actions is the number of rows the answer is based on.
	Actions int
}

// NarrowRoles answers the built-in roles a suggestion may name: those with a
// declared set, other than super_admin and admin, in console order.
func NarrowRoles() []BuiltInRole {
	var roles []BuiltInRole
	for _, role := range builtInRoles {
		if role.Name == RoleSuperAdmin || role.Name == RoleAdmin || !role.DeclaresSet() {
			continue
		}
		roles = append(roles, role)
	}
	return roles
}

// ResolveRecordedAction answers the permissions a recorded action may have
// needed, by the action table: one when the table resolves it, each distinct
// candidate when it is a multiplexed route whose recorded action picks no
// entry, and none when the route has no entry.
func ResolveRecordedAction(method, route, action string) []string {
	// A row written before the console had its name records the route it had
	// then. The audit is read for 90 days, so such a row names a route that no
	// longer exists; it resolves as the route it became (recorded_routes.go).
	route = CurrentRecordedRoute(route)
	entries := ActionTable().Route(strings.ToUpper(method), route)
	if action != "" {
		for _, entry := range entries {
			if entry.Name != "" && (entry.Name == action || entry.Selector.Value == action) {
				return []string{entry.Permission}
			}
		}
	}
	var permissions []string
	for _, entry := range entries {
		if entry.OwnRecord {
			continue // no role grants it: every administrator may do it
		}
		permissions = append(permissions, entry.Permission)
	}
	slices.Sort(permissions)
	return slices.Compact(permissions)
}

// SuggestNarrowRoles answers the narrow role suggestion for the recorded
// actions of one person.
func SuggestNarrowRoles(recorded []RecordedAction) NarrowRoleSuggestion {
	suggestion := NarrowRoleSuggestion{
		Roles: []BuiltInRole{}, Permissions: []string{},
		Outside: []SuggestedAction{}, Unknown: []SuggestedAction{},
	}
	narrow := NarrowRoles()
	held := map[string]bool{}
	for _, role := range narrow {
		for _, permission := range role.Set() {
			held[permission] = true
		}
	}
	needed := map[string]bool{}
	for _, row := range recorded {
		if row.Count <= 0 {
			continue
		}
		suggestion.Actions += row.Count
		item := SuggestedAction{
			Method: row.Method, Route: row.Route, Action: row.Action, Count: row.Count,
			Permissions: ResolveRecordedAction(row.Method, row.Route, row.Action),
		}
		switch {
		case len(item.Permissions) == 1:
			needed[item.Permissions[0]] = true
			if !held[item.Permissions[0]] {
				suggestion.Outside = append(suggestion.Outside, item)
			}
		case len(item.Permissions) > 1 && !slices.ContainsFunc(item.Permissions, func(p string) bool { return held[p] }):
			// Whichever entry it was, no narrow role holds its permission.
			suggestion.Outside = append(suggestion.Outside, item)
		default:
			// No entry, or entries of which some narrow role holds one: which
			// permission it needed is not known.
			if item.Permissions == nil {
				item.Permissions = []string{}
			}
			suggestion.Unknown = append(suggestion.Unknown, item)
		}
	}
	for permission := range needed {
		suggestion.Permissions = append(suggestion.Permissions, permission)
	}
	slices.Sort(suggestion.Permissions)
	sortSuggested(suggestion.Unknown)

	switch {
	case suggestion.Actions == 0:
		suggestion.State = SuggestionNoActions
		return suggestion
	case len(suggestion.Outside) == 0 && len(needed) == 0:
		suggestion.State = SuggestionUnresolved
		return suggestion
	}
	if len(suggestion.Outside) > 0 {
		sortSuggested(suggestion.Outside)
		suggestion.State = SuggestionNotCovered
		return suggestion
	}
	suggestion.State = SuggestionCovered
	suggestion.Roles = smallestCover(narrow, suggestion.Permissions)
	return suggestion
}

// smallestCover answers the smallest set of roles whose sets hold every
// permission of needed, the first in console order among sets of one size.
// The caller has checked that all of roles together hold needed.
func smallestCover(roles []BuiltInRole, needed []string) []BuiltInRole {
	sets := make([]map[string]bool, len(roles))
	for i, role := range roles {
		sets[i] = map[string]bool{}
		for _, permission := range role.Set() {
			sets[i][permission] = true
		}
	}
	covers := func(mask int) bool {
		for _, permission := range needed {
			found := false
			for i := range roles {
				if mask&(1<<i) != 0 && sets[i][permission] {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	}
	all := 1 << len(roles)
	for size := 1; size <= len(roles); size++ {
		for mask := 1; mask < all; mask++ {
			if bitCount(mask) != size || !covers(mask) {
				continue
			}
			var cover []BuiltInRole
			for i, role := range roles {
				if mask&(1<<i) != 0 {
					cover = append(cover, role)
				}
			}
			return cover
		}
	}
	return []BuiltInRole{}
}

func bitCount(mask int) int {
	count := 0
	for ; mask != 0; mask &= mask - 1 {
		count++
	}
	return count
}

// sortSuggested orders actions by count, then method, route and action.
func sortSuggested(items []SuggestedAction) {
	slices.SortFunc(items, func(a, b SuggestedAction) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		if c := strings.Compare(a.Method, b.Method); c != 0 {
			return c
		}
		if c := strings.Compare(a.Route, b.Route); c != 0 {
			return c
		}
		return strings.Compare(a.Action, b.Action)
	})
}
