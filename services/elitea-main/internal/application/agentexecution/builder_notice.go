package agentexecution

import (
	"encoding/json"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
)

// Chat-level notice for a conversation that has no builder module (#3745).
//
// The builder tools are attached only when the module is selected under
// `+ -> Modules` (freezeCurrentInternalMCP; the worker binds the skills tool
// the same way). With the module off a model that was asked to "create an
// agent" has no tool to call, and some answer as if it had. This line tells it
// what it cannot do in this conversation and which switch changes that (#4107:
// without the switch's name the model wrote the whole definition as text). It
// is guidance to the model, not an enforcement: the enforcement is that the
// tool is absent.
const (
	builderNoDefinition = "Do not write the definition unless the person asks for the text, and never report it as created."
	builderTurnOn       = "Say so in one or two sentences and ask the person to turn on \"Agent & Pipeline Builder\" " +
		"under + > Modules of the message box and to send the request again. " + builderNoDefinition

	builderOffNotice = "You cannot create or change agents, pipelines or skills in this chat, " +
		"because the module \"Agent & Pipeline Builder\" is off. If the person asks for that: " + builderTurnOn
	builderSkillsOnlyNotice = "You can create or change skills in this chat but not agents or pipelines, " +
		"because the module \"Agent & Pipeline Builder\" is off. If the person asks for an agent or a pipeline: " + builderTurnOn
	// The module is on, but its tools are not attached: a policy of the
	// project or the platform took them away, and the switch changes nothing.
	builderBlockedNotice = "You cannot create or change agents, pipelines or skills in this chat: " +
		"the module \"Agent & Pipeline Builder\" is on, but it is not available to this chat. If the person asks for that: " +
		"say so in one or two sentences and tell them to ask a project administrator. " + builderNoDefinition
)

// builderNoticeFor returns the line to append to the chat instructions, or ""
// when the unified builder is attached. `frozenTools` is the frozen tool list
// (what is ACTUALLY attached: a selected builder that a guardrails policy
// blocks is absent from it), `meta` the conversation meta document, which
// names the worker-bound Skills Builder.
func builderNoticeFor(meta json.RawMessage, frozenTools []any) string {
	unified := mcpregistry.InternalBuilderTypePrefix + "builder"
	for _, raw := range frozenTools {
		if tool, ok := raw.(map[string]any); ok && tool["type"] == unified {
			return ""
		}
	}
	var decoded struct {
		InternalTools []string `json:"internal_tools"`
	}
	// A meta that cannot be read is treated as "nothing selected".
	_ = json.Unmarshal(meta, &decoded)
	skillsOnly := false
	for _, name := range decoded.InternalTools {
		switch name {
		case "elitea_builder", "internal_mcp":
			return builderBlockedNotice
		case "skills_builder", "skill_builder":
			skillsOnly = true
		}
	}
	if skillsOnly {
		return builderSkillsOnlyNotice
	}
	return builderOffNotice
}
