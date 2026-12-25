package runtimecomposition

// Provider toolkit schemas for the agent run (#3992).
//
// The actor-visible overlay of the run's schema catalogue was the pre-built
// MCP servers alone, so a provider toolkit type (`wikis_query`,
// `inventory_search`) resolved to no schema and the run dropped it as
// `toolkit_schema_unavailable`, before the worker could run it through the
// provider bridge. The overlay now also asks the provider hub projection the
// type catalogue serves (v2toolkits.ProviderToolkitTypeProperties): the same
// admission posture, the same properties.

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	v2toolkits "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

// providerToolkitPropertiesFunc reads one provider type's projected properties.
type providerToolkitPropertiesFunc func(context.Context, string) (map[string]any, bool, error)

// currentProviderToolkitSchemas answers the provider hub's projected types.
type currentProviderToolkitSchemas struct {
	properties providerToolkitPropertiesFunc
}

func newCurrentProviderToolkitSchemas(pool *pgxpool.Pool) currentProviderToolkitSchemas {
	return currentProviderToolkitSchemas{properties: func(ctx context.Context, toolkitType string) (map[string]any, bool, error) {
		return v2toolkits.ProviderToolkitTypeProperties(ctx, pool, toolkitType)
	}}
}

func (s currentProviderToolkitSchemas) FindCurrentActorVisibleToolkitSchema(
	ctx context.Context,
	projectID objectids.ProjectID,
	userID objectids.UserID,
	toolkitType string,
) (configurationapp.CurrentToolkitSchema, bool, error) {
	if ctx == nil || !projectID.Valid() || !userID.Valid() || !validCurrentToolkitSchemaIdentifier(toolkitType) {
		return configurationapp.CurrentToolkitSchema{}, false, ErrCurrentToolkitSchemaLookupInvalid
	}
	if err := ctx.Err(); err != nil {
		return configurationapp.CurrentToolkitSchema{}, false, err
	}
	if s.properties == nil {
		return configurationapp.CurrentToolkitSchema{}, false, nil
	}
	properties, found, err := s.properties(ctx, toolkitType)
	if err != nil || !found {
		return configurationapp.CurrentToolkitSchema{}, false, err
	}
	return configurationapp.CurrentToolkitSchema{Properties: properties}, true, nil
}

// chainedToolkitSchemaSources asks each source in order; the first that finds
// the type answers. An error stops the lookup: a source that cannot be read
// is never skipped in favour of a later one.
type chainedToolkitSchemaSources []CurrentActorVisibleToolkitSchemaSource

func (c chainedToolkitSchemaSources) FindCurrentActorVisibleToolkitSchema(
	ctx context.Context,
	projectID objectids.ProjectID,
	userID objectids.UserID,
	toolkitType string,
) (configurationapp.CurrentToolkitSchema, bool, error) {
	for _, source := range c {
		schema, found, err := source.FindCurrentActorVisibleToolkitSchema(ctx, projectID, userID, toolkitType)
		if err != nil || found {
			return schema, found, err
		}
	}
	return configurationapp.CurrentToolkitSchema{}, false, nil
}

var (
	_ CurrentActorVisibleToolkitSchemaSource = currentProviderToolkitSchemas{}
	_ CurrentActorVisibleToolkitSchemaSource = chainedToolkitSchemaSources{}
)
