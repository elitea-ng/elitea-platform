package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcatalogue"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimecomposition"
)

// #3992: the provider types Main routes to and the types the Rust worker's
// capability snapshot says it runs are the same set. A type only Main lists
// is offered to nobody (the catalogue still marks it unavailable); a type
// only the snapshot lists is offered and then refused on every call.
func TestAgentProviderTypesAreTheWorkerSnapshots(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "internal", "runtimecomposition",
		"current_rust_worker_toolkit_capability_snapshot.json"))
	if err != nil {
		t.Fatal(err)
	}
	capability, err := runtimecomposition.LoadWorkerToolkitCapability("rust", data)
	if err != nil {
		t.Fatal(err)
	}
	routed := map[string]bool{}
	for _, facade := range agentProviderFacades() {
		for _, toolkitType := range facade.Types {
			routed[toolkitType] = true
			if supported, _ := capability.SupportsToolkitType(toolkitType, ""); !supported {
				t.Errorf("%s is routed to a provider facade but the worker snapshot does not list it", toolkitType)
			}
		}
	}
	// The routed types are exactly the catalogue's provider-bridge list, the
	// one the materialiser drift check reads.
	for _, toolkitType := range toolkitcatalogue.ProviderBridgeToolTypes() {
		if !routed[toolkitType] {
			t.Errorf("%s is a provider-bridge type but no facade routes it", toolkitType)
		}
	}
	if len(routed) != len(toolkitcatalogue.ProviderBridgeToolTypes()) {
		t.Errorf("routed %v, want exactly %v", routed, toolkitcatalogue.ProviderBridgeToolTypes())
	}
	for _, toolkitType := range []string{"wiki_query", "inventory", "wikis"} {
		if routed[toolkitType] {
			t.Errorf("%s is not agent-facing and must not be routed", toolkitType)
		}
		if supported, _ := capability.SupportsToolkitType(toolkitType, ""); supported {
			t.Errorf("%s is listed in the worker snapshot but no facade routes it", toolkitType)
		}
	}
}
