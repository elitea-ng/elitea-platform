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
		want       string
	}{
		{"nothing selected", `{}`, builderOffNotice},
		{"unrelated module", `{"internal_tools":["planner"]}`, builderOffNotice},
		{"skills only", `{"internal_tools":["skills_builder"]}`, builderSkillsOnlyNotice},
		{"unified builder", `{"internal_tools":["elitea_builder"]}`, ""},
		{"internal mcp", `{"internal_tools":["internal_mcp","ask_user"]}`, ""},
		{"unreadable meta", `not json`, builderOffNotice},
	} {
		if got := builderNoticeFor(json.RawMessage(tc.meta)); got != tc.want {
			t.Errorf("%s: notice=%q want %q", tc.name, got, tc.want)
		}
	}
}

func TestAdhocInstructionsCarryNoticeOnlyWithoutBuilder(t *testing.T) {
	frozen := json.RawMessage(`{"llm_settings":{"model_name":"m","openai_compatible":false},"tools":[]}`)
	instructionsFor := func(meta string) string {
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
	if got := instructionsFor(`{}`); !strings.HasPrefix(got, "Base\n\n") || !strings.Contains(got, "cannot create or change agents, pipelines or skills") {
		t.Fatalf("module off: instructions=%q", got)
	}
	if got := instructionsFor(`{"internal_tools":["elitea_builder"]}`); got != "Base" {
		t.Fatalf("module on: instructions=%q", got)
	}
}
