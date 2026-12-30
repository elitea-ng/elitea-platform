package configurations

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// WebSearchModuleTools are the two tools the Web search module gives a chat or
// an agent: never crawl or map, which cost more and are opt-in on a toolkit.
var WebSearchModuleTools = []string{"web_search", "web_fetch"}

// WebSearchProviderUsable reports whether one search provider can serve a call
// with the data its configuration holds: a keyless provider always can, one
// that needs a key only when the configuration carries one. data is the
// configuration's stored or frozen data; no value of it is read beyond that.
func WebSearchProviderUsable(id string, data map[string]any) bool {
	for _, provider := range webSearchProviders {
		if provider.ID != id {
			continue
		}
		if provider.Keyless {
			return true
		}
		key, _ := data["api_key"].(string)
		return key != ""
	}
	return false
}

// ModuleSearchProvider is the provider the Web search module searches with:
// the platform's default when it is usable, else the first usable provider the
// worker picks by itself, else a degraded one (instant answers). "" when none
// is usable, which is the "no search provider is connected" answer.
func ModuleSearchProvider(platformDefault string, usable func(id string) bool) string {
	if platformDefault != "" && usable(platformDefault) {
		return platformDefault
	}
	for _, degraded := range []bool{false, true} {
		for _, provider := range webSearchProviders {
			if provider.Degraded == degraded && usable(provider.ID) {
				return provider.ID
			}
		}
	}
	return ""
}

// WebSearchConnected reports whether a project can run a web search: the
// platform enables a provider, and the project's own configuration or a shared
// one of the public project supplies its key where it needs one. It answers
// yes or no; it never says which provider or which configuration.
func WebSearchConnected(ctx context.Context, source CurrentWebProviderSource, projectID objectids.ProjectID) (bool, error) {
	if source == nil || !projectID.Valid() {
		return false, nil
	}
	policy, err := source.WebProviderPolicy(ctx)
	if err != nil {
		return false, err
	}
	usable := map[string]bool{}
	for _, provider := range webSearchProviders {
		if !policy.enabled(provider.ID) {
			continue
		}
		if provider.Keyless {
			usable[provider.ID] = true
			continue
		}
		configuration, found, err := findWebProviderConfiguration(ctx, source, projectID, provider)
		if err != nil {
			return false, err
		}
		if found && !IsRetiredConfigurationType(configuration.Type) && configuration.Type == provider.ConfigurationType {
			usable[provider.ID] = WebSearchProviderUsable(provider.ID, configuration.Data)
		}
	}
	platformDefault := ""
	if policy.enabled(policy.DefaultSearchProvider) {
		platformDefault = policy.DefaultSearchProvider
	}
	return ModuleSearchProvider(platformDefault, func(id string) bool { return usable[id] }) != "", nil
}

// ProjectWebSearch answers the capabilities read: can this project run a web
// search. Without a project (the deployment's own answer) it asks about the
// public project, the one whose shared configurations serve every project.
type ProjectWebSearch struct{ source CurrentWebProviderSource }

// NewProjectWebSearch builds the answer over the source the web toolkits are
// resolved from, so the module's switch and the run read one set of rules.
func NewProjectWebSearch(source CurrentWebProviderSource) (*ProjectWebSearch, error) {
	if source == nil {
		return nil, errors.New("a web provider source is required")
	}
	return &ProjectWebSearch{source: source}, nil
}

// ProjectWebSearchConnected is WebSearchConnected for one project, or for the
// public project when projectID is the zero value.
func (p *ProjectWebSearch) ProjectWebSearchConnected(ctx context.Context, projectID objectids.ProjectID) (bool, error) {
	if !projectID.Valid() {
		var err error
		if projectID, err = p.source.PublicProjectID(ctx); err != nil {
			return false, err
		}
	}
	return WebSearchConnected(ctx, p.source, projectID)
}

// WebSearchToolkitTypeAllowed reports whether the platform and the project
// allow the `web` toolkit type, which the Web search module is made of. It is
// the rule the toolkit list applies to a toolkit of that type.
func WebSearchToolkitTypeAllowed(ctx context.Context, source CurrentWebProviderSource, projectID objectids.ProjectID) (bool, error) {
	if source == nil {
		return false, nil
	}
	return source.ToolkitTypeAllowed(ctx, projectID, WebToolkitType)
}

// ProjectWebToolkitAllowed is WebSearchToolkitTypeAllowed for one project, or
// for the public project when projectID is the zero value.
func (p *ProjectWebSearch) ProjectWebToolkitAllowed(ctx context.Context, projectID objectids.ProjectID) (bool, error) {
	if !projectID.Valid() {
		var err error
		if projectID, err = p.source.PublicProjectID(ctx); err != nil {
			return false, err
		}
	}
	return WebSearchToolkitTypeAllowed(ctx, p.source, projectID)
}
