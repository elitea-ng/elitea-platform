package eliteacore

import (
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
)

// ToolkitSettingsExporter answers the settings rule of one request
// (toolkits.Handler implements it over the type catalogue).
type ToolkitSettingsExporter interface {
	SettingsExporter() toolkitexport.Exporter
}

// WithToolkitSettingsExporter wires the deployment's toolkit type catalogue
// into the export.
func WithToolkitSettingsExporter(exporter ToolkitSettingsExporter) Option {
	return func(handler *Handler) { handler.toolkitSettings = exporter }
}

// toolkitSettingsExporter is the wired exporter, else one that knows only the
// built-in types: an unwired handler withholds more, never less.
func (h *Handler) toolkitSettingsExporter() toolkitexport.Exporter {
	if h.toolkitSettings != nil {
		return h.toolkitSettings.SettingsExporter()
	}
	return toolkits.NewHandler(h.pool).SettingsExporter()
}
