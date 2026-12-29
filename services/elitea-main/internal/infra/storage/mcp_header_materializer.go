package storage

import (
	"context"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secrethosts"
	"maps"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

// mcpHeadersSetting is the settings field of an MCP toolkit holding the static
// HTTP headers (mcpregistry.HeadersSetting).
const mcpHeadersSetting = "headers"

// ProjectOnly returns this unsecreter without the admin-vault fallback
// (NewCurrentProjectVaultUnsecreter).
func (u *CurrentVaultUnsecreter) ProjectOnly() configurationapp.CurrentExpansionUnsecreter {
	owned := *u
	owned.projectOnly = true
	return &owned
}

// currentProjectOnlyUnsecreter is an unsecreter that can drop the admin-vault
// fallback.
type currentProjectOnlyUnsecreter interface {
	ProjectOnly() configurationapp.CurrentExpansionUnsecreter
}

// isCurrentMCPToolkitType is runtimecomposition.IsMCPToolkitType: `mcp`, a
// pre-built `mcp_<server>` and the legacy `mcp_config`.
func isCurrentMCPToolkitType(toolkitType string) bool {
	return toolkitType == "mcp" || strings.HasPrefix(toolkitType, "mcp_")
}

// materializeMCPSettings redeems an MCP toolkit's settings with its headers
// read from the PROJECT vault only (#4088). The headers go to a server URL the
// toolkit's editor chose, so a `{{secret.NAME}}` there must never be filled
// from the admin (global) vault: the rule Load Tools and the OAuth proxy keep
// (#1286). Every other field is redeemed as before. A reference the project
// does not hold stays its placeholder, which the worker refuses.
func (m *CurrentConfigurationsMaterializer) materializeMCPSettings(
	ctx context.Context,
	projectID objectids.ProjectID,
	settings map[string]any,
	walker *currentFrozenConfigurationWalker,
) (map[string]any, error) {
	headers, present := settings[mcpHeadersSetting]
	rest := settings
	if present {
		rest = maps.Clone(settings)
		delete(rest, mcpHeadersSetting)
	}
	materialized, err := walker.materializeOwnedMap(secrethosts.ForSettings(ctx, "mcp", settings), projectID, rest, 0, true)
	if err != nil || !present {
		return materialized, err
	}
	// The headers go to the address the expanded settings hold.
	resolved, err := m.projectOnlyHeaders(secrethosts.ForExpandedSettings(ctx, "mcp", settings, materialized), projectID, headers)
	if err != nil {
		return nil, err
	}
	materialized[mcpHeadersSetting] = resolved
	return materialized, nil
}

// projectOnlyHeaders redeems one headers value from the project vault. A
// value that is not an object is the worker's to refuse, and is kept.
func (m *CurrentConfigurationsMaterializer) projectOnlyHeaders(ctx context.Context, projectID objectids.ProjectID, headers any) (any, error) {
	object, ok := headers.(map[string]any)
	if !ok || len(object) == 0 {
		return headers, nil
	}
	narrowed, ok := m.unsecreter.(currentProjectOnlyUnsecreter)
	if !ok {
		// No way to keep the admin vault out: a header that names a secret is
		// refused rather than redeemed with the fallback.
		for _, value := range object {
			if text, isText := value.(string); isText && currentSecretPlaceholder.MatchString(text) {
				return nil, errInvalidCurrentFrozenConfiguration
			}
		}
		return maps.Clone(object), nil
	}
	resolved, err := narrowed.ProjectOnly().Unsecret(ctx, projectID, object)
	if err != nil {
		return nil, err
	}
	if resolved == nil {
		return nil, errInvalidCurrentFrozenConfiguration
	}
	return resolved, nil
}
