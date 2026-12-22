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
		{"unified builder attached", `{"internal_tools":["elitea_builder"]}`, []any{map[string]any{"type": "mcp_elitea_internal_builder"}}, builderAskNotice},
		{"unified builder selected but blocked by policy", `{"internal_tools":["skills_builder","elitea_builder"]}`, nil, builderBlockedNotice},
		{"internal mcp attached", `{"internal_tools":["internal_mcp","ask_user"]}`, []any{map[string]any{"type": "mcp_elitea_internal_builder"}}, builderAskNotice},
		{"unreadable meta", `not json`, nil, builderOffNotice},
	} {
		if got := builderNoticeFor(json.RawMessage(tc.meta), tc.tools); got != tc.want {
			t.Errorf("%s: notice=%q want %q", tc.name, got, tc.want)
		}
	}
}

// #4107: with the module off the model is told which switch to offer and not to
// write the definition; a policy block is not something the switch can change.
func TestBuilderNoticeOffersTheSwitchAndNoDefinition(t *testing.T) {
	for name, notice := range map[string]string{"off": builderOffNotice, "skills only": builderSkillsOnlyNotice} {
		if !strings.Contains(notice, `turn on "Agent & Pipeline Builder" under + > Modules`) {
			t.Errorf("%s: notice does not name the switch: %q", name, notice)
		}
	}
	for name, notice := range map[string]string{"off": builderOffNotice, "skills only": builderSkillsOnlyNotice, "blocked": builderBlockedNotice} {
		if !strings.Contains(notice, "Do not write the definition unless the person asks") || strings.Contains(notice, "give the definition as text") {
			t.Errorf("%s: notice asks for the definition: %q", name, notice)
		}
	}
	if strings.Contains(builderBlockedNotice, "turn on") {
		t.Errorf("a blocked module is offered as a switch: %q", builderBlockedNotice)
	}
}

func TestAdhocInstructionsCarryTheNoticeOfTheBuilderState(t *testing.T) {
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
	if got := instructionsFor(`{"internal_tools":["elitea_builder"]}`, `[{"type":"mcp_elitea_internal_builder"}]`); !strings.HasPrefix(got, "Base\n\n") || !strings.Contains(got, "ask the person first") || !strings.Contains(got, "ask_user") || strings.Contains(got, "cannot create") {
		t.Fatalf("module on: instructions=%q", got)
	}
}
