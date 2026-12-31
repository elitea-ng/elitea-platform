package agentexecution

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
)

// A `web` toolkit as Main's resolver freezes it: the provider map and the
// platform default of the admin section.
func frozenWebSettings(platformDefault any, providers map[string]any) map[string]any {
	return map[string]any{
		"selected_tools":                   []any{"web_search", "web_fetch"},
		"providers":                        providers,
		"platform_default_search_provider": platformDefault,
		"direct_fetch_enabled":             true,
	}
}

func keyed() map[string]any { return map[string]any{"api_key": "{{secret.tavily}}"} }

func webModuleService(t *testing.T, resolved map[string]any, policy guardrails.Policy) (*CurrentApplicationToolSnapshotService, *currentAgentSettingsResolverStub) {
	t.Helper()
	settings := &currentAgentSettingsResolverStub{result: resolved}
	service, err := NewCurrentApplicationToolSnapshotService(settings, &currentAgentNameResolverStub{result: "docs"},
		currentAgentModelCatalogForTest(true), &currentAgentGuardrailStub{policy: policy}, &currentProjectContextStub{},
		objectids.ProjectIDFromTestNumber(1))
	require.NoError(t, err)
	return service, settings
}

func freezeWebModule(ctx context.Context, t *testing.T, service *CurrentApplicationToolSnapshotService, metaTools, tools, conversation string, governed bool) map[string]any {
	t.Helper()
	details := []byte(`{"id":"00000000-0000-0000-0000-000000000041","agent_type":"agent","llm_settings":{"model_name":"model"},"meta":{"internal_tools":` + metaTools + `},"tools":` + tools + `}`)
	request := CurrentApplicationVersionFreezeRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11),
		VersionDetails: details, GovernedRun: governed,
	}
	if conversation != "" {
		request.InternalTools = json.RawMessage(conversation)
	}
	frozen, err := service.FreezeCurrentApplicationVersion(ctx, request)
	require.NoError(t, err)
	version, err := decodeCurrentApplicationVersion(frozen)
	require.NoError(t, err)
	return version
}

func webToolsOf(version map[string]any) []map[string]any {
	var out []map[string]any
	for _, raw := range version["tools"].([]any) {
		if tool := raw.(map[string]any); tool["type"] == "web" {
			out = append(out, tool)
		}
	}
	return out
}

func TestWebSearchModuleFromTheConversationFreezesOneWebToolkitWithTwoTools(t *testing.T) {
	service, settings := webModuleService(t, frozenWebSettings("tavily", map[string]any{"tavily": keyed()}), guardrails.Policy{})
	version := freezeWebModule(context.Background(), t, service, `[]`, `[]`, `["web_search"]`, false)

	tools := webToolsOf(version)
	require.Len(t, tools, 1)
	require.Equal(t, "web_search", tools[0]["toolkit_name"])
	require.Equal(t, webSearchToolkitID(objectids.ProjectIDFromTestNumber(7)).String(), tools[0]["id"])
	require.Equal(t, []any{"web_search", "web_fetch"}, tools[0]["settings"].(map[string]any)["selected_tools"])
	require.NotContains(t, tools[0], FrozenToolkitUnavailableReasonKey)
	require.NotContains(t, tools[0]["settings"], "default_search_provider", "the platform default is usable, so it is the one used")
	require.Len(t, settings.requests, 1)
	require.Equal(t, "web", settings.requests[0].ToolkitType)
	require.Equal(t, configurationapp.CurrentToolkitSettingsReferenceMode, settings.requests[0].Mode)
	require.Equal(t, []any{"web_search", "web_fetch"}, settings.requests[0].Settings["selected_tools"], "never crawl or map")
}

func TestWebSearchModuleFromTheAgentVersionIsRemovedFromItsOwnList(t *testing.T) {
	service, _ := webModuleService(t, frozenWebSettings("tavily", map[string]any{"tavily": keyed()}), guardrails.Policy{})
	version := freezeWebModule(context.Background(), t, service, `["planner","web_search"]`, `[]`, "", false)

	require.Len(t, webToolsOf(version), 1)
	require.Equal(t, []any{"planner"}, version["meta"].(map[string]any)["internal_tools"],
		"the worker must never receive the name as an internal tool")
}

