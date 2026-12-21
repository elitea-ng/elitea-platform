package adminaccess

import (
	"slices"
)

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
