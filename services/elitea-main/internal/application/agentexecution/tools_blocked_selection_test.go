package agentexecution

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
)

// blockedSelectionFixture is one agent as it is saved, the tools an
// administrator blocks, and the version this service freezes. The worker's own
// test (toolkits/materialize.rs) builds the frozen version and asserts the
// tools it offers, so the two halves cannot drift.
type blockedSelectionFixture struct {
	BlockedTools       map[string][]string `json:"blocked_tools"`
	WorkerBlockedTools map[string][]string `json:"worker_blocked_tools"`
	Tools              []any               `json:"tools"`
	FrozenTools        []any               `json:"frozen_tools"`
}

func readBlockedSelectionFixture(t *testing.T) blockedSelectionFixture {
	t.Helper()
	raw, err := os.ReadFile("../../../../../libs/rust/agent-runtime/tests/fixtures/blocked_selection_freeze.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture blockedSelectionFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture
}

// savedSettingsResolver returns the saved settings, savedNameResolver the
// saved name, so each toolkit keeps its own selection through the freeze.
type savedSettingsResolver struct{}

func (savedSettingsResolver) Resolve(
	_ context.Context, request configurationapp.CurrentToolkitSettingsRequest,
) (map[string]any, error) {
	return request.Settings, nil
}

type savedNameResolver struct{}

func (savedNameResolver) ResolveCurrentAgentToolkitName(
	_ context.Context, request CurrentAgentToolkitNameRequest,
) (string, error) {
	return *request.StoredName, nil
}

func freezeSavedTools(t *testing.T, tools []any, policy guardrails.Policy) []any {
	t.Helper()
	service, err := NewCurrentApplicationToolSnapshotService(
		savedSettingsResolver{}, savedNameResolver{}, currentAgentModelCatalogForTest(true),
		&currentAgentGuardrailStub{policy: policy}, &currentProjectContextStub{},
		objectids.ProjectIDFromTestNumber(1),
	)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := json.Marshal(map[string]any{
		"id": "00000000-0000-0000-0000-000000000041", "agent_type": "agent",
		"llm_settings": map[string]any{"model_name": "model"}, "tools": tools,
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := service.FreezeCurrentApplicationVersion(t.Context(), CurrentApplicationVersionFreezeRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11),
		VersionDetails: saved,
	})
	if err != nil {
		t.Fatal(err)
	}
	var version struct {
		Tools []any `json:"tools"`
	}
	if err := json.Unmarshal(encoded, &version); err != nil {
		t.Fatal(err)
	}
	return version.Tools
}

// The worker reads an empty selection as every tool of the toolkit, so a
// toolkit whose selected tools are all blocked is left out of the version and
// one with nothing selected keeps its empty selection.
func TestFreezeKeepsAnAllBlockedSelectionApartFromAnEmptyOne(t *testing.T) {
	fixture := readBlockedSelectionFixture(t)
	policy := guardrails.NewPolicy(guardrails.PolicyInput{BlockedTools: fixture.BlockedTools})
	if got := freezeSavedTools(t, fixture.Tools, policy); !reflect.DeepEqual(got, fixture.FrozenTools) {
		t.Fatalf("frozen tools = %v\nwant %v", got, fixture.FrozenTools)
	}
	if got := policy.Runtime().BlockedTools; !reflect.DeepEqual(got, fixture.WorkerBlockedTools) {
		t.Errorf("blocked tools for the worker = %v, want %v", got, fixture.WorkerBlockedTools)
	}
}

// The block is applied to the version of each run, never to the saved row, so
// the selection is back as soon as the block is lifted.
func TestFreezeReturnsTheSelectionWhenTheBlockIsLifted(t *testing.T) {
	fixture := readBlockedSelectionFixture(t)
	frozen := freezeSavedTools(t, fixture.Tools, guardrails.Policy{})
	if len(frozen) != len(fixture.Tools) {
		t.Fatalf("frozen %d toolkits, want all %d", len(frozen), len(fixture.Tools))
	}
	for index, tool := range frozen {
		got := tool.(map[string]any)["settings"]
		if want := fixture.Tools[index].(map[string]any)["settings"]; !reflect.DeepEqual(got, want) {
			t.Errorf("toolkit %d settings = %v, want the saved %v", index, got, want)
		}
	}
}
