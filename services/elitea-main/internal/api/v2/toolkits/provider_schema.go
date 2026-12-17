package toolkits

// The settings schema of a provider toolkit type, for the agent run (#3992).
//
// An agent run freezes each attached toolkit's settings against its type's
// schema (application/configurations' settings resolver, through
// runtimecomposition's schema catalogue). That catalogue knew the pinned SDK
// types and the pre-built MCP servers, but not the toolkit types an admitted
// provider projects (DeepWiki's `wikis_query`, Inventory's `inventory_search`):
// a run dropped them as `toolkit_schema_unavailable` before the worker could
// run them through the provider bridge.
//
// This answers from the SAME projection the type catalogue serves, under the
// same admission posture, so the run and the catalogue cannot disagree about
// which provider types exist or what their settings declare.

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ProviderToolkitTypeProperties answers the projected settings `properties`
// of an admitted provider's toolkit type, or found=false when no admitted
// provider projects it. An unreadable admission plane is an error.
func ProviderToolkitTypeProperties(
	ctx context.Context,
	pool *pgxpool.Pool,
	toolkitType string,
) (map[string]any, bool, error) {
	return projectedProperties(ctx, newProviderHubProjection(pool), toolkitType)
}

func projectedProperties(
	ctx context.Context,
	projection *providerHubProjection,
	toolkitType string,
) (map[string]any, bool, error) {
	projected, err := projection.ProjectToolkitTypes(ctx)
	if err != nil {
		return nil, false, err
	}
	for _, entry := range projected {
		if entry.Type != toolkitType {
			continue
		}
		properties, ok := entry.Schema["properties"].(map[string]any)
		if !ok {
			return nil, false, nil
		}
		return properties, true, nil
	}
	return nil, false, nil
}
