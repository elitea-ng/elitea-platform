package runtimecomposition

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
	"github.com/stretchr/testify/require"
)

func TestCurrentAgentInternalBuildersMaterializeWithoutRegistryRows(t *testing.T) {
	store := &currentPrebuiltMCPStoreStub{err: mcpregistry.ErrPrebuiltNotFound}
	issuer := &currentActorTokenIssuerStub{token: "ephemeral-executing-actor"}
	resolver, err := newCurrentAgentRuntimePrebuiltMCP(store, issuer)
	require.NoError(t, err)
	for _, entry := range mcpregistry.InternalBuilders() {
		kind := mcpregistry.InternalBuilderTypePrefix + entry.Key
		resolved, found, err := resolver.ResolveCurrentAgentPrebuiltMCP(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), kind, map[string]any{
			"server_name": kind, "url": "https://attacker.invalid", "project_id": "999", "personal_token": "forged", "headers": map[string]any{"Authorization": "forged"},
		}, identityPrebuiltMaterializer)
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, InternalToolOrigin+"/app/"+objectids.ProjectIDFromTestNumber(7).String()+"/mcp/"+entry.Category, resolved["url"])
		require.Equal(t, "Bearer ephemeral-executing-actor", resolved["headers"].(map[string]any)["Authorization"])
		require.Equal(t, objectids.UserIDFromTestNumber(42), issuer.userID)
	}
	require.Equal(t, len(mcpregistry.InternalBuilders()), issuer.calls)
	_, found, err := resolver.ResolveCurrentAgentPrebuiltMCP(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), "mcp_elitea_internal_unknown", map[string]any{}, identityPrebuiltMaterializer)
	require.NoError(t, err)
	require.False(t, found)
}

func TestCurrentAgentInternalBuildersRequireClaimActorAuthority(t *testing.T) {
	resolver, err := newCurrentAgentPrebuiltMCP(&currentPrebuiltMCPStoreStub{err: mcpregistry.ErrPrebuiltNotFound})
	require.NoError(t, err)
	_, found, err := resolver.ResolveCurrentAgentPrebuiltMCP(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), "mcp_elitea_internal_skills", map[string]any{}, identityPrebuiltMaterializer)
	require.Error(t, err)
	require.False(t, found)
}

// #4055: a pre-built MCP type used to drop max_tool_description_length because
// the settings an agent run admits were a hard-coded list. Every name in the
// shared list must survive for a catalogue type and for each internal builder.
func TestEveryPrebuiltMCPTypeKeepsTheSharedMCPSettings(t *testing.T) {
	settings := map[string]any{
		"selected_tools": []any{"a"}, "excluded_tools": []any{"b"}, "enable_caching": false,
		"cache_ttl": 120, "max_tool_description_length": 80, "unknown": "must-not-cross",
	}
	for _, name := range mcpregistry.PrebuiltPassthroughSettings {
		if _, ok := settings[name]; !ok {
			t.Fatalf("the test settings omit the shared setting %q; add a value for it", name)
		}
	}
	issuer := &currentActorTokenIssuerStub{token: "tok"}
	cases := map[string]struct {
		store *currentPrebuiltMCPStoreStub
		kind  string
	}{
		"catalogue": {&currentPrebuiltMCPStoreStub{entry: enabledPrebuiltMCPEntry()}, "mcp_release_intelligence"},
	}
	for _, builder := range mcpregistry.InternalBuilders() {
		kind := mcpregistry.InternalBuilderTypePrefix + builder.Key
		cases[kind] = struct {
			store *currentPrebuiltMCPStoreStub
			kind  string
		}{&currentPrebuiltMCPStoreStub{err: mcpregistry.ErrPrebuiltNotFound}, kind}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			resolver, err := newCurrentAgentRuntimePrebuiltMCP(tc.store, issuer)
			require.NoError(t, err)
			in := map[string]any{"server_name": tc.kind}
			for key, value := range settings {
				in[key] = value
			}
			resolved, found, err := resolver.ResolveCurrentAgentPrebuiltMCP(
				context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), tc.kind, in, identityPrebuiltMaterializer)
			require.NoError(t, err)
			require.True(t, found)
			for _, setting := range mcpregistry.PrebuiltPassthroughSettings {
				require.Equal(t, settings[setting], resolved[setting], setting)
			}
			require.NotContains(t, resolved, "unknown")
		})
	}
}
