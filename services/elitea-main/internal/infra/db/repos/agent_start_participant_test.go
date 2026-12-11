package repos

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

func TestWithParticipantToolkitsAppendsAfterTheVersionsOwnTools(t *testing.T) {
	version := json.RawMessage(`{"id":41,"tools":[{"id":7,"type":"github"},{"id":51,"type":"application"}]}`)
	participants := json.RawMessage(`[{"id":51,"type":"aha"},{"id":7,"type":"github"},{"id":8,"type":"mcp"}]`)
	merged, err := withParticipantToolkits(version, participants)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		ID    int64 `json:"id"`
		Tools []struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(merged, &got); err != nil {
		t.Fatal(err)
	}
	// 7 is already attached: not repeated. 51 as an agent reference is a
	// different table's id, so the toolkit 51 still joins.
	want := []struct {
		id  int64
		typ string
	}{{7, "github"}, {51, "application"}, {51, "aha"}, {8, "mcp"}}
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
		"version not an object":     {`[]`, `[{"id":1,"type":"aha"}]`},
		"version tools not a list":  {`{"tools":{}}`, `[{"id":1,"type":"aha"}]`},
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

func TestWithParticipantModelOverlaysAPublishedVersion(t *testing.T) {
	version := json.RawMessage(`{"status":"published","llm_settings":{"model_name":"haiku","model_project_id":2,"temperature":0.2}}`)
	merged, err := withParticipantModel(version, json.RawMessage(`{"model_name":"luna","model_project_id":null,"max_tokens":512}`))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		LLMSettings map[string]any `json:"llm_settings"`
	}
	if err := json.Unmarshal(merged, &got); err != nil {
		t.Fatal(err)
	}
	if got.LLMSettings["model_name"] != "luna" || got.LLMSettings["max_tokens"] != float64(512) || got.LLMSettings["temperature"] != 0.2 {
		t.Fatalf("llm_settings = %v", got.LLMSettings)
	}
	if _, kept := got.LLMSettings["model_project_id"]; kept {
		t.Fatalf("a choice naming no model project kept the version's: %v", got.LLMSettings)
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