func TestWebSearchModuleOffByDefault(t *testing.T) {
	service, settings := webModuleService(t, frozenWebSettings("tavily", map[string]any{"tavily": keyed()}), guardrails.Policy{})
	version := freezeWebModule(context.Background(), t, service, `["planner"]`, `[]`, `["attachments"]`, false)

	require.Empty(t, webToolsOf(version))
	require.Empty(t, settings.requests)
}

func TestWebSearchModuleIsNotAddedWhenAWebOrTavilyToolkitIsAttached(t *testing.T) {
	for _, attached := range []string{"web", "tavily"} {
		t.Run(attached, func(t *testing.T) {
			service, settings := webModuleService(t, frozenWebSettings("tavily", map[string]any{"tavily": keyed()}), guardrails.Policy{})
			tools := `[{"id":"00000000-0000-0000-0000-000000000019","type":"` + attached + `","name":"Mine","description":"d",
"author_id":"00000000-0000-0000-0000-000000000011","settings":{"selected_tools":["web_search"]},"meta":{},"is_pinned":false}]`
			version := freezeWebModule(context.Background(), t, service, `["web_search"]`, tools, `["web_search"]`, false)

			all := version["tools"].([]any)
			require.Len(t, all, 1, "one set of search tools")
			require.Equal(t, "00000000-0000-0000-0000-000000000019", all[0].(map[string]any)["id"])
			require.Len(t, settings.requests, 1, "only the attached toolkit was resolved")
		})
	}
}

func TestWebSearchModuleIsLeftOutByTheGuardrails(t *testing.T) {
	blocked := guardrails.NewPolicy(guardrails.PolicyInput{BlockedToolkits: []string{"web"}})
	service, settings := webModuleService(t, frozenWebSettings("tavily", map[string]any{"tavily": keyed()}), blocked)
	require.Empty(t, webToolsOf(freezeWebModule(context.Background(), t, service, `["web_search"]`, `[]`, "", false)))
	require.Empty(t, settings.requests)

	both := guardrails.NewPolicy(guardrails.PolicyInput{BlockedTools: map[string][]string{"web": {"web_search", "web_fetch"}}})
	service, _ = webModuleService(t, frozenWebSettings("tavily", map[string]any{"tavily": keyed()}), both)
	require.Empty(t, webToolsOf(freezeWebModule(context.Background(), t, service, `["web_search"]`, `[]`, "", false)),
		"an empty selection would mean the toolkit's default tools, so no toolkit at all")

	one := guardrails.NewPolicy(guardrails.PolicyInput{BlockedTools: map[string][]string{"web": {"web_fetch"}}})
	service, settings = webModuleService(t, frozenWebSettings("tavily", map[string]any{"tavily": keyed()}), one)
	tools := webToolsOf(freezeWebModule(context.Background(), t, service, `["web_search"]`, `[]`, "", false))
	require.Len(t, tools, 1)
	require.Equal(t, []any{"web_search"}, settings.requests[0].Settings["selected_tools"])
}

func TestWebSearchModuleWithoutAUsableProviderRunsTheTurnWithANotice(t *testing.T) {
	cases := map[string]map[string]any{
		"no provider enabled":          frozenWebSettings(nil, map[string]any{}),
		"enabled provider without key": frozenWebSettings("tavily", map[string]any{"tavily": map[string]any{}}),
	}
	for name, resolved := range cases {
		t.Run(name, func(t *testing.T) {
			service, _ := webModuleService(t, resolved, guardrails.Policy{})
			version := freezeWebModule(context.Background(), t, service, `["web_search"]`, `[]`, "", false)

			tools := webToolsOf(version)
			require.Len(t, tools, 1)
			require.Equal(t, FrozenToolkitCredentialUnavailable, tools[0][FrozenToolkitUnavailableReasonKey])
			require.Equal(t, "web_search", tools[0]["toolkit_name"])
			require.Equal(t, map[string]any{}, tools[0]["settings"], "nothing reaches the worker for a left-out entry")
		})
	}
}

