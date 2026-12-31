package agentexecution

import (
	"encoding/json"
	"slices"
)

const (
	// GovernedDescribeBytes is the most one description answers in the modes
	// after legacy.
	GovernedDescribeBytes = 6 * 1024

	governedDescriptionRunes = 1500
	governedNameRunes        = 80
)

// governedSpec is all that describe_capability answers in the modes after
// legacy: what a pick and the task text need. Instructions, settings and the
// titles of credentials are not in it.
type governedSpec struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Inputs      []string `json:"inputs,omitempty"`
	Toolkits    []string `json:"toolkits,omitempty"`
	ToolGroups  []string `json:"tool_groups,omitempty"`
	// NodeTypes of a pipeline: one with `parallel` or `map` cannot run here.
	NodeTypes []string `json:"node_types,omitempty"`
}

// governedCapabilitySpec keeps the fields of governedSpec from a description
// and bounds the answer; the second result says whether something was cut. A
// spec it cannot read answers an empty one, never the text itself.
func governedCapabilitySpec(raw []byte) ([]byte, bool) {
	var full struct {
		Name        string                        `json:"name"`
		Description string                        `json:"description"`
		Variables   []struct{ Name string }       `json:"variables"`
		StateInputs []string                      `json:"state_inputs"`
		Toolkits    []struct{ Name, Type string } `json:"attached_toolkits"`
		Nodes       []struct{ Type string }       `json:"node_summary"`
	}
	if json.Unmarshal(raw, &full) != nil {
		return []byte(`{}`), true
	}
	spec := governedSpec{
		Name:        truncateUTF8Runes(oneLine(full.Name), governedNameRunes),
		Description: truncateUTF8Runes(full.Description, governedDescriptionRunes),
	}
	cut := spec.Description != full.Description
	add := func(list *[]string, value string) {
		if value = truncateUTF8Runes(oneLine(value), governedNameRunes); value != "" && !slices.Contains(*list, value) {
			*list = append(*list, value)
		}
	}
	for _, variable := range full.Variables {
		add(&spec.Inputs, variable.Name)
	}
	slices.Sort(full.StateInputs) // they come from a map
	for _, input := range full.StateInputs {
		add(&spec.Inputs, input)
	}
	for _, toolkit := range full.Toolkits {
		add(&spec.Toolkits, toolkit.Name)
		add(&spec.ToolGroups, toolkit.Type)
	}
	for _, node := range full.Nodes {
		add(&spec.NodeTypes, node.Type)
	}
	for {
		out, err := json.Marshal(spec)
		if err != nil {
			return []byte(`{}`), true
		}
		if len(out) <= GovernedDescribeBytes {
			return out, cut
		}
		cut = true
		longest := &spec.Inputs
		for _, list := range []*[]string{&spec.Toolkits, &spec.ToolGroups, &spec.NodeTypes} {
			if len(*list) > len(*longest) {
				longest = list
			}
		}
		if len(*longest) == 0 {
			// Only the description is left; characters that JSON escapes can
			// take six bytes each.
			spec.Description = truncateUTF8Runes(spec.Description, GovernedDescribeBytes/12)
			if out, err = json.Marshal(spec); err != nil || len(out) > GovernedDescribeBytes {
				return []byte(`{}`), true
			}
			return out, true
		}
		*longest = (*longest)[:len(*longest)/2]
	}
}
