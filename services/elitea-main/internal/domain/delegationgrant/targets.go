package delegationgrant

import (
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkittargets"
)

// The allowed targets of a toolkit (ADR-0044 amendment 2) are part of what a
// grant lists. An empty list is no restriction: "any target the credential
// reaches". It is not written into the canonical form, so a set whose
// toolkits have no list has the bytes and the digest it had before the list
// existed.

// MaxTargets is the bound on one toolkit's list, the one the settings
// validation applies.
const MaxTargets = toolkittargets.MaxTargets

// targetCovered reports whether any entry of list covers entry.
func targetCovered(list []string, entry string) bool {
	for _, candidate := range list {
		if strings.EqualFold(candidate, entry) || toolkittargets.Covers(candidate, entry) {
			return true
		}
	}
	return false
}

// intersectTargets is the targets both lists allow. An empty list allows
// every target, so the other list is the result. Where both name entries, an
// entry stays when the other list covers it, so `acme/*` against
// `acme/widgets` leaves `acme/widgets`.
func intersectTargets(a, b []string) []string {
	switch {
	case len(a) == 0:
		return sortedUnique(b)
	case len(b) == 0:
		return sortedUnique(a)
	}
	var out []string
	for _, entry := range a {
		if targetCovered(b, entry) {
			out = append(out, entry)
		}
	}
	for _, entry := range b {
		if targetCovered(a, entry) {
			out = append(out, entry)
		}
	}
	return sortedUnique(out)
}

// unionTargets is the targets either list allows: any, when either is empty.
func unionTargets(a, b []string) []string {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	return sortedUnique(append(append([]string(nil), a...), b...))
}

// restrictedToNothing reports an intersection of two lists that left no
// target although at least one list named some: the toolkit may reach none of
// them and is removed, never widened to "any".
func restrictedToNothing(result, a, b []string) bool {
	return len(result) == 0 && (len(a) > 0 || len(b) > 0)
}

// cutTargets records the targets the cut removed from wanted: each entry that
// is not left, or one `*` for a toolkit that allowed every target and is now
// cut to some.
func cutTargets(wanted, kept []string, label string) []Item {
	item := func(name string) Item { return Item{Kind: ItemTarget, Name: name, Toolkit: label} }
	if len(wanted) == 0 {
		if len(kept) > 0 {
			return []Item{item("*")}
		}
		return nil
	}
	var out []Item
	for _, entry := range wanted {
		if !targetCovered(kept, entry) {
			out = append(out, item(entry))
		}
	}
	return out
}

// missingTargets lists what current allows that approved does not: nothing
// when approved allows every target; one `*` when current allows every target
// and approved only some; else each entry of current no approved entry covers.
func missingTargets(current, approved ToolkitGrant) []Item {
	if len(approved.Targets) == 0 {
		return nil
	}
	if len(current.Targets) == 0 {
		return []Item{{Kind: ItemTarget, Name: "*", Toolkit: current.Key}}
	}
	var missing []Item
	for _, entry := range current.Targets {
		if !targetCovered(approved.Targets, entry) {
			missing = append(missing, Item{Kind: ItemTarget, Name: entry, Toolkit: current.Key})
		}
	}
	return missing
}

// targetsOf reads the list of a toolkit's settings, as the worker reads it.
// The second result is false for a list the family cannot read, or one past
// the bound: the worker does not build such a toolkit, and an empty list would
// read as "any target", so the toolkit is left out of the set.
func targetsOf(toolkitType string, settings map[string]any) ([]string, bool) {
	list, err := toolkittargets.Parse(toolkitType, settings)
	if err != nil || len(list) > MaxTargets {
		return nil, false
	}
	return list, true
}
