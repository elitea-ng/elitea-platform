package projectbackup

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// RestoredSuffix is added to a name that is taken in the target. Nothing is
// replaced and nothing is merged.
const RestoredSuffix = " (restored)"

const maxNameRunes = 120

// The type keys of names that can clash. A folder clashes only with a folder of
// the same kind of object.
const (
	TypeApplication  = "application"
	TypeSkill        = "skill"
	TypeToolkit      = "toolkit"
	TypeDimension    = "dimension"
	TypeSuite        = "suite"
	TypeFolderPrefix = "folder:"
)

// PlanRenames gives a new name to every object whose name is taken in the
// target, or taken by an earlier object of the same file, and writes the new
// name into the definitions. taken is by type, in lower case; it is changed.
// The plan counts the objects by type, and the clashes are listed up to
// MaxClashesListed.
func PlanRenames(defs *Definitions, taken map[string]map[string]bool) ([]Clash, []ObjectPlan) {
	if taken == nil {
		taken = map[string]map[string]bool{}
	}
	var clashes []Clash
	counts := map[string]*ObjectPlan{}
	order := []string{}
	count := func(kind string, renamed bool) {
		plan, ok := counts[kind]
		if !ok {
			plan = &ObjectPlan{Type: kind}
			counts[kind] = plan
			order = append(order, kind)
		}
		plan.Create++
		if renamed {
			plan.Rename++
		}
	}
	rename := func(typeKey, countKey string, entry map[string]any) {
		name, _ := entry["name"].(string)
		if name == "" {
			count(countKey, false)
			return
		}
		set := taken[typeKey]
		if set == nil {
			set = map[string]bool{}
			taken[typeKey] = set
		}
		final := name
		renamed := false
		if set[strings.ToLower(name)] {
			renamed = true
			final = freeName(name, set)
			entry["name"] = final
			if len(clashes) < MaxClashesListed {
				clashes = append(clashes, Clash{Type: countKey, Name: name, NewName: final})
			}
		}
		set[strings.ToLower(final)] = true
		count(countKey, renamed)
	}
	for _, entry := range defs.Applications {
		kind := "agent"
		if text, _ := entry["type"].(string); text == "pipeline" {
			kind = "pipeline"
		}
		rename(TypeApplication, kind, entry)
	}
	for _, entry := range defs.Toolkits {
		rename(TypeToolkit, "toolkit", entry)
	}
	for _, entry := range defs.Skills {
		rename(TypeSkill, "skill", entry)
	}
	for _, entry := range defs.Dimensions {
		rename(TypeDimension, "dimension", entry)
	}
	for _, entry := range defs.Suites {
		rename(TypeSuite, "suite", entry)
	}
	for _, entry := range defs.Folders {
		kind, _ := entry["kind"].(string)
		rename(TypeFolderPrefix+kind, "folder", entry)
	}
	for range defs.Schedules {
		count("schedule", false)
	}
	for range defs.Webhooks {
		count("webhook", false)
	}
	for range defs.Heartbeats {
		count("heartbeat", false)
	}
	plans := make([]ObjectPlan, 0, len(order))
	for _, kind := range order {
		plans = append(plans, *counts[kind])
	}
	return clashes, plans
}

func freeName(name string, taken map[string]bool) string {
	base := name
	if utf8.RuneCountInString(base) > maxNameRunes {
		base = string([]rune(base)[:maxNameRunes])
	}
	candidate := base + RestoredSuffix
	for number := 2; taken[strings.ToLower(candidate)] && number < 10000; number++ {
		candidate = fmt.Sprintf("%s (restored %d)", base, number)
	}
	return candidate
}
