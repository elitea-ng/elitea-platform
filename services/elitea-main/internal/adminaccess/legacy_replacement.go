package adminaccess

import (
	"slices"
)

// LegacyReplacement is the full narrow set that replaces the legacy name
// legacy in a custom role (ADR-0059 decision 2, "Until then"; stories R4.5
// and R4.7, issues 2551 and 2553): every registered permission that narrows
// it. A gate that names the narrow name opens to the role as it did through
// the legacy name. A site that still names only the legacy name (R4.7 removes
// these) does not: the replacement says "check the role", never "nothing is
// lost".
//
// A seeded_only name is never in the set: only a migration grants one, and a
// custom role never receives it. A legacy name is never in the set either.
// No such row narrows a legacy name today
// (TestNoUngrantableRowNarrowsALegacyName), so the set is the whole
// narrowing relation.
// The answer is sorted, and nil for a name that is not a legacy name.
//
// The early replacement of R4.5 and the migration of R4.7 use this one
// function, so the two cannot propose different sets.
func LegacyReplacement(legacy string) []string {
	if !IsLegacy(legacy) {
		return nil
	}
	var names []string
	for _, row := range registry.rows {
		if row.Legacy || row.Grantable != GrantableAny {
			continue
		}
		if slices.Contains(row.Narrows, legacy) {
			names = append(names, row.Name)
		}
	}
	slices.Sort(names)
	return names
}

// LegacyReplacementPlan is the replacement of the legacy names one role
// holds: the names it removes and the narrow names it adds.
type LegacyReplacementPlan struct {
	// Remove are the legacy names the role holds, sorted.
	Remove []string
	// Proposed is the union of LegacyReplacement over Remove, sorted.
	Proposed []string
	// Add is Proposed without the names the role already holds, sorted.
	Add []string
}

// PlanLegacyReplacement is the replacement for a role that holds held.
// Remove is empty when the role holds no legacy name.
func PlanLegacyReplacement(held []string) LegacyReplacementPlan {
	plan := LegacyReplacementPlan{Remove: []string{}, Proposed: []string{}, Add: []string{}}
	holds := make(map[string]bool, len(held))
	for _, name := range held {
		holds[name] = true
	}
	for _, name := range LegacyNames() {
		if !holds[name] {
			continue
		}
		plan.Remove = append(plan.Remove, name)
		for _, narrow := range LegacyReplacement(name) {
			if !slices.Contains(plan.Proposed, narrow) {
				plan.Proposed = append(plan.Proposed, narrow)
			}
		}
	}
	slices.Sort(plan.Proposed)
	for _, name := range plan.Proposed {
		if !holds[name] {
			plan.Add = append(plan.Add, name)
		}
	}
	return plan
}