func TestWebSearchModuleNamesAUsableProviderWhenThePlatformDefaultIsNot(t *testing.T) {
	providers := map[string]any{"brave": map[string]any{"api_key": "{{secret.brave}}"}}
	service, _ := webModuleService(t, frozenWebSettings("tavily", providers), guardrails.Policy{})
	tools := webToolsOf(freezeWebModule(context.Background(), t, service, `["web_search"]`, `[]`, "", false))
	require.Len(t, tools, 1)
	require.Equal(t, "brave", tools[0]["settings"].(map[string]any)["default_search_provider"])

	instant := map[string]any{"ddg_instant": map[string]any{}}
	service, _ = webModuleService(t, frozenWebSettings(nil, instant), guardrails.Policy{})
	tools = webToolsOf(freezeWebModule(context.Background(), t, service, `["web_search"]`, `[]`, "", false))
	require.Equal(t, "ddg_instant", tools[0]["settings"].(map[string]any)["default_search_provider"])
}

func TestWebSearchModuleIsNotGrantedToGovernedRunsOrDesktopDefinitions(t *testing.T) {
	service, settings := webModuleService(t, frozenWebSettings("tavily", map[string]any{"tavily": keyed()}), guardrails.Policy{})
	governed := freezeWebModule(context.Background(), t, service, `["web_search"]`, `[]`, "", true)
	require.Empty(t, webToolsOf(governed))
	desktop := freezeWebModule(WithoutWebSearchModule(context.Background()), t, service, `["web_search"]`, `[]`, "", false)
	require.Empty(t, webToolsOf(desktop))
	require.Equal(t, []any{}, desktop["meta"].(map[string]any)["internal_tools"], "the name is still removed")
	require.Empty(t, settings.requests)
}

func TestWebSearchModuleNeverReachesTheWorkerAsAnInternalTool(t *testing.T) {
	encoded, err := currentRuntimeInternalTools(json.RawMessage(`["planner","web_search","planner"]`))
	require.NoError(t, err)
	require.JSONEq(t, `["planner"]`, string(encoded))
}

type webTypeGateStub struct {
	allowed bool
	err     error
	asked   []objectids.ProjectID
}

func (g *webTypeGateStub) WebToolkitTypeAllowed(_ context.Context, project objectids.ProjectID) (bool, error) {
	g.asked = append(g.asked, project)
	return g.allowed, g.err
}

// A platform or project that does not allow the `web` toolkit type has no
// module: the run still starts, the entry is left out under its own name so the
// notice can say why, nothing reaches the worker, and no provider setting is
// read. An unreadable policy leaves it out too; an allowing one freezes it.
func TestWebSearchModuleFollowsTheToolkitTypePolicy(t *testing.T) {
	cases := map[string]struct {
		gate     *webTypeGateStub
		wantName string
		wantLeft bool
	}{
		"allowed":     {&webTypeGateStub{allowed: true}, "web_search", false},
		"not allowed": {&webTypeGateStub{allowed: false}, "web_search_not_allowed", true},
		"unreadable":  {&webTypeGateStub{err: errors.New("down")}, "web_search_not_allowed", true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			service, settings := webModuleService(t, frozenWebSettings("tavily", map[string]any{"tavily": keyed()}), guardrails.Policy{})
			service = service.WithWebToolkitTypeGate(tc.gate)
			version := freezeWebModule(context.Background(), t, service, `["web_search"]`, `[]`, "", false)

			tools := webToolsOf(version)
			require.Len(t, tools, 1)
			require.Equal(t, tc.wantName, tools[0]["toolkit_name"])
			require.Equal(t, []objectids.ProjectID{objectids.ProjectIDFromTestNumber(7)}, tc.gate.asked)
			if tc.wantLeft {
				require.Equal(t, FrozenToolkitCredentialUnavailable, tools[0][FrozenToolkitUnavailableReasonKey])
				require.Equal(t, map[string]any{}, tools[0]["settings"])
				require.Empty(t, settings.requests, "a type that is not allowed reads no provider settings")
			} else {
				require.Nil(t, tools[0][FrozenToolkitUnavailableReasonKey])
			}
		})
	}
}

// A module that is off asks no policy, and a gate does not lift a guardrail.
func TestWebSearchModuleOffAsksNoToolkitTypePolicy(t *testing.T) {
	gate := &webTypeGateStub{allowed: false}
	service, _ := webModuleService(t, frozenWebSettings("tavily", map[string]any{"tavily": keyed()}), guardrails.Policy{})
	service = service.WithWebToolkitTypeGate(gate)
	version := freezeWebModule(context.Background(), t, service, `[]`, `[]`, "", false)
	require.Empty(t, webToolsOf(version))
	require.Empty(t, gate.asked)
}
