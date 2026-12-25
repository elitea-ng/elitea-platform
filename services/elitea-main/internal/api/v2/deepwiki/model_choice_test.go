package deepwiki_test

// The wiki chat's model picker (issue 3990) sends the chosen model as the
// tool-level `llm_model` of `ask` and `deep_research`. These pin that the
// facade answers with it: the callback block the engine reads its model from
// carries the CHOSEN model once the project's catalogue has it, and a model
// outside the catalogue is refused before any bearer is minted. Without the
// override the block keeps the toolkit's model, as before.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/material"
)

// catalogueMinter is a minter whose project catalogue holds one model.
type catalogueMinter struct {
	recordingMinter
	has string
}

func (m *catalogueMinter) ModelAvailable(_ context.Context, _ objectids.ProjectID, model string) (bool, error) {
	return model == m.has, nil
}

func askBody(model string) string {
	question := `"question":"How is it built?"`
	if model != "" {
		question += `,"llm_model":"` + model + `","llm_settings":{"model_name":"` + model + `","max_tokens":4096}`
	}
	return `{"configuration":{"parameters":{"code_toolkit":"00000000-0000-0000-0000-000000000042","llm_model":"gpt-4o",` +
		`"repository":"octocat/hello","active_branch":"main"}},"parameters":{` + question + `}}`
}

func callbackModel(t *testing.T, rewritten []byte) string {
	t.Helper()
	var out struct {
		Configuration struct {
			Parameters struct {
				LLMSettings map[string]any `json:"llm_settings"`
			} `json:"parameters"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(rewritten, &out); err != nil {
		t.Fatal(err)
	}
	model, _ := out.Configuration.Parameters.LLMSettings["model_name"].(string)
	return model
}

// One rewrite serves `ask` and `deep_research` alike (the tool name is the
// forward path, not part of the body), so one body covers both.
func TestTheWikiChatAnswersWithTheModelChosenForTheQuestion(t *testing.T) {
	minter := &catalogueMinter{has: "claude-sonnet"}
	rewritten, _, err := rewriter(t, minter).Rewrite(
		context.Background(), strings.NewReader(askBody("claude-sonnet")), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(11))
	if err != nil {
		t.Fatal(err)
	}
	if got := callbackModel(t, rewritten); got != "claude-sonnet" {
		t.Fatalf("the engine would answer with %q, want the chosen claude-sonnet", got)
	}
}

func TestTheWikiChatKeepsTheToolkitModelWithNoChoice(t *testing.T) {
	minter := &catalogueMinter{has: "claude-sonnet"}
	rewritten, _, err := rewriter(t, minter).Rewrite(
		context.Background(), strings.NewReader(askBody("")), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(11))
	if err != nil {
		t.Fatal(err)
	}
	if got := callbackModel(t, rewritten); got != "gpt-4o" {
		t.Fatalf("model_name %q, want the toolkit's gpt-4o", got)
	}
}

func TestTheWikiChatRefusesAModelOutsideTheCatalogueBeforeMinting(t *testing.T) {
	minter := &catalogueMinter{has: "claude-sonnet"}
	_, _, err := rewriter(t, minter).Rewrite(
		context.Background(), strings.NewReader(askBody("not-shared")), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(11))
	if !errors.Is(err, material.ErrModelNotAvailable) {
		t.Fatalf("want ErrModelNotAvailable, got %v", err)
	}
	if len(minter.minted) != 0 {
		t.Fatalf("a refused model left a bearer behind: %v", minter.minted)
	}
}
