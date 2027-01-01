package agentexecution

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
)

const (
	// CapabilityListTokens is the most the list in the prompt may take,
	// estimated as bytes / 4 and capabilityIDTokens for each id. There is no
	// limit on the number of entries.
	CapabilityListTokens = 1200
	// CapabilityListBytes is the same limit in bytes, which the worker checks.
	CapabilityListBytes = CapabilityListTokens * 4
	// capabilityIDTokens is what a GUID costs in a prompt. Its 36 characters
	// are hardly ever whole words, so bytes / 4 would count 9: a list of names
	// alone was then two thirds dearer than its estimate.
	capabilityIDTokens = 22
	// capabilityIDExtraBytes is what the estimate adds to the bytes of an id.
	capabilityIDExtraBytes = capabilityIDTokens*4 - 36
	// capabilityLineRunes is the longest line beside a name.
	capabilityLineRunes = 120
)

// capabilityListKinds is the order and the heading of each kind.
var capabilityListKinds = []struct{ kind, plural, heading string }{
	{"agent", "agents", "agents (id, name)"},
	{"pipeline", "pipelines", "pipelines (id, name)"},
	{"toolkit", "toolkits", "toolkits (id, type and name)"},
	{"skill", "skills", "skills (name, for load_skill)"},
}

// governedOrchestratorConfig is the Orchestrator's config in the modes after
// legacy (ADR-0080): the list in the prompt replaces the index. It is nil, so
// that the turn is a plain model chat with no added token, when the actor sees
// no agent, no pipeline and, in the mode that finds them, no toolkit. Skills
// alone do not need the Orchestrator: every model chat has the skill tools.
func governedOrchestratorConfig(entries []CapabilityEntry, mode chatdiscovery.Mode, limits chatdiscovery.Limits) *runtimev1.OrchestratorConfigV1 {
	listed := make([]CapabilityEntry, 0, len(entries))
	findable := 0
	for _, entry := range entries {
		if !entry.ID.Valid() || strings.TrimSpace(entry.Name) == "" || !validCapabilityKind(entry.Kind) ||
			entry.Kind == "toolkit" && !mode.Toolkits() {
			continue
		}
		if entry.Kind != "skill" {
			findable++
		}
		listed = append(listed, entry)
	}
	if findable == 0 {
		return nil
	}
	list := RenderCapabilityList(listed)
	list.Limits = discoveryLimitsProto(limits)
	list.Toolkits = mode.Toolkits()
	return &runtimev1.OrchestratorConfigV1{
		Enabled: true,
		// The worker reads the list instead. Main reads the flag to bound the
		// run's toolkits (workerdelegation.SeedsFromInput).
		SearchOnlyMode:     true,
		TotalCapabilities:  uint32(len(listed)),
		MaxDelegationDepth: uint32(max(applicationcomposition.MaxAgentTiers, 1)),
		CapabilityList:     list,
	}
}

// RenderCapabilityList renders the biggest form that fits
// CapabilityListTokens: names with a short line, names only, or the number per
// kind. An agent or a pipeline with a weak description is in neither of the first
// two, which then say how many are left out, and is counted in the third.
func RenderCapabilityList(entries []CapabilityEntry) *runtimev1.CapabilityListV1 {
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b CapabilityEntry) int {
		// The id only makes the order of two items of one name stable.
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name), a.ID.Compare(b.ID))
	})
	unlisted := 0
	for _, entry := range sorted {
		if leftToSearch(entry) {
			unlisted++
		}
	}
	for _, form := range []runtimev1.CapabilityListFormV1{
		runtimev1.CapabilityListFormV1_CAPABILITY_LIST_FORM_V1_LINES,
		runtimev1.CapabilityListFormV1_CAPABILITY_LIST_FORM_V1_NAMES,
	} {
		if text, fits := renderNamedCapabilities(sorted, unlisted, form == runtimev1.CapabilityListFormV1_CAPABILITY_LIST_FORM_V1_LINES); fits {
			return &runtimev1.CapabilityListV1{Form: form, Text: text, Complete: unlisted == 0, Items: listedVersions(sorted)}
		}
	}
	return &runtimev1.CapabilityListV1{
		Form: runtimev1.CapabilityListFormV1_CAPABILITY_LIST_FORM_V1_COUNTS,
		Text: renderCapabilityCounts(sorted),
	}
}

