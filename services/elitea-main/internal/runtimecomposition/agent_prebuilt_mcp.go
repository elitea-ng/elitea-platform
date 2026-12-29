package runtimecomposition

import (
	"context"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/url"
	"strings"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
)

type currentPrebuiltMCPStore interface {
	Lookup(context.Context, string) (mcpregistry.PrebuiltServer, error)
}

// currentAgentPrebuiltMCP exposes enabled fixed HTTP definitions to agent execution.
type currentAgentPrebuiltMCP struct {
	store          currentPrebuiltMCPStore
	internalOrigin string
	actorTokens    currentActorTokenIssuer
}

// currentActorTokenIssuer mints a short-lived `run` token of the actor for
// the internal MCP toolkit's bearer (issue 2961). It never signs a stored
// row again.
type currentActorTokenIssuer interface {
	MintActorToken(context.Context, objectids.UserID) (string, error)
}

type currentAgentToolkitSettingsResolver struct {
	inner    agentexecutionapp.CurrentAgentToolkitSettingsResolver
	prebuilt *currentAgentPrebuiltMCP
}

func newCurrentAgentPrebuiltMCP(
	store currentPrebuiltMCPStore,
) (*currentAgentPrebuiltMCP, error) {
	if store == nil {
		return nil, errors.New("current agent prebuilt MCP store is required")
	}
	return &currentAgentPrebuiltMCP{store: store}, nil
}

// InternalToolOrigin is the origin of every internal MCP builder URL handed
// to the worker: `https://internal-tools.elitea.invalid/app/{project}/mcp/{scope}`.
// It is a NAME, not an address (.invalid never resolves): the worker routes an
// endpoint on it to elitea.runtime.v1.InternalToolService over its platform
// gRPC channel (#1359 U5), and an HTTP client that tried it would fail to
// resolve rather than reach anything. It replaced
// ELITEA_RUNTIME_CURRENT_MAIN_BASE_URL. A catalogue entry whose server_url
// names this origin with {project_id} is trusted as internal, as one naming
// that variable's origin was.
const InternalToolOrigin = "https://internal-tools.elitea.invalid"

func newCurrentAgentRuntimePrebuiltMCP(
	store currentPrebuiltMCPStore,
	actorTokens currentActorTokenIssuer,
) (*currentAgentPrebuiltMCP, error) {
	resolver, err := newCurrentAgentPrebuiltMCP(store)
	if err != nil {
		return nil, err
	}
	if actorTokens == nil {
		return nil, errors.New("current agent actor token issuer is required")
	}
	resolver.internalOrigin = InternalToolOrigin
	resolver.actorTokens = actorTokens
	return resolver, nil
}

func (resolver currentAgentToolkitSettingsResolver) Resolve(
	ctx context.Context,
	request configurationapp.CurrentToolkitSettingsRequest,
) (map[string]any, error) {
	if resolver.inner == nil {
		return nil, errors.New("current agent toolkit settings resolver is required")
	}
	settings, err := resolver.inner.Resolve(ctx, request)
	if err != nil || settings == nil {
		return settings, err
	}
	if request.ToolkitType != "mcp_config" &&
		!mcpregistry.IsPrebuiltToolkitType(request.ToolkitType) {
		return settings, nil
	}
	if resolver.prebuilt == nil {
		return nil, errors.New("current agent prebuilt MCP resolver is required")
	}
	return resolver.prebuilt.selectSettings(ctx, request.ToolkitType, settings)
}

func (source *currentAgentPrebuiltMCP) FindCurrentActorVisibleToolkitSchema(
	ctx context.Context,
	projectID objectids.ProjectID,
	userID objectids.UserID,
	toolkitType string,
) (configurationapp.CurrentToolkitSchema, bool, error) {
	if ctx == nil || !projectID.Valid() || !userID.Valid() ||
		!validCurrentToolkitSchemaIdentifier(toolkitType) {
		return configurationapp.CurrentToolkitSchema{}, false, ErrCurrentToolkitSchemaLookupInvalid
	}
	if err := ctx.Err(); err != nil {
		return configurationapp.CurrentToolkitSchema{}, false, err
	}
	if source == nil || source.store == nil {
		return configurationapp.CurrentToolkitSchema{}, false, ErrCurrentDynamicToolkitSchemasUnavailable
	}
	if !mcpregistry.IsPrebuiltToolkitType(toolkitType) {
		return configurationapp.CurrentToolkitSchema{}, false, nil
	}
	entry, err := source.store.Lookup(ctx, toolkitType)
	if errors.Is(err, mcpregistry.ErrPrebuiltNotFound) || (err == nil && !entry.Enabled) {
		return configurationapp.CurrentToolkitSchema{}, false, nil
	}
	if err != nil {
		return configurationapp.CurrentToolkitSchema{}, false, err
	}
	properties, err := mcpregistry.PrebuiltConfigProperties(entry.ConfigSchema)
	if err != nil {
		return configurationapp.CurrentToolkitSchema{}, false, err
	}
	// client_secret is a reserved parameter name, so the operator's schema
	// never declares it; the toolkit's own value is still a secret (#4043).
	properties = withMCPSecretSettings(toolkitType, properties)
	return configurationapp.CurrentToolkitSchema{Properties: properties}, true, nil
}

