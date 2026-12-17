package runtimecomposition

import (
	"maps"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
)

// MCPClientSecretSetting is the settings field of an MCP toolkit that holds
// the OAuth client secret of the delegated authorization-code flow.
const MCPClientSecretSetting = "client_secret"

// IsMCPToolkitType reports a toolkit type of the MCP family: the generic
// Remote MCP (`mcp`), a pre-built server (`mcp_<server>`) and the legacy
// `mcp_config`.
func IsMCPToolkitType(toolkitType string) bool {
	return toolkitType == "mcp" || mcpregistry.IsPrebuiltToolkitType(toolkitType)
}

// withMCPSecretSettings marks client_secret secret in an MCP type's settings
// properties (#4043). The pinned SDK snapshot describes `mcp` and
// `mcp_config` with no properties, and a pre-built server's schema declares
// only the operator's parameters (client_secret is a reserved name there),
// so without this the claim-time resolver plans no secret field for an MCP
// toolkit: the save seals the value into the project vault, and Main's OAuth
// token exchange is then handed the {{secret.NAME}} reference instead of the
// value. Marked secret, the reference mode requires a sealed value and the
// claim mode redeems it from the vault, as for every other secret field.
//
// properties must be the caller's own copy; it is changed in place and
// returned (a new map when it is nil). Any other type's properties come back
// untouched.
func withMCPSecretSettings(toolkitType string, properties map[string]any) map[string]any {
	if !IsMCPToolkitType(toolkitType) {
		return properties
	}
	if properties == nil {
		properties = map[string]any{}
	}
	property := map[string]any{}
	if declared, ok := properties[MCPClientSecretSetting].(map[string]any); ok {
		property = maps.Clone(declared)
	}
	property["secret"] = true
	properties[MCPClientSecretSetting] = property
	return properties
}

// MCPSecretSettingsProperties is the secret part of an MCP type's settings
// schema, for a reader that knows no more of the type (the operator
// plaintext credential seal, for a pre-built server's rows).
func MCPSecretSettingsProperties() map[string]any {
	return withMCPSecretSettings("mcp", nil)
}
