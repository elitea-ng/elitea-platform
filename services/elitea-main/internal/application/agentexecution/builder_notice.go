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
// what it cannot do in this conversation. It is guidance to the model, not an
// enforcement: the enforcement is that the tool is absent.
const (
	builderOffNotice = "You cannot create or change agents, pipelines or skills in this chat: " +
		"you have no tool for it. Say so, and give the definition as text instead of reporting it as created."
	builderSkillsOnlyNotice = "You can create or change skills in this chat but not agents or pipelines: " +
		"you have no tool for those. Say so, and give the definition as text instead of reporting it as created."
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
	for _, name := range decoded.InternalTools {
		if name == "skills_builder" || name == "skill_builder" {
			return builderSkillsOnlyNotice
		}
	}
	return builderOffNotice
}
