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
