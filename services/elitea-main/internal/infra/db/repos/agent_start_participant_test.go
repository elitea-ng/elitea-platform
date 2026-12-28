package repos

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

func TestWithParticipantToolkitsAppendsAfterTheVersionsOwnTools(t *testing.T) {
	version := json.RawMessage(`{"id":41,"tools":[{"id":"00000000-0000-0000-0000-000000000007","type":"github"},{"id":"00000000-0000-0000-0000-000000000051","type":"application"}]}`)
	participants := json.RawMessage(`[{"id":"00000000-0000-0000-0000-000000000051","type":"aha"},{"id":"00000000-0000-0000-0000-000000000007","type":"github"},{"id":"00000000-0000-0000-0000-000000000008","type":"mcp"}]`)
	merged, err := withParticipantToolkits(version, participants)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		ID    int64 `json:"id"`
		Tools []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(merged, &got); err != nil {
		t.Fatal(err)
	}
	// 7 is already attached: not repeated. 51 as an agent reference is a
	// different table's id, so the toolkit 51 still joins.
	want := []struct {
		id  string
		typ string
	}{{"00000000-0000-0000-0000-000000000007", "github"}, {"00000000-0000-0000-0000-000000000051", "application"}, {"00000000-0000-0000-0000-000000000051", "aha"}, {"00000000-0000-0000-0000-000000000008", "mcp"}}
	if got.ID != 41 || len(got.Tools) != len(want) {
		t.Fatalf("merged = %s", merged)
	}
	for i, tool := range got.Tools {
		if tool.ID != want[i].id || tool.Type != want[i].typ {
			t.Fatalf("tool %d = %+v, want %+v (merged %s)", i, tool, want[i], merged)
		}
	}
}

func TestWithParticipantToolkitsLeavesAVersionWithoutParticipantsUnchanged(t *testing.T) {
	version := json.RawMessage(`{"tools":[],"id":41}`)
	for _, participants := range []json.RawMessage{nil, json.RawMessage(`[]`)} {
		merged, err := withParticipantToolkits(version, participants)
		if err != nil || !bytes.Equal(merged, version) {
			t.Fatalf("merged = %s, %v; want the same bytes", merged, err)
		}
	}
}

func TestWithParticipantToolkitsRefusesMalformedInput(t *testing.T) {
	cases := map[string][2]string{
		"participants not an array": {`{"tools":[]}`, `{}`},
		"entry without an id":       {`{"tools":[]}`, `[{"type":"aha"}]`},
		"version not an object":     {`[]`, `[{"id":"00000000-0000-0000-0000-000000000001","type":"aha"}]`},
		"version tools not a list":  {`{"tools":{}}`, `[{"id":"00000000-0000-0000-0000-000000000001","type":"aha"}]`},
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := withParticipantToolkits(json.RawMessage(input[0]), json.RawMessage(input[1]))
			if !errors.Is(err, agentexecutionapp.ErrUnsupportedCurrentAgentStart) {
				t.Fatalf("err = %v, want an unsupported start", err)
			}
		})
	}
}

func TestWithParticipantModelReplacesAPublishedVersionsSettings(t *testing.T) {
	// A pipeline is an application version too: it takes the choice the same way.
	for _, agentType := range []string{"agent", "pipeline"} {
		t.Run(agentType, func(t *testing.T) {
			version := json.RawMessage(`{"status":"published","agent_type":"` + agentType + `","llm_settings":{"model_name":"haiku","model_project_id":2,"temperature":0.2,"reasoning_effort":"high"}}`)
			// The picker cleared temperature for a reasoning model: the
			// version's 0.2 must not survive under the picked model.
			merged, err := withParticipantModel(version, json.RawMessage(`{"model_name":"luna","model_project_id":null,"max_tokens":512,"temperature":null}`))
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				LLMSettings map[string]any `json:"llm_settings"`
			}
			if err := json.Unmarshal(merged, &got); err != nil {
				t.Fatal(err)
			}
			want := map[string]any{"model_name": "luna", "max_tokens": float64(512)}
			if len(got.LLMSettings) != len(want) || got.LLMSettings["model_name"] != want["model_name"] || got.LLMSettings["max_tokens"] != want["max_tokens"] {
				t.Fatalf("llm_settings = %v, want exactly %v", got.LLMSettings, want)
			}
		})
	}
}

func TestWithParticipantModelLeavesOtherVersionsAndEmptyChoicesAlone(t *testing.T) {
	published := json.RawMessage(`{"status":"published","llm_settings":{"model_name":"haiku"}}`)
	draft := json.RawMessage(`{"status":"draft","llm_settings":{"model_name":"haiku"}}`)
	cases := map[string][2]json.RawMessage{
		"draft version":  {draft, json.RawMessage(`{"model_name":"luna"}`)},
		"no choice":      {published, nil},
		"empty choice":   {published, json.RawMessage(`{}`)},
		"cleared choice": {published, json.RawMessage(`{"model_name":null,"temperature":null}`)},
		"not an object":  {published, json.RawMessage(`[]`)},
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			merged, err := withParticipantModel(input[0], input[1])
			if err != nil || !bytes.Equal(merged, input[0]) {
				t.Fatalf("merged = %s, %v; want the version unchanged", merged, err)
			}
		})
	}
}
