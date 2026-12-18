package toolkits_test

// #3982: the mark on a provider toolkit type is lifted by the worker
// capability SNAPSHOT alone. Since the bridge (#3992) the pinned Rust snapshot
// lists DeepWiki's `wikis_query` and Inventory's `inventory_search`, and since
// #4015 DeepWiki's project-wide `wiki_query` (its read tools only), so they
// are served available. The same snapshot without them marks them again, with
// no other change.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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

// snapshotWithout is the pinned Rust capability snapshot with types removed.
func snapshotWithout(t *testing.T, removed ...string) *runtimecomposition.WorkerToolkitCapability {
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
	names := make([]string, 0, len(raw))
	for _, name := range raw {
		if !slices.Contains(removed, name.(string)) {
			names = append(names, name.(string))
		}
	}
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

// bridgedTypes are the provider types the worker runs through the bridge.
var bridgedTypes = []string{"inventory_search", "wiki_query", "wikis_query"}

func TestPinnedRustSnapshotOffersTheBridgedProviderToolkits(t *testing.T) {
	t.Parallel()
	for toolkitType, unavailable := range providerTypeUnavailable(t, pinnedWorkerCapability(t, "rust")) {
		if want := !slices.Contains(bridgedTypes, toolkitType); unavailable != want {
			t.Errorf("%s: unavailable=%v, want %v", toolkitType, unavailable, want)
		}
	}
}

func TestRemovingAProviderToolkitFromTheSnapshotMarksItAgain(t *testing.T) {
	t.Parallel()
	for toolkitType, unavailable := range providerTypeUnavailable(t, snapshotWithout(t, bridgedTypes...)) {
		if !unavailable {
			t.Errorf("%s is offered, but the snapshot does not list it", toolkitType)
		}
	}
}
