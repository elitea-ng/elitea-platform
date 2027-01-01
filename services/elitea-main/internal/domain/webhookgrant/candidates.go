package webhookgrant

import (
	"sort"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
)

// The reasons a tool of a toolkit cannot be named that depend on the targets
// of its toolkit and not on the category. The others are the Verdict values.
const (
	// ReasonTargetListRequired: the toolkit is of a family with targets and has
	// no list of allowed targets.
	ReasonTargetListRequired = "target_list_required"
	// ReasonAnyTargetGoverned: the toolkit has no targets to list, and under
	// credential governance a tool must name them.
	ReasonAnyTargetGoverned = "any_target_not_allowed_governed"
)

// Why a tool stops an unattended run, as the screen names it.
const (
	// StopsPolicy: the approval policy names the category at the tier, or the
	// tool asks at every tier.
	StopsPolicy = "policy"
	// StopsUntrustedInput: the tier asks for this category only after the agent
	// read content from outside.
	StopsUntrustedInput = "untrusted_input"
	// StopsGuardrail: the administrators marked the tool as sensitive.
	StopsGuardrail = "guardrail"
)

// Tool is one tool of a toolkit of the bound version, with what the rules read.
type Tool struct {
	Toolkit  string
	Name     string
	Category toolcategory.Category
	// Sensitive is the tool being marked as sensitive by the administrators.
	Sensitive bool
	// AlwaysAsks is the tool asking a person first whatever the approval policy
	// says (package toolkitaccess). A grant lifts that question, as it lifts one
	// of the policy.
	AlwaysAsks bool
	// HasTargets is the toolkit being of a family that has a list of allowed
	// targets, and Targets is that list (empty when none is set).
	HasTargets bool
	Targets    []string
}

// Candidate is a tool that would stop an unattended run, judged by the same
// rules the create route applies to a named tool.
type Candidate struct {
	Tool
	// StopsBecause is why a run of the webhook would stop at this tool.
	StopsBecause []string
	// CanBeNamed is whether a grant may name the tool now. When it is false,
	// Reason says why.
	CanBeNamed bool
	Reason     string
	// AnyTarget is a tool that can be named but whose toolkit has no list to
	// confirm: the owner confirms that it reaches every target its credential
	// reaches.
	AnyTarget bool
}

// Candidates lists the tools that would stop an unattended run of the webhook
// and judges each one. A tool that would not stop a run is not listed: naming
// it would promise nothing. The order is the order of the input.
func (r Rules) Candidates(tier agentlifecycle.Tier, governed bool, tools []Tool) []Candidate {
	out := make([]Candidate, 0, len(tools))
	for _, tool := range tools {
		var stops []string
		if r.Policy.Requires(tier, tool.Category) || tool.AlwaysAsks {
			stops = append(stops, StopsPolicy)
		} else if r.UntrustedReadThenAct != nil && r.UntrustedReadThenAct(tier) && actCategory(tool.Category) {
			stops = append(stops, StopsUntrustedInput)
		}
		if tool.Sensitive {
			stops = append(stops, StopsGuardrail)
		}
		if len(stops) == 0 {
			continue
		}
		candidate := Candidate{Tool: tool, StopsBecause: stops}
		switch verdict := r.JudgeTool(tier, tool.Category, tool.Sensitive); {
		case verdict != Holds:
			candidate.Reason = string(verdict)
		case tool.HasTargets && len(tool.Targets) == 0:
			candidate.Reason = ReasonTargetListRequired
		case !tool.HasTargets && governed:
			candidate.Reason = ReasonAnyTargetGoverned
		default:
			candidate.CanBeNamed = true
			candidate.AnyTarget = !tool.HasTargets
		}
		out = append(out, candidate)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CanBeNamed && !out[j].CanBeNamed })
	return out
}
