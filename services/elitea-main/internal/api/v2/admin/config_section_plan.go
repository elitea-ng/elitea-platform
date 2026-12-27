package admin

// What the plan tool of the administration MCP endpoint reads of the
// Configuration sections (ADR-0064 decision 3, plan_update_configuration_section).
//
// A plan is made without the request of a person to the route, so the tool asks
// the same functions the route runs: the section's schema, the merge of the
// stored values over the declared defaults, and the checks of a save
// (validateSectionSave). There is no second table of sections and no second
// copy of a rule.

import "net/http"

// SectionField is one declared field of a section.
type SectionField struct {
	Key string
	// Credential: the schema marks the field `format: password`. The route
	// refuses it (rejectCredentialField), and so does a plan.
	Credential bool
	// Unavailable: the field has nothing behind it on this platform.
	Unavailable bool
}

// SectionPlan is a Configuration section as a plan sees it.
type SectionPlan struct {
	ID string
	// Elsewhere: the route answers 501 for the section because a dedicated
	// surface holds it (the identity providers, the e-mail settings, the native
	// clients). ManagedSurface names that surface.
	Elsewhere      bool
	ManagedSurface string
	Fields         []SectionField
}

// PlannedSection is the section id as the Configuration route knows it.
func PlannedSection(id string) (SectionPlan, bool) {
	section, ok := findConfigSection(id)
	if !ok {
		return SectionPlan{}, false
	}
	plan := SectionPlan{ID: section.id}
	if reason, _ := section.raw["unavailable_reason"].(string); reason != "" {
		plan.Elsewhere = true
	}
	plan.ManagedSurface, _ = section.raw["managed_surface"].(string)
	for _, field := range section.fields {
		key, _ := field["key"].(string)
		if key == "" {
			continue
		}
		format, _ := field["format"].(string)
		reason, _ := field["unavailable_reason"].(string)
		plan.Fields = append(plan.Fields, SectionField{Key: key, Credential: format == "password", Unavailable: reason != ""})
	}
	return plan, true
}

// MergedSection is the stored values of a section laid over its declared
// defaults, as the route's read answers them: every declared key is present.
func MergedSection(id string, stored map[string]any) map[string]any {
	section, ok := findConfigSection(id)
	if !ok {
		return nil
	}
	return mergeSectionValues(section, stored)
}

// CheckSectionValues runs the checks the route runs on a save of values into
// the section, against the stored values. It answers the status and the sentence
// of the first refusal, 0 and "" when the save would be accepted.
func CheckSectionValues(id string, values, stored map[string]any) (int, string) {
	section, ok := findConfigSection(id)
	if !ok {
		return http.StatusNotFound, "unknown configuration section"
	}
	return validateSectionSave(section, values, func() (map[string]any, error) { return stored, nil })
}
