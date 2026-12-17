package toolkits

// The worker-capability verdict for PROVIDER toolkit types (#3982).
//
// A provider's toolkits (DeepWiki's `wikis_query` and `wiki_query`,
// Inventory's `inventory_search`) are projected into the catalogue by
// providerhub_projection.go, AFTER `toolkitTypeCatalogue` has written the
// worker verdict onto every built-in type. They therefore never met that
// verdict, and were offered to agents and chats as healthy while the Rust
// worker skipped them at run time (materialize.rs, `agent_toolkit_skipped`).
//
// The gate covers EVERY agent-facing provider type, not a list of names: the
// worker reaches a provider only through the bridge
// (InternalToolService.InvokeProviderTool, #3992), which routes the types the
// composition root lists, so any other provider's agent toolkit is skipped by
// the worker and marked here the same way.
//
// This step gives them the same verdict, from the same source: the worker
// capability snapshot. A type the snapshot does not list is served with the
// same unavailable shape every other unsupported type gets (`hidden`,
// `unavailable`, `unavailable_reason`), so the clients mark it and refuse to
// attach it. When the worker runs a provider type through the bridge (#3992:
// `wikis_query`, `inventory_search`) and the snapshot lists it, the mark goes
// away with no change here.
//
// Application provider types (the DeepWiki and Inventory apps themselves,
// `metadata.application: true`) are NOT gated: they are opened as apps, which
// call their provider directly and never go through the worker, and hiding
// them would take the apps' create tiles away.

// providerNameMetadataKey is the provenance key providerToolkitSchema writes
// on every type it projects; no other source writes it.
const providerNameMetadataKey = "provider_name"

// applyWorkerVerdictToProviderTypes marks every agent-facing provider type the
// configured worker cannot run. The catalogue map is the per-request one, so
// an entry is replaced in it; the projected schema itself is never written to
// (withToolkitMetadata copies), because a projection source may reuse it.
func (h *Handler) applyWorkerVerdictToProviderTypes(
	catalogue map[string]map[string]any,
) map[string]map[string]any {
	for toolkitType, schema := range catalogue {
		providerName, gated := agentFacingProvider(schema)
		if !gated {
			continue
		}
		if supported, _ := h.supportsProviderToolkitType(toolkitType); supported {
			continue
		}
		catalogue[toolkitType] = withToolkitMetadata(schema, map[string]any{
			metadataHiddenKey:         true,
			metadataUnavailableKey:    true,
			metadataUnavailableReason: providerToolkitUnavailableReason(providerName),
		})
	}
	return catalogue
}

// agentFacingProvider reports the provider of a projected provider type that
// agents and chats attach (not an application type).
func agentFacingProvider(schema map[string]any) (string, bool) {
	metadata, _ := schema[metadataKey].(map[string]any)
	providerName, _ := metadata[providerNameMetadataKey].(string)
	if providerName == "" {
		return "", false
	}
	if application, _ := metadata["application"].(bool); application {
		return "", false
	}
	return providerName, true
}

// supportsProviderToolkitType asks the worker capability about a provider
// type. A provider type has no SDK import key. A deployment that has not stated
// its worker keeps the rule every other type gets (rustonly.AbsentTypeVerdict
// through supportsToolkitType's nil branch).
func (h *Handler) supportsProviderToolkitType(toolkitType string) (bool, string) {
	if h == nil || h.workerCapability == nil {
		return h.supportsToolkitType(toolkitType)
	}
	return h.workerCapability.SupportsToolkitType(toolkitType, "")
}

// providerToolkitUnavailableReason is the sentence the clients show verbatim
// beside the marked toolkit.
func providerToolkitUnavailableReason(providerName string) string {
	return "Agents, chats and pipelines can't use this toolkit yet: this deployment's agent worker " +
		"does not run toolkits from the " + providerName + " provider. " +
		"The provider's own app is not affected."
}
