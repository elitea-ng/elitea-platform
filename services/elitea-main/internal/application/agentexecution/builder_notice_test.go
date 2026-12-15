package agentexecution

import (
	"encoding/json"
	"strings"
	"testing"
)

// #3745: the notice is present exactly when the unified builder is not selected.
func TestBuilderNoticeFollowsSelectedModules(t *testing.T) {
	for _, tc := range []struct {
		name, meta string
		tools      []any
		want       string
	}{
		{"nothing selected", `{}`, nil, builderOffNotice},
		{"unrelated module", `{"internal_tools":["planner"]}`, nil, builderOffNotice},
		{"skills only", `{"internal_tools":["skills_builder"]}`, nil, builderSkillsOnlyNotice},
		{"unified builder attached", `{"internal_tools":["elitea_builder"]}`, []any{map[string]any{"type": "mcp_elitea_internal_builder"}}, ""},
		{"unified builder selected but blocked by policy", `{"internal_tools":["elitea_builder"]}`, nil, builderOffNotice},
		{"internal mcp attached", `{"internal_tools":["internal_mcp","ask_user"]}`, []any{map[string]any{"type": "mcp_elitea_internal_builder"}}, ""},
		{"unreadable meta", `not json`, nil, builderOffNotice},
	} {
		if got := builderNoticeFor(json.RawMessage(tc.meta), tc.tools); got != tc.want {
			t.Errorf("%s: notice=%q want %q", tc.name, got, tc.want)
		}
	}
}

func TestAdhocInstructionsCarryNoticeOnlyWithoutBuilder(t *testing.T) {
	instructionsFor := func(meta string, tools string) string {
		frozen := json.RawMessage(`{"llm_settings":{"model_name":"m","openai_compatible":false},"tools":` + tools + `}`)
		input, err := currentAdhocInput(validCurrentAdhocStartRequest(), CurrentAdhocTarget{
			Instructions: "Base", ChatHistory: json.RawMessage(`[]`), ConversationMeta: json.RawMessage(meta),
		}, frozen, nil, nil, "", "")
		if err != nil {
			t.Fatal(err)
		}
		var application map[string]any
		if err := json.Unmarshal(input.GetApplication(), &application); err != nil {
			t.Fatal(err)
		}
		return application["instructions"].(string)
	}
	if got := instructionsFor(`{}`, `[]`); !strings.HasPrefix(got, "Base\n\n") || !strings.Contains(got, "cannot create or change agents, pipelines or skills") {
		t.Fatalf("module off: instructions=%q", got)
	}
	if got := instructionsFor(`{"internal_tools":["elitea_builder"]}`, `[{"type":"mcp_elitea_internal_builder"}]`); got != "Base" {
		t.Fatalf("module on: instructions=%q", got)
	}
}
