// Package projectskills holds the agent version setting "Use project skills"
// (ADR-0050 amendment 3, decision 3; issue 3642).
//
// With it on, an agent chat turn may get the skill catalogue: the project
// skills the person the turn runs for can read, which the model lists with
// list_skills and loads with load_skill. The conversation setting "Let the
// model use project skills" must be on too.
//
// The value is the version meta key use_project_skills. A version without the
// key has it off: every version saved before the amendment, and every draft
// made from one, because a new draft copies its source's meta. Only a new
// agent's first draft is given the key, set to true. A republish, a promotion
// and the demotion publish path copy meta from the source and never add the
// key, so they never turn it on. It is part of the version's meta, so the
// version revision (ADR-0040) shows it.
package projectskills

import "errors"

// MetaKey is the version meta key of "Use project skills".
const MetaKey = "use_project_skills"

// ErrNotBoolean refuses a meta.use_project_skills that is not true or false.
var ErrNotBoolean = errors.New("meta.use_project_skills must be true or false")

// Enabled reads the setting from a version meta: true only when the key holds
// true.
func Enabled(meta map[string]any) bool {
	on, _ := meta[MetaKey].(bool)
	return on
}

// Check refuses a meta whose use_project_skills is present and not a boolean.
func Check(meta map[string]any) error {
	raw, present := meta[MetaKey]
	if !present {
		return nil
	}
	if _, ok := raw.(bool); !ok {
		return ErrNotBoolean
	}
	return nil
}

// DefaultNew sets the setting on for a new agent's first draft, unless the
// body stated it.
func DefaultNew(meta map[string]any) {
	if meta == nil {
		return
	}
	if _, stated := meta[MetaKey]; !stated {
		meta[MetaKey] = true
	}
}
