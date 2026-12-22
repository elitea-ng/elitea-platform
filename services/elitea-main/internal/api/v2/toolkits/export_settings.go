package toolkits

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
)

// SettingsExporter is the rule for toolkit settings that leave the project,
// judged against the schema a save of the same type is judged against. Take
// one per request: it reads each schema source once, however many toolkits
// the request holds.
//
// A type nothing describes declares no field, so every typed value of it is
// withheld. A schema source that cannot be read is an error, so an export
// does not pass for complete. The caller's map is never written to.
func (h *Handler) SettingsExporter() toolkitexport.Exporter {
	once := h.withSchemasReadOnce()
	return func(ctx context.Context, toolkitType string, settings map[string]any) (map[string]any, error) {
		schema, failure := once.writeSchemaFor(ctx, toolkitType)
		if failure != nil {
			schema = toolkitWriteSchema{}
			if failure.status != http.StatusBadRequest {
				slog.ErrorContext(ctx, "toolkit settings: the type schemas cannot be read",
					"toolkit_type", toolkitType, "reason", failure.message)
				return toolkitexport.Settings(settings, nil), errors.New(failure.message)
			}
		}
		if isMCPFamilyToolkitType(toolkitType) {
			// A pre-built server's schema declares only the operator's own
			// parameters; the connection fields are the same for every MCP type.
			properties := remoteMCPSettingsProperties()
			maps.Copy(properties, schema.properties)
			schema.properties = properties
		}
		schema = withMCPClientSecretSealed(toolkitType, schema)
		return toolkitexport.Settings(settings, schema.properties), nil
	}
}

// withSchemasReadOnce is a handler over the same type catalogue that reads
// each dynamic schema source at most once.
func (h *Handler) withSchemasReadOnce() *Handler {
	once := *h
	if h.dynamicTypeSchemas != nil {
		once.dynamicTypeSchemas = &typeSchemasOnce{source: h.dynamicTypeSchemas}
	}
	once.projections = slices.Clone(h.projections)
	for index, source := range h.projections {
		once.projections[index] = &projectionOnce{ToolkitTypeProjection: source}
	}
	return &once
}

type typeSchemasOnce struct {
	source  ToolkitTypeSchemaSource
	once    sync.Once
	schemas map[string]map[string]any
	err     error
}

func (s *typeSchemasOnce) ListToolkitTypeSchemas(ctx context.Context) (map[string]map[string]any, error) {
	s.once.Do(func() { s.schemas, s.err = s.source.ListToolkitTypeSchemas(ctx) })
	return s.schemas, s.err
}

type projectionOnce struct {
	ToolkitTypeProjection
	once  sync.Once
	types []ProjectedToolkitType
	err   error
}

func (p *projectionOnce) ProjectToolkitTypes(ctx context.Context) ([]ProjectedToolkitType, error) {
	p.once.Do(func() { p.types, p.err = p.ToolkitTypeProjection.ProjectToolkitTypes(ctx) })
	return p.types, p.err
}
