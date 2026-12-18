package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
	for _, toolkitType := range []string{"inventory", "wikis"} {
		if routed[toolkitType] {
			t.Errorf("%s is not agent-facing and must not be routed", toolkitType)
		}
		if supported, _ := capability.SupportsToolkitType(toolkitType, ""); supported {
			t.Errorf("%s is listed in the worker snapshot but no facade routes it", toolkitType)
		}
	}
}

// The DeepWiki read-only list names exactly the tools the Go host's
// descriptor declares for wikis_query (#4012 added search_wiki and
// read_wiki_page): a tool the descriptor adds is not read-only until it is
// named here, and a name here the descriptor dropped is a stale mark.
func TestWikisQueryReadOnlyToolsAreTheDescriptors(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "elitea-subapp-host", "internal", "apps", "deepwiki", "descriptor.json"))
	if err != nil {
		t.Fatal(err)
	}
	var descriptor struct {
		ProvidedToolkits []struct {
			Name          string `json:"name"`
			ProvidedTools []struct {
				Name string `json:"name"`
			} `json:"provided_tools"`
		} `json:"provided_toolkits"`
	}
	if err := json.Unmarshal(raw, &descriptor); err != nil {
		t.Fatal(err)
	}
	var declared []string
	for _, toolkit := range descriptor.ProvidedToolkits {
		if toolkit.Name != toolkitcatalogue.ProviderToolTypeWikisQuery {
			continue
		}
		for _, tool := range toolkit.ProvidedTools {
			declared = append(declared, tool.Name)
		}
	}
	var marked []string
	for _, facade := range agentProviderFacades() {
		marked = append(marked, facade.ReadOnlyTools[toolkitcatalogue.ProviderToolTypeWikisQuery]...)
	}
	slices.Sort(declared)
	slices.Sort(marked)
	if !slices.Equal(declared, marked) || len(declared) < 5 {
		t.Errorf("wikis_query declares %v, read-only list %v", declared, marked)
	}
}

// #4015 (#3994 L10): wiki_query is the project-wide resolver agents reach
// through the bridge. They get every tool its descriptor declares except
// delete_wiki, each one read-only; a tool the descriptor adds stays out until
// it is named here.
func TestWikiQueryAgentToolsAreTheDescriptorsReadsWithoutDelete(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "elitea-subapp-host", "internal", "apps", "deepwiki", "descriptor.json"))
	if err != nil {
		t.Fatal(err)
	}
	var descriptor struct {
		ProvidedToolkits []struct {
			Name          string `json:"name"`
			ProvidedTools []struct {
				Name string `json:"name"`
			} `json:"provided_tools"`
		} `json:"provided_toolkits"`
	}
	if err := json.Unmarshal(raw, &descriptor); err != nil {
		t.Fatal(err)
	}
	var reads []string
	for _, toolkit := range descriptor.ProvidedToolkits {
		if toolkit.Name != toolkitcatalogue.ProviderToolTypeWikiQuery {
			continue
		}
		for _, tool := range toolkit.ProvidedTools {
			if tool.Name != "delete_wiki" {
				reads = append(reads, tool.Name)
			}
		}
	}
	var agent, readOnly []string
	for _, facade := range agentProviderFacades() {
		agent = append(agent, facade.AgentTools[toolkitcatalogue.ProviderToolTypeWikiQuery]...)
		readOnly = append(readOnly, facade.ReadOnlyTools[toolkitcatalogue.ProviderToolTypeWikiQuery]...)
	}
	slices.Sort(reads)
	slices.Sort(agent)
	slices.Sort(readOnly)
	if !slices.Equal(reads, agent) || !slices.Equal(agent, readOnly) || len(agent) != 3 {
		t.Errorf("wiki_query reads %v, agent tools %v, read-only %v", reads, agent, readOnly)
	}
	if slices.Contains(agent, "delete_wiki") {
		t.Error("delete_wiki must never reach an agent")
	}
}

// #4008: the Inventory search family's read-only list names exactly the tools
// the host's descriptor declares for inventory_search: read_file and
// search_code (legacy-v3) read the sources and keep nothing.
func TestInventorySearchReadOnlyToolsAreTheDescriptors(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "elitea-subapp-host", "internal", "apps", "inventory", "descriptor.json"))
	if err != nil {
		t.Fatal(err)
	}
	var descriptor struct {
		ProvidedToolkits []struct {
			Name          string `json:"name"`
			ProvidedTools []struct {
				Name string `json:"name"`
			} `json:"provided_tools"`
		} `json:"provided_toolkits"`
	}
	if err := json.Unmarshal(raw, &descriptor); err != nil {
		t.Fatal(err)
	}
	var declared, marked []string
	for _, toolkit := range descriptor.ProvidedToolkits {
		if toolkit.Name != toolkitcatalogue.ProviderToolTypeInventorySearch {
			continue
		}
		for _, tool := range toolkit.ProvidedTools {
			declared = append(declared, tool.Name)
		}
	}
	for _, facade := range agentProviderFacades() {
		marked = append(marked, facade.ReadOnlyTools[toolkitcatalogue.ProviderToolTypeInventorySearch]...)
	}
	slices.Sort(declared)
	slices.Sort(marked)
	if !slices.Equal(declared, marked) || !slices.Contains(marked, "read_file") || !slices.Contains(marked, "search_code") {
		t.Errorf("inventory_search declares %v, read-only list %v", declared, marked)
	}
}
