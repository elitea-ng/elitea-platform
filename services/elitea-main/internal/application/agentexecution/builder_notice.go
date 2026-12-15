package agentexecution

import "encoding/json"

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

// builderNoticeFor returns the line to append to the chat instructions for a
// conversation's selected modules, or "" when the unified builder is attached.
// `meta` is the conversation meta document.
func builderNoticeFor(meta json.RawMessage) string {
	var decoded struct {
		InternalTools []string `json:"internal_tools"`
	}
	// A meta that cannot be read is treated as "nothing selected": the tool
	// is not attached in that case either (freezeCurrentInternalMCP refuses
	// the same unreadable selection earlier in the start).
	_ = json.Unmarshal(meta, &decoded)
	skills := false
	for _, name := range decoded.InternalTools {
		switch name {
		case "elitea_builder", "internal_mcp":
			return ""
		case "skills_builder", "skill_builder":
			skills = true
		}
	}
	if skills {
		return builderSkillsOnlyNotice
	}
	return builderOffNotice
}
