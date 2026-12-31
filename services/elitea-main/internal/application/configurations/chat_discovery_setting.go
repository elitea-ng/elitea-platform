package configurations

import "encoding/json"

// ChatDiscoveryConfigurationType is a project's Auto-discovery switch
// (ADR-0080): one tenant configuration row with type `chat_discovery` in
// section `project_settings`. It holds `enabled` and nothing else. A project
// with no row is ON; a row exists to say `false`. Its writes take the
// `models.project_settings.edit` gate of the other project settings.
const (
	ChatDiscoveryConfigurationType = "chat_discovery"
	ChatDiscoverySection           = "project_settings"
)

// addChatDiscoveryProjectSetting registers the type beside the pinned legacy
// entries, on the envelope of another project-settings entry, as
// addComputerUseProjectSetting does.
func (catalog *CurrentAvailableCatalog) addChatDiscoveryProjectSetting() error {
	if _, exists := catalog.entryIndexes[ChatDiscoveryConfigurationType]; exists {
		return nil
	}
	template, ok := catalog.entryIndexes["project_icon"]
	if !ok {
		return ErrInvalidCurrentAvailableSnapshot
	}
	var schema map[string]any
	if err := json.Unmarshal(catalog.entries[template].ConfigSchema, &schema); err != nil {
		return ErrInvalidCurrentAvailableSnapshot
	}
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		return ErrInvalidCurrentAvailableSnapshot
	}
	properties["data"] = map[string]any{
		"title": "Auto-discovery",
		"type":  "object",
		"metadata": map[string]any{
			"label": "Auto-discovery", "section": ChatDiscoverySection, "type": ChatDiscoveryConfigurationType,
		},
		"properties": map[string]any{
			"enabled": map[string]any{
				"title": "Enabled",
				"description": "Whether a chat with no agent may find and start an agent, pipeline or toolkit " +
					"of this project on its own. A project with no setting is on.",
				"type":    "boolean",
				"default": true,
			},
		},
	}
	schema["title"] = "Auto-discovery"
	encoded, err := json.Marshal(schema)
	if err != nil {
		return ErrInvalidCurrentAvailableSnapshot
	}
	catalog.entryIndexes[ChatDiscoveryConfigurationType] = len(catalog.entries)
	catalog.entries = append(catalog.entries, CurrentAvailableConfigurationType{
		Type: ChatDiscoveryConfigurationType, Section: ChatDiscoverySection, ConfigSchema: encoded,
	})
	return nil
}

// normalizeChatDiscoverySetting keeps `enabled` (default true). Other keys are
// dropped.
func normalizeChatDiscoverySetting(data map[string]any) (map[string]any, error) {
	if data == nil {
		return nil, currentLocalConfigurationFieldError("data")
	}
	normalized := map[string]any{"enabled": true}
	if raw, present := data["enabled"]; present && raw != nil {
		enabled, ok := raw.(bool)
		if !ok {
			return nil, currentLocalConfigurationFieldError("data.enabled")
		}
		normalized["enabled"] = enabled
	}
	return normalized, nil
}
