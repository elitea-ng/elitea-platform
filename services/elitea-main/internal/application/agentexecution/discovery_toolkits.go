package agentexecution

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcatalogue"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryoff"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
)

// FindableToolkit is what Auto-discovery knows about a toolkit (ADR-0080). It
// has no field for a setting, an address, a credential or a secret, so none of
// them can reach the model.
type FindableToolkit struct {
	Name        string
	Type        string
	Description string
	// MCP: the description and the tools of an MCP toolkit come from a server,
	// so the model gets its name and its type only.
	MCP bool
	// AllTools: nothing is selected, so the toolkit offers every tool it has.
	AllTools bool
	// Tools are the saved selected tools without the blocked ones.
	Tools []string
}

// Line is the line beside the name: the description, when it says what the
// toolkit is for, else what its tools do.
func (t FindableToolkit) Line() string {
	switch {
	case t.MCP:
		return ""
	case !chatdiscovery.WeakDescription(t.Name, t.Description):
		return truncateUTF8Runes(oneLine(t.Description), capabilityLineRunes)
	case t.AllTools:
		return "all tools of its type"
	}
	readOnly, _ := t.toolGroups()
	noun := "tools"
	if len(t.Tools) == 1 {
		noun = "tool"
	}
	return fmt.Sprintf("%d %s, %d only read", len(t.Tools), noun, len(readOnly))
}

// toolGroups are the tools that only read, and the ones that change something.
// A tool with no declared category counts as one that changes something.
func (t FindableToolkit) toolGroups() (readOnly, changing []string) {
	for _, tool := range t.Tools {
		if toolcategory.Of(t.Type, tool) == toolcategory.Read {
			readOnly = append(readOnly, tool)
		} else {
			changing = append(changing, tool)
		}
	}
	return readOnly, changing
}

// toolkitKind names the type as a person reads it, such as "Jira toolkit".
func toolkitKind(toolkitType string) string {
	if discoveryoff.IsMCPToolkit(toolkitType, nil) {
		return "MCP toolkit"
	}
	return toolkitcatalogue.Lookup(toolkitType).Label + " toolkit"
}

// toolkitEntryKind is toolkitKind for a list entry, whose tag is the type.
func toolkitEntryKind(entry CapabilityEntry) string {
	if len(entry.Tags) == 0 {
		return "toolkit"
	}
	return toolkitKind(entry.Tags[0])
}

// toolkitSpec is the description of a toolkit as the model reads it.
type toolkitSpec struct {
	Name        string             `json:"name"`
	Description string             `json:"description,omitempty"`
	ToolkitType string             `json:"toolkit_type"`
	ToolGroups  []toolkitToolGroup `json:"tool_groups,omitempty"`
}

type toolkitToolGroup struct {
	Group string   `json:"group"`
	Count int      `json:"count"`
	Tools []string `json:"tools"`
}

// Spec is the description, at most GovernedDescribeBytes: the longest group
// loses tool names first and keeps its count. cut says that something is
// missing.
func (t FindableToolkit) Spec() (raw []byte, cut bool) {
	spec := toolkitSpec{Name: truncateUTF8Runes(oneLine(t.Name), governedNameRunes), ToolkitType: t.Type}
	if !t.MCP {
		spec.Description = truncateUTF8Runes(t.Description, governedDescriptionRunes)
		cut = spec.Description != t.Description
		readOnly, changing := t.toolGroups()
		for _, group := range []toolkitToolGroup{{Group: "only read", Tools: readOnly}, {Group: "change something", Tools: changing}} {
			if group.Count = len(group.Tools); group.Count > 0 {
				spec.ToolGroups = append(spec.ToolGroups, group)
			}
		}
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
		longest := slices.MaxFunc(append([]toolkitToolGroup{{}}, spec.ToolGroups...), func(a, b toolkitToolGroup) int {
			return len(a.Tools) - len(b.Tools)
		})
		if len(longest.Tools) == 0 {
			spec.Description = truncateUTF8Runes(spec.Description, len([]rune(spec.Description))/2)
			continue
		}
		for i := range spec.ToolGroups {
			if spec.ToolGroups[i].Group == longest.Group {
				spec.ToolGroups[i].Tools = longest.Tools[:len(longest.Tools)/2]
			}
		}
	}
}