func (source *currentAgentPrebuiltMCP) ResolveCurrentAgentPrebuiltMCP(
	ctx context.Context,
	projectID objectids.ProjectID,
	actorID objectids.UserID,
	toolkitType string,
	settings map[string]any,
	materialize func(map[string]any) (map[string]any, error),
) (map[string]any, bool, error) {
	if ctx == nil || !validCurrentToolkitSchemaIdentifier(toolkitType) || settings == nil || materialize == nil {
		return nil, false, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if source == nil || source.store == nil {
		return nil, false, ErrCurrentDynamicToolkitSchemasUnavailable
	}

	lookup := toolkitType
	if toolkitType == "mcp_config" {
		serverName, ok := settings["server_name"].(string)
		if !ok || !validCurrentToolkitSchemaIdentifier(serverName) {
			return nil, false, nil
		}
		lookup = serverName
	} else if !mcpregistry.IsPrebuiltToolkitType(toolkitType) {
		return nil, false, nil
	}

	entry, err := source.lookupRuntimePrebuilt(ctx, lookup)
	if errors.Is(err, mcpregistry.ErrPrebuiltNotFound) || (err == nil && !entry.Enabled) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	parameterNames, err := mcpregistry.PrebuiltParameterNames(entry)
	if err != nil {
		return nil, false, err
	}
	admitted, err := selectPrebuiltSettings(entry, settings)
	if err != nil {
		return nil, false, err
	}
	parameters := admitted
	if len(parameterNames) > 0 {
		parameters, err = materialize(admitted)
		if err != nil {
			return nil, false, err
		}
	}
	if source.trustedInternalMCP(entry, projectID) {
		parameters["project_id"] = projectID.String()
		if prebuiltTemplateUses(entry, "personal_token") {
			if !actorID.Valid() || source.actorTokens == nil {
				return nil, false, errors.New("current agent internal MCP actor token issuer is unavailable")
			}
			token, issueErr := source.actorTokens.MintActorToken(ctx, actorID)
			if issueErr != nil {
				return nil, false, fmt.Errorf("issue current agent internal MCP actor token: %w", issueErr)
			}
			parameters["personal_token"] = token
		}
	}
	endpoint, fixedHeaders, err := mcpregistry.MaterializePrebuiltTemplates(entry, parameters)
	if err != nil {
		return nil, false, err
	}

	resolved := map[string]any{
		"server_name": entry.Key,
		"url":         endpoint,
		"ssl_verify":  true,
	}
	if entry.TimeoutSeconds > 0 {
		resolved["timeout"] = entry.TimeoutSeconds
	}
	if len(fixedHeaders) > 0 {
		headers := make(map[string]any, len(fixedHeaders))
		for name, value := range fixedHeaders {
			headers[name] = value
		}
		resolved["headers"] = headers
	}
	for _, name := range mcpregistry.PrebuiltPassthroughSettings {
		if value, ok := parameters[name]; ok {
			resolved[name] = value
		}
	}
	return resolved, true, nil
}

func (source *currentAgentPrebuiltMCP) trustedInternalMCP(
	entry mcpregistry.PrebuiltServer,
	projectID objectids.ProjectID,
) bool {
	if source == nil || source.internalOrigin == "" || !projectID.Valid() ||
		!strings.Contains(entry.ServerURL, "{project_id}") {
		return false
	}
	probe := strings.ReplaceAll(entry.ServerURL, "{project_id}", projectID.String())
	parsed, err := url.Parse(probe)
	if err != nil || strings.ToLower(parsed.Scheme+"://"+parsed.Host) != source.internalOrigin {
		return false
	}
	prefix := "/app/" + projectID.String() + "/mcp/"
	return strings.HasPrefix(parsed.Path, prefix) && len(parsed.Path) > len(prefix)
}

func prebuiltTemplateUses(entry mcpregistry.PrebuiltServer, name string) bool {
	token := "{" + name + "}"
	if strings.Contains(entry.ServerURL, token) {
		return true
	}
	for _, value := range entry.Headers {
		if strings.Contains(value, token) {
			return true
		}
	}
	return false
}

func (source *currentAgentPrebuiltMCP) selectSettings(
	ctx context.Context,
	toolkitType string,
	settings map[string]any,
) (map[string]any, error) {
	lookup, ok := prebuiltLookup(toolkitType, settings)
	if !ok {
		return nil, mcpregistry.ErrPrebuiltNotFound
	}
	entry, err := source.store.Lookup(ctx, lookup)
	if err != nil {
		return nil, err
	}
	if !entry.Enabled {
		return nil, mcpregistry.ErrPrebuiltNotFound
	}
	return selectPrebuiltSettings(entry, settings)
}

func prebuiltLookup(toolkitType string, settings map[string]any) (string, bool) {
	if toolkitType == "mcp_config" {
		serverName, ok := settings["server_name"].(string)
		return serverName, ok && validCurrentToolkitSchemaIdentifier(serverName)
	}
	return toolkitType, mcpregistry.IsPrebuiltToolkitType(toolkitType)
}

func selectPrebuiltSettings(
	entry mcpregistry.PrebuiltServer,
	settings map[string]any,
) (map[string]any, error) {
	names, err := mcpregistry.PrebuiltParameterNames(entry)
	if err != nil {
		return nil, err
	}
	names = append(names, "server_name")
	names = append(names, mcpregistry.PrebuiltPassthroughSettings...)
	selected := make(map[string]any, len(names))
	for _, name := range names {
		if value, ok := settings[name]; ok {
			selected[name] = value
		}
	}
	return selected, nil
}

var _ CurrentActorVisibleToolkitSchemaSource = (*currentAgentPrebuiltMCP)(nil)
var _ agentexecutionapp.CurrentAgentToolkitSettingsResolver = currentAgentToolkitSettingsResolver{}

func (source *currentAgentPrebuiltMCP) lookupRuntimePrebuilt(ctx context.Context, toolkitType string) (mcpregistry.PrebuiltServer, error) {
	if builder, ok := mcpregistry.InternalBuilderForType(toolkitType); ok {
		if source.internalOrigin == "" || source.actorTokens == nil {
			return mcpregistry.PrebuiltServer{}, errors.New("internal MCP runtime authority is unavailable")
		}
		return mcpregistry.PrebuiltServer{Key: toolkitType, DisplayName: builder.Name, Enabled: true,
			ServerURL: source.internalOrigin + "/app/{project_id}/mcp/" + builder.Category,
			Headers:   map[string]string{"Authorization": "Bearer {personal_token}"}, TimeoutSeconds: 300}, nil
	}
	return source.store.Lookup(ctx, toolkitType)
}

// PrebuiltDestinations is the address a secret of a toolkit of this type is
// sent to: the server address of its catalogue entry. An address whose host is
// a template placeholder names no host, and neither does a type with no entry.
func (source *currentAgentPrebuiltMCP) PrebuiltDestinations(ctx context.Context, toolkitType string, settings map[string]any) ([]string, error) {
	if source == nil || source.store == nil {
		return nil, nil
	}
	lookup := toolkitType
	if toolkitType == "mcp_config" {
		serverName, ok := settings["server_name"].(string)
		if !ok || !validCurrentToolkitSchemaIdentifier(serverName) {
			return nil, nil
		}
		lookup = serverName
	} else if !mcpregistry.IsPrebuiltToolkitType(toolkitType) {
		return nil, nil
	}
	entry, err := source.lookupRuntimePrebuilt(ctx, lookup)
	if errors.Is(err, mcpregistry.ErrPrebuiltNotFound) || (err == nil && !entry.Enabled) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	parsed, parseErr := url.Parse(entry.ServerURL)
	if parseErr != nil || parsed.Host == "" || strings.ContainsAny(parsed.Host, "{}") ||
		(parsed.Scheme != "https" && parsed.Scheme != "http") {
		return nil, nil
	}
	return []string{parsed.Scheme + "://" + parsed.Host}, nil
}
