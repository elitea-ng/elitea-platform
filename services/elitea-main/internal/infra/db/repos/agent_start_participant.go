package repos

import (
	"encoding/json"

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
	attached := make(map[int64]bool, len(tools))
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
// without one.
func participantToolkitID(raw json.RawMessage) (int64, bool) {
	var entry struct {
		ID   *int64 `json:"id"`
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &entry) != nil || entry.ID == nil || *entry.ID <= 0 ||
		entry.Type == "" || entry.Type == "application" {
		return 0, false
	}
	return *entry.ID, true
}
