package agentexecution

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"google.golang.org/protobuf/proto"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

// #1936: one freeze reads the model catalogue once, however many of the
// agent's model, the summary model and the sub-agent models it resolves; and
// the summary model and a sub-agent model of the same catalogue model have
// one shape (frozenCatalogModel), which the worker's admit reads for both.
func TestOneFreezeReadsTheCatalogueOnceAndSharesTheModelShape(t *testing.T) {
	service := subagentFreezer(t)
	stub := service.models.(*currentAgentModelCatalogStub)
	raw, err := service.FreezeCurrentApplicationVersion(context.Background(), CurrentApplicationVersionFreezeRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), VersionDetails: json.RawMessage(subagentVersion),
		InternalTools: json.RawMessage(`["subagents"]`), SummaryLLMSettings: map[string]any{"model_name": "small"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(stub.queries) != 1 {
		t.Fatalf("catalogue reads = %d, want 1", len(stub.queries))
	}
	version, err := decodeCurrentApplicationVersion(raw)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := currentFrozenSummaryModel(version)
	if err != nil || summary == nil {
		t.Fatalf("summary = %v, err = %v", summary, err)
	}
	policy, err := currentFrozenSubagentPolicy(version)
	if err != nil {
		t.Fatal(err)
	}
	var small *runtimev1.SubAgentModelV1
	for _, model := range policy.GetModels() {
		var settings map[string]any
		if err := json.Unmarshal(model.GetLlmSettings(), &settings); err != nil {
			t.Fatal(err)
		}
		if settings["model_name"] == "small" {
			small = model
		}
	}
	if small == nil {
		t.Fatal("no sub-agent model small")
	}
	if string(summary.GetLlmSettings()) != string(small.GetLlmSettings()) ||
		!proto.Equal(summary.GetModelContextLimits(), small.GetModelContextLimits()) ||
		!proto.Equal(summary.GetModelReasoning(), small.GetModelReasoning()) {
		t.Fatalf("summary %v and sub-agent %v shapes differ", summary, small)
	}
}

// A version with no llm_settings is refused for that reason before the
// catalogue is read.
func TestAFreezeWithoutLLMSettingsReadsNoCatalogue(t *testing.T) {
	service := subagentFreezer(t)
	stub := service.models.(*currentAgentModelCatalogStub)
	_, err := service.FreezeCurrentApplicationVersion(context.Background(), CurrentApplicationVersionFreezeRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), VersionDetails: json.RawMessage(`{"agent_type":"agent","tools":[]}`),
	})
	if err == nil || !strings.Contains(err.Error(), "llm_settings") || len(stub.queries) != 0 {
		t.Fatalf("err = %v, catalogue reads = %d", err, len(stub.queries))
	}
}

// The one-pass map picks what selectCurrentAgentModel picks for a name with
// no project, for every name in the catalogue.
func TestSelectableCatalogModelsMatchesTheScan(t *testing.T) {
	compatible := true
	items := []configurationapp.CurrentModelCatalogItem{
		{Name: "a", ProjectID: objectids.ProjectIDFromTestNumber(1), MaxOutputTokens: ptrModelLimit(1)},
		{Name: "a", ProjectID: objectids.ProjectIDFromTestNumber(7), MaxOutputTokens: ptrModelLimit(2)},
		{Name: "a", ProjectID: objectids.ProjectIDFromTestNumber(7), MaxOutputTokens: ptrModelLimit(3)},
		{Name: "b", ProjectID: objectids.ProjectIDFromTestNumber(1), Shared: true, MaxOutputTokens: ptrModelLimit(4)},
		{Name: "b", ProjectID: objectids.ProjectIDFromTestNumber(1), Shared: true, MaxOutputTokens: ptrModelLimit(5)},
		{Name: "b-unshared", ProjectID: objectids.ProjectIDFromTestNumber(1), Shared: false, MaxOutputTokens: ptrModelLimit(6)},
		{Name: "c", ProjectID: objectids.ProjectIDFromTestNumber(9), OpenAICompatible: &compatible},
		{Name: "", ProjectID: objectids.ProjectIDFromTestNumber(7)},
	}
	selectable := selectableCatalogModels(items, objectids.ProjectIDFromTestNumber(7), objectids.ProjectIDFromTestNumber(1))
	for _, name := range []string{"a", "b", "b-unshared", "c", "", "missing"} {
		want, wantFound := selectCurrentAgentModel(items, name, objectids.ProjectID{}, false, objectids.ProjectIDFromTestNumber(7), objectids.ProjectIDFromTestNumber(1))
		got, found := selectable[name]
		if found != wantFound || (found && *got.MaxOutputTokens != *want.MaxOutputTokens) {
			t.Fatalf("%q: got %+v %v, want %+v %v", name, got, found, want, wantFound)
		}
	}
}