// listedVersions is the version behind each agent and pipeline that a list with
// names shows.
func listedVersions(sorted []CapabilityEntry) []*runtimev1.ListedCapabilityV1 {
	var items []*runtimev1.ListedCapabilityV1
	for _, entry := range sorted {
		if (entry.Kind == "agent" || entry.Kind == "pipeline") && entry.VersionID.Valid() && !leftToSearch(entry) {
			items = append(items, &runtimev1.ListedCapabilityV1{Id: entry.ID.String(), VersionId: entry.VersionID.String()})
		}
	}
	return items
}

// leftToSearch is true for an item that the list leaves out because its
// description does not say what it does. A skill is always listed, because the
// search does not find skills, and so is a toolkit, which has a line made of its
// tools.
func leftToSearch(entry CapabilityEntry) bool {
	return (entry.Kind == "agent" || entry.Kind == "pipeline") && chatdiscovery.WeakDescription(entry.Name, entry.Summary)
}

// renderNamedCapabilities is the list with names, and whether it fits
// CapabilityListTokens.
func renderNamedCapabilities(sorted []CapabilityEntry, unlisted int, lines bool) (string, bool) {
	var out strings.Builder
	left := CapabilityListBytes // less what the ids cost beyond their bytes
	fmt.Fprintf(&out, "<capability_index total=\"%d\">\n", len(sorted))
	for _, group := range capabilityListKinds {
		first := true
		for _, entry := range sorted {
			if entry.Kind != group.kind || leftToSearch(entry) {
				continue
			}
			if first {
				out.WriteString(group.heading + ":\n")
				first = false
			}
			if entry.Kind != "skill" {
				out.WriteString(entry.ID.String() + " ")
				left -= capabilityIDExtraBytes
			}
			if entry.Kind == "toolkit" {
				out.WriteString(escapeCapabilityText(toolkitEntryKind(entry)) + " ")
			}
			out.WriteString(escapeCapabilityText(oneLine(entry.Name)))
			if entry.Trust == "untrusted" {
				out.WriteString(" (from another project)")
			}
			if lines && (entry.Kind != "toolkit" || entry.Summary != "") {
				out.WriteString(": " + escapeCapabilityText(truncateUTF8Runes(oneLine(entry.Summary), capabilityLineRunes)))
			}
			out.WriteByte('\n')
			if out.Len() > left {
				return "", false
			}
		}
	}
	if unlisted > 0 {
		fmt.Fprintf(&out, "Not listed: %d more agents or pipelines. Find them with search_capabilities.\n", unlisted)
	}
	out.WriteString("</capability_index>")
	return out.String(), out.Len() <= left
}

func renderCapabilityCounts(sorted []CapabilityEntry) string {
	var out strings.Builder
	fmt.Fprintf(&out, "<capability_index total=\"%d\">\nToo many to list by name.\n", len(sorted))
	var toolkitTypes []string
	for _, group := range capabilityListKinds {
		count := 0
		for _, entry := range sorted {
			if entry.Kind != group.kind {
				continue
			}
			count++
			if entry.Kind == "toolkit" && len(entry.Tags) > 0 {
				toolkitTypes = append(toolkitTypes, escapeCapabilityText(oneLine(entry.Tags[0])))
			}
		}
		if count > 0 {
			fmt.Fprintf(&out, "%s: %d\n", group.plural, count)
		}
	}
	end := "Find agents and pipelines with search_capabilities.\n</capability_index>"
	if len(toolkitTypes) > 0 {
		end = "Find agents, pipelines and toolkits with search_capabilities.\n</capability_index>"
	}
	slices.Sort(toolkitTypes)
	for i, toolkitType := range slices.Compact(toolkitTypes) {
		separator := ", "
		if i == 0 {
			separator = "toolkit types: "
		}
		if out.Len()+len(separator)+len(toolkitType)+1+len(end) > CapabilityListBytes {
			break
		}
		out.WriteString(separator + toolkitType)
	}
	if len(toolkitTypes) > 0 {
		out.WriteByte('\n')
	}
	out.WriteString(end)
	return out.String()
}
