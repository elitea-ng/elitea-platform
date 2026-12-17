package toolkits_test

// #3982: the mark on a provider toolkit type is lifted by the worker
// capability SNAPSHOT alone. The pinned Rust snapshot does not list DeepWiki's
// and Inventory's agent toolkits, so they are served unavailable; the same
// snapshot with them added (what the bridge, #3992, will regenerate) serves
// them available, with no other change.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimecomposition"
)

var bridgedProviderTypes = []string{"inventory_search", "wiki_query", "wikis_query"}

// providerTypesProjection contributes the three types the way the provider-hub
// projection does: with the provider's name in metadata.
type providerTypesProjection struct{}

func (providerTypesProjection) Name() string { return "provider_hub" }

func (providerTypesProjection) ProjectToolkitTypes(context.Context) ([]toolkits.ProjectedToolkitType, error) {
	provider := map[string]string{"inventory_search": "inventory", "wiki_query": "wikis", "wikis_query": "wikis"}
	projected := make([]toolkits.ProjectedToolkitType, 0, len(bridgedProviderTypes))
	for _, toolkitType := range bridgedProviderTypes {
		projected = append(projected, toolkits.ProjectedToolkitType{Type: toolkitType, Schema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
			"metadata": map[string]any{
				"label": toolkitType, "application": false, "provider_name": provider[toolkitType],
			},
		}})
	}
	return projected, nil
}

// snapshotWith is the pinned Rust capability snapshot with extra types listed.
func snapshotWith(t *testing.T, extra ...string) *runtimecomposition.WorkerToolkitCapability {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "runtimecomposition",
		"current_rust_worker_toolkit_capability_snapshot.json"))
	if err != nil {
		t.Fatalf("read the pinned snapshot: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatalf("decode the pinned snapshot: %v", err)
	}
	raw, _ := document["supported_tool_types"].([]any)
	names := make([]string, 0, len(raw)+len(extra))
	for _, name := range raw {
		names = append(names, name.(string))
	}
	names = append(names, extra...)
	sort.Strings(names)
	document["supported_tool_types"] = names
	encoded, err := json.Marshal(document)
	if err != nil {
		t.Fatalf("encode the snapshot: %v", err)
	}
	capability, err := runtimecomposition.LoadWorkerToolkitCapability("rust", encoded)
	if err != nil {
		t.Fatalf("load the snapshot: %v", err)
	}
	return capability
}

func providerTypeUnavailable(t *testing.T, capability *runtimecomposition.WorkerToolkitCapability) map[string]bool {
	t.Helper()
	body := getToolkitTypeCatalogue(t,
		toolkits.WithToolkitTypeProjections(providerTypesProjection{}),
		toolkits.WithWorkerCapability(capability),
	)
	verdicts := make(map[string]bool, len(bridgedProviderTypes))
	for _, toolkitType := range bridgedProviderTypes {
		unavailable, _ := metadataOf(t, body, toolkitType)["unavailable"].(bool)
		verdicts[toolkitType] = unavailable
	}
	return verdicts
}

func TestPinnedRustSnapshotMarksProviderToolkitsUnavailable(t *testing.T) {
	t.Parallel()
	for toolkitType, unavailable := range providerTypeUnavailable(t, pinnedWorkerCapability(t, "rust")) {
		if !unavailable {
			t.Errorf("%s is offered, but the pinned Rust worker does not run it", toolkitType)
		}
	}
}

func TestListingAProviderToolkitInTheSnapshotLiftsTheMark(t *testing.T) {
	t.Parallel()
	for toolkitType, unavailable := range providerTypeUnavailable(t, snapshotWith(t, bridgedProviderTypes...)) {
		if unavailable {
			t.Errorf("%s is still unavailable after the snapshot lists it", toolkitType)
		}
	}
}
