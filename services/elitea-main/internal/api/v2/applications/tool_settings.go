package applications

import (
	"context"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
)

// ToolkitSettingsExporter answers the settings rule of one request
// (toolkits.Handler implements it over the type catalogue).
type ToolkitSettingsExporter interface {
	SettingsExporter() toolkitexport.Exporter
}

// WithToolkitSettingsExporter wires the deployment's toolkit type catalogue
// into the version read.
func (h *Handler) WithToolkitSettingsExporter(exporter ToolkitSettingsExporter) *Handler {
	h.toolkitSettings = exporter
	return h
}

// withholdToolSecrets replaces the settings of each attached toolkit with
// what a reader of the version may see. A row read from the canonical tables
// carries them as `config`, a legacy sub-agent row as `settings`.
func (h *Handler) withholdToolSecrets(ctx context.Context, tools []map[string]any) {
	export := func(_ context.Context, _ string, settings map[string]any) (map[string]any, error) {
		return toolkitexport.Settings(settings, nil), nil
	}
	if h.toolkitSettings != nil {
		export = h.toolkitSettings.SettingsExporter()
	}
	for _, tool := range tools {
		toolkitType, _ := tool["type"].(string)
		for _, key := range []string{"config", "settings"} {
			if settings, ok := tool[key].(map[string]any); ok {
				// On a schema read error every typed value is withheld, and
				// the version can still be read.
				tool[key], _ = export(ctx, toolkitType, settings)
			}
		}
	}
}
