package repos

import (
	"encoding/json"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

// withParticipantToolkits adds the conversation's toolkit (and MCP)
// participants to an agent version's tools (#3535).
//
// The legacy runtime gave an agent turn the chat's toolkits on top of its own
// (generate_application_version_payload extends the version's tools with every
// toolkit participant), for agents and pipelines alike. The resolver refused
// any such conversation instead, so adding a toolkit to a chat ended every
// agent turn in it.
//
// The entries come from ResolveCurrentApplicationTurn's participant_tools
// projection, already limited to toolkit rows of the conversation's project.
// They are appended AFTER the version's own tools, and one the version already
// attaches (same toolkit id) is not added twice. Everything downstream treats
// them as the version's own: the freeze resolves their settings in the
// caller's project and applies the guardrails and the connector gate to them,
// and a pipeline's tool nodes may name them.
//
// A version with no participant toolkits comes back byte-for-byte unchanged,
// so the source capture and every digest of an ordinary turn are untouched.
func withParticipantToolkits(version, participantTools json.RawMessage) (json.RawMessage, error) {
	var added []json.RawMessage
	if len(participantTools) != 0 {
		if err := json.Unmarshal(participantTools, &added); err != nil {
			return nil, agentexecutionapp.UnsupportedCurrentAgentStart(
				"the conversation's toolkit participants are not a JSON array")
		}
	}
	if len(added) == 0 {
		return version, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(version, &fields); err != nil || fields == nil {
		return nil, agentexecutionapp.UnsupportedCurrentAgentStart(
			"the resolved version details are not a JSON object")
	}
	var tools []json.RawMessage
	if raw := fields["tools"]; len(raw) != 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &tools); err != nil {
			return nil, agentexecutionapp.UnsupportedCurrentAgentStart(
				"the resolved version tools are not a JSON array")
		}
	}
	attached := make(map[string]bool, len(tools))
	for _, tool := range tools {
		if id, ok := participantToolkitID(tool); ok {
			attached[id] = true
		}
	}
	for _, tool := range added {
		id, ok := participantToolkitID(tool)
		if !ok {
			return nil, agentexecutionapp.UnsupportedCurrentAgentStart(
				"a toolkit participant entry carries no toolkit id")
		}
		if attached[id] {
			continue
		}
		attached[id] = true
		tools = append(tools, tool)
	}
	encoded, err := json.Marshal(tools)
	if err != nil {
		return nil, agentexecutionapp.UnsupportedCurrentAgentStart(
			"the merged version tools are unencodable")
	}
	fields["tools"] = encoded
	merged, err := json.Marshal(fields)
	if err != nil {
		return nil, agentexecutionapp.UnsupportedCurrentAgentStart(
			"the merged version details are unencodable")
	}
	return merged, nil
}

// participantToolkitID is the toolkit row id of one tool entry, for a toolkit
// (not a nested agent, whose `id` is a different table's). false for an entry
// without one. A toolkit id is a GUID, written as text; the nil GUID names no
// toolkit.
func participantToolkitID(raw json.RawMessage) (string, bool) {
	var entry struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &entry) != nil || entry.Type == "" || entry.Type == "application" {
		return "", false
	}
	id, ok := objectids.Param[objectids.ToolkitID](entry.ID)
	if !ok {
		return "", false
	}
	return id.String(), true
}

// withParticipantModel applies the model a person picked for a PUBLISHED
// catalogue agent in this conversation (#3580) to the version's llm_settings.
//
// The participant-settings route stores entity_settings.llm_settings for an
// agent of the public project only (an agent of the caller's own project
// keeps its model; the route refuses a different one), and the legacy runtime
// ran that turn on the stored choice (_resolve_application_llm_settings). The
// resolver read the version's settings alone, so the reply came from the
// agent's own model while the picker showed another.
//
// The rule is the legacy one: the choice's non-null keys REPLACE the
// version's llm_settings as a whole. Merging key by key would keep, say, the
// version's temperature under a picked reasoning model whose choice cleared
// it (the picker stores `temperature: null` for exactly that reason). With
// a missing key the freeze applies the picked model's own defaults, then
// checks the model against the project's catalogue and falls back or refuses
// as for the version's own model.
//
// Only a `published` version takes it. A cleared choice (`{}` or all nulls)
// leaves the agent on its own model. The caller passes it before the source
// capture, so a changed choice is a different captured definition, never a
// reused one.
func withParticipantModel(version, participantSettings json.RawMessage) (json.RawMessage, error) {
	var override map[string]json.RawMessage
	if len(participantSettings) == 0 || json.Unmarshal(participantSettings, &override) != nil {
		return version, nil
	}
	for key, value := range override {
		if len(value) == 0 || string(value) == "null" {
			delete(override, key)
		}
	}
	if len(override) == 0 {
		return version, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(version, &fields); err != nil || fields == nil {
		return nil, agentexecutionapp.UnsupportedCurrentAgentStart(
			"the resolved version details are not a JSON object")
	}
	var status string
	if json.Unmarshal(fields["status"], &status) != nil || status != currentPublishedVersionStatus {
		return version, nil
	}
	encoded, err := json.Marshal(override)
	if err != nil {
		return nil, agentexecutionapp.UnsupportedCurrentAgentStart(
			"the picked llm_settings are unencodable")
	}
	fields["llm_settings"] = encoded
	merged, err := json.Marshal(fields)
	if err != nil {
		return nil, agentexecutionapp.UnsupportedCurrentAgentStart(
			"the merged version details are unencodable")
	}
	return merged, nil
}
