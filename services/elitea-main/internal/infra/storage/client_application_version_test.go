package storage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

// The canary values. Each is something a toolkit or a version can hold that a
// desktop must never receive. The test asserts each one is in the FROZEN
// document first, so its absence from the response is the projection's doing
// and not a fixture that never carried it.
const (
	clientCanaryPlaintext       = "sk-canary-plaintext-6f1d"
	clientCanaryConfigPlaintext = "sk-canary-configuration-91ab"
	clientCanarySecretName      = "canary_toolkit_secret"
	clientCanaryVariableSecret  = "canary_variable_secret"
	clientCanaryInstruction     = "canary_instruction_secret"
)

const clientVersionStoredDetails = `{
  "id": "00000000-0000-0000-0000-000000000002",
  "application_id": "00000000-0000-0000-0000-000000000001",
  "name": "Desktop",
  "status": "all",
  "agent_type": "agent",
  "instructions": "Use {{secret.` + clientCanaryInstruction + `}} carefully.",
  "welcome_message": "",
  "llm_settings": {"model_name": "model"},
  "meta": {"internal_tools": ["internal_mcp"]},
  "conversation_starters": [],
  "pipeline_settings": {},
  "author_id": "00000000-0000-0000-0000-000000000011",
  "tools": [
    {"id": "00000000-0000-0000-0000-000000000007", "type": "github", "name": "gh", "toolkit_name": "gh", "description": "GitHub",
     "author_id": "00000000-0000-0000-0000-000000000011", "settings": {"selected_tools": ["read_file"]},
     "meta": {"oauth": "` + clientCanaryPlaintext + `"}, "created_at": "2026-01-01T00:00:00Z",
     "author": null, "agent_type": null, "online": null, "icon_meta": null,
     "variables": [], "is_pinned": false, "indexes_count": null},
    {"id": "00000000-0000-0000-0000-000000000008", "type": "application", "name": "Child", "toolkit_name": "Child", "description": "child",
     "author_id": "00000000-0000-0000-0000-000000000011", "settings": {"application_id": "00000000-0000-0000-0000-000000000003", "application_version_id": "00000000-0000-0000-0000-000000000004"},
     "meta": {}, "created_at": "2026-01-01T00:00:00Z", "author": null, "agent_type": "agent",
     "online": null, "icon_meta": null, "variables": [], "is_pinned": false, "indexes_count": null}
  ],
  "skills": [{"skill_id": "00000000-0000-0000-0000-000000000001", "skill_version_id": "00000000-0000-0000-0000-000000000002", "name": "s", "description": "d", "version_name": "base", "icon_meta": null, "instructions": "skill text"}],
  "tags": [],
  "variables": [{"name": "token", "value": "{{secret.` + clientCanaryVariableSecret + `}}"}]
}`

// clientCanarySettings is what the shared freeze's settings resolver hands
// back in reference mode: a sealed secret reference, an EXPANDED configuration
// (marker and all) and, deliberately, a plaintext value in a field the
// resolver does not know to be secret.
func clientCanarySettings() map[string]any {
	return map[string]any{
		"selected_tools": []any{"read_file"},
		"repository":     clientCanaryPlaintext,
		"access_token":   "{{secret." + clientCanarySecretName + "}}",
		"github_configuration": map[string]any{
			configurationapp.CurrentFrozenConfigurationMarker: true,
			"configuration_project_id":                        1,
			"token":                                           clientCanaryConfigPlaintext,
		},
	}
}

func newClientVersionFreezer(t *testing.T) agentexecutionapp.CurrentApplicationVersionFreezer {
	t.Helper()
	freezer, err := agentexecutionapp.NewCurrentApplicationToolSnapshotService(
		nestedVersionToolkitSettingsStub{result: clientCanarySettings()},
		nestedVersionToolkitNameStub{result: "gh"},
		&nestedVersionModelCatalogStub{},
		nestedVersionGuardrailStub{}, nestedVersionProjectContextStub{},
		objectids.ProjectIDFromTestNumber(1),
	)
	require.NoError(t, err)
	return freezer
}

func clientVersionSource(details string) CurrentApplicationVersionSource {
	return currentApplicationVersionSourceFunc(func(_ context.Context, _ objectids.ProjectID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
		if applicationID != objectids.ApplicationIDFromTestNumber(1) || versionID != objectids.ApplicationVersionIDFromTestNumber(2) {
			return CurrentApplicationVersionRecord{}, ErrContentNotFound
		}
		return CurrentApplicationVersionRecord{
			ApplicationID: objectids.ApplicationIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(2), VersionDetails: json.RawMessage(details),
		}, nil
	})
}

func TestClientApplicationVersionCarriesNoSecretMaterial(t *testing.T) {
	t.Parallel()
	freezer := newClientVersionFreezer(t)

	// The fixture check: the shared freeze really does put every canary in
	// the document it hands both routes.
	frozen, err := freezer.FreezeCurrentApplicationVersion(t.Context(),
		agentexecutionapp.CurrentApplicationVersionFreezeRequest{
			ProjectID: objectids.ProjectIDFromTestNumber(90106), ActorUserID: objectids.UserIDFromTestNumber(11), VersionDetails: json.RawMessage(clientVersionStoredDetails),
		})
	require.NoError(t, err)
	for _, canary := range []string{
		clientCanaryPlaintext, clientCanaryConfigPlaintext, clientCanarySecretName,
		clientCanaryVariableSecret, clientCanaryInstruction, configurationapp.CurrentFrozenConfigurationMarker,
	} {
		require.Contains(t, string(frozen), canary, "the fixture must carry %s into the freeze", canary)
	}

	service, err := NewClientApplicationVersionService(clientVersionSource(clientVersionStoredDetails), freezer)
	require.NoError(t, err)
	resolved, err := service.Resolve(t.Context(), objectids.ProjectIDFromTestNumber(90106), objectids.UserIDFromTestNumber(11), objectids.ApplicationIDFromTestNumber(1), objectids.ApplicationVersionIDFromTestNumber(2))
	require.NoError(t, err)
	encoded, err := json.Marshal(resolved)
	require.NoError(t, err)
	for _, canary := range []string{
		clientCanaryPlaintext, clientCanaryConfigPlaintext, clientCanarySecretName,
		clientCanaryVariableSecret, clientCanaryInstruction, configurationapp.CurrentFrozenConfigurationMarker,
		"{{secret.",
	} {
		require.NotContains(t, string(encoded), canary)
	}

	require.Equal(t, ClientApplicationVersionSchemaVersion, resolved.SchemaVersion)
	require.Equal(t, objectids.ProjectIDFromTestNumber(90106), resolved.ProjectID)
	require.Regexp(t, `^[0-9a-f]{64}$`, resolved.DefinitionSHA256)
	var details map[string]any
	require.NoError(t, json.Unmarshal(resolved.VersionDetails, &details))
	require.Equal(t, "Use [secret withheld] carefully.", details["instructions"])
	// Every replaced reference is named, so the desktop can decide to run
	// this agent in the cloud instead.
	require.Equal(t, []string{"/instructions", "/variables/0/value"}, resolved.WithheldSecrets)
	require.Equal(t, "[secret withheld]", details["variables"].([]any)[0].(map[string]any)["value"])
	require.Len(t, details["skills"], 1, "frozen skills travel")

	tools := details["tools"].([]any)
	kinds := map[string]map[string]any{}
	for _, raw := range tools {
		tool := raw.(map[string]any)
		kinds[tool["kind"].(string)] = tool
		require.NotContains(t, tool, "settings")
		require.NotContains(t, tool, "meta")
	}
	toolkit := kinds[ClientToolKindRemoteToolkit]
	require.NotNil(t, toolkit)
	require.Equal(t, objectids.ToolkitIDFromTestNumber(7).String(), toolkit["id"])
	require.Equal(t, []any{"read_file"}, toolkit["selected_tools"])
	ref := toolkit["toolkit_ref"].(map[string]any)
	require.Equal(t, objectids.ToolkitIDFromTestNumber(7).String(), ref["toolkit_id"])
	require.Equal(t, objectids.ProjectIDFromTestNumber(90106).String(), ref["project_id"])
	require.Equal(t, ClientToolkitRef(ClientVersionIdentity{ProjectID: objectids.ProjectIDFromTestNumber(90106), ApplicationID: objectids.ApplicationIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(2)}, objectids.ToolkitIDFromTestNumber(7), "github"), ref["ref"])

	child := kinds[ClientToolKindApplication]
	require.NotNil(t, child)
	require.Equal(t, objectids.ApplicationIDFromTestNumber(3).String(), child["application_id"])
	require.Equal(t, objectids.ApplicationVersionIDFromTestNumber(4).String(), child["application_version_id"])

	platform := kinds[ClientToolKindPlatformMCP]
	require.NotNil(t, platform, "the internal MCP the version selects is named, not materialized")
	require.True(t, strings.HasPrefix(platform["server_name"].(string), "mcp_elitea_internal_"))
}

func TestClientToolkitRefIsStableAndScoped(t *testing.T) {
	t.Parallel()
	at := func(project, application, version uint64) ClientVersionIdentity {
		return ClientVersionIdentity{ProjectID: objectids.ProjectIDFromTestNumber(project), ApplicationID: objectids.ApplicationIDFromTestNumber(application), VersionID: objectids.ApplicationVersionIDFromTestNumber(version)}
	}
	ref := ClientToolkitRef(at(1, 2, 3), objectids.ToolkitIDFromTestNumber(7), "github")
	require.Regexp(t, `^tkr1_[0-9a-f]{32}$`, ref)
	require.Equal(t, ref, ClientToolkitRef(at(1, 2, 3), objectids.ToolkitIDFromTestNumber(7), "github"))
	require.NotEqual(t, ref, ClientToolkitRef(at(2, 2, 3), objectids.ToolkitIDFromTestNumber(7), "github"))
	require.NotEqual(t, ref, ClientToolkitRef(at(1, 9, 3), objectids.ToolkitIDFromTestNumber(7), "github"), "the agent is part of the binding")
	require.NotEqual(t, ref, ClientToolkitRef(at(1, 2, 9), objectids.ToolkitIDFromTestNumber(7), "github"), "the version is part of the binding")
	require.NotEqual(t, ref, ClientToolkitRef(at(1, 2, 3), objectids.ToolkitIDFromTestNumber(8), "github"))
	require.NotEqual(t, ref, ClientToolkitRef(at(1, 2, 3), objectids.ToolkitIDFromTestNumber(7), "gitlab"))
}

type clientVersionFailingFreezer struct{ err error }

func (f clientVersionFailingFreezer) FreezeCurrentApplicationVersion(
	context.Context, agentexecutionapp.CurrentApplicationVersionFreezeRequest,
) (json.RawMessage, error) {
	return nil, f.err
}

func TestClientApplicationVersionErrorTaxonomy(t *testing.T) {
	t.Parallel()
	source := clientVersionSource(clientVersionStoredDetails)

	service, err := NewClientApplicationVersionService(source, newClientVersionFreezer(t))
	require.NoError(t, err)
	_, err = service.Resolve(t.Context(), objectids.ProjectIDFromTestNumber(90106), objectids.UserIDFromTestNumber(11), objectids.ApplicationIDFromTestNumber(1), objectids.ApplicationVersionIDFromTestNumber(99))
	require.ErrorIs(t, err, ErrContentNotFound)
	_, err = service.Resolve(t.Context(), objectids.ProjectIDFromTestNumber(90106), objectids.UserIDFromTestNumber(11), objectids.ApplicationIDFromTestNumber(0), objectids.ApplicationVersionIDFromTestNumber(2))
	require.ErrorIs(t, err, ErrContentNotFound)

	refused := agentexecutionapp.UnsupportedCurrentAgentStart("a tool entry has no settings object")
	service, err = NewClientApplicationVersionService(source, clientVersionFailingFreezer{err: refused})
	require.NoError(t, err)
	_, err = service.Resolve(t.Context(), objectids.ProjectIDFromTestNumber(90106), objectids.UserIDFromTestNumber(11), objectids.ApplicationIDFromTestNumber(1), objectids.ApplicationVersionIDFromTestNumber(2))
	require.ErrorIs(t, err, ErrClientApplicationVersionUnresolvable)

	// A refusal whose cause is a dependency fault is a 503, not a 422: the
	// version is fine, the vault or the database is not.
	dependency := errors.Join(agentexecutionapp.ErrUnsupportedCurrentAgentStart, configurationapp.ErrCurrentToolkitSettingsDependency)
	service, err = NewClientApplicationVersionService(source, clientVersionFailingFreezer{err: dependency})
	require.NoError(t, err)
	_, err = service.Resolve(t.Context(), objectids.ProjectIDFromTestNumber(90106), objectids.UserIDFromTestNumber(11), objectids.ApplicationIDFromTestNumber(1), objectids.ApplicationVersionIDFromTestNumber(2))
	require.ErrorIs(t, err, ErrContentUnavailable)

	service, err = NewClientApplicationVersionService(source, clientVersionFailingFreezer{err: errors.New("catalogue down")})
	require.NoError(t, err)
	_, err = service.Resolve(t.Context(), objectids.ProjectIDFromTestNumber(90106), objectids.UserIDFromTestNumber(11), objectids.ApplicationIDFromTestNumber(1), objectids.ApplicationVersionIDFromTestNumber(2))
	require.ErrorIs(t, err, ErrContentUnavailable)

	_, err = NewClientApplicationVersionService(nil, newClientVersionFreezer(t))
	require.Error(t, err)
	_, err = NewClientApplicationVersionService(source, nil)
	require.Error(t, err)
}

func TestProjectClientApplicationVersionRefusesAToolItCannotName(t *testing.T) {
	t.Parallel()
	identity := ClientVersionIdentity{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(2), VersionID: objectids.ApplicationVersionIDFromTestNumber(3)}
	_, _, err := ProjectClientApplicationVersion(identity, json.RawMessage(`{"tools":[{"type":"github","settings":{}}]}`), nil)
	require.Error(t, err, "a toolkit with no id has no reference to give")
	_, _, err = ProjectClientApplicationVersion(identity, json.RawMessage(`{"tools":{}}`), nil)
	require.Error(t, err)
	_, _, err = ProjectClientApplicationVersion(ClientVersionIdentity{}, json.RawMessage(`{"tools":[]}`), nil)
	require.Error(t, err)
}

func TestProjectClientApplicationVersionNamesEveryWithheldSecret(t *testing.T) {
	t.Parallel()
	_, withheld, err := ProjectClientApplicationVersion(ClientVersionIdentity{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(2), VersionID: objectids.ApplicationVersionIDFromTestNumber(3)},
		json.RawMessage(`{"tools":[],"instructions":"plain","meta":{"a/b":"{{ secret.x }}","list":["{{secret.y}}","ok"]}}`), nil)
	require.NoError(t, err)
	require.Equal(t, []string{"/meta/a~1b", "/meta/list/0"}, withheld)
	_, withheld, err = ProjectClientApplicationVersion(ClientVersionIdentity{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(2), VersionID: objectids.ApplicationVersionIDFromTestNumber(3)},
		json.RawMessage(`{"tools":[]}`), nil)
	require.NoError(t, err)
	require.NotNil(t, withheld, "never null on the wire")
	require.Empty(t, withheld)
}

// A platform MCP server is projected with a toolkit_ref (toolkit id 0,
// domain-separated by its type) and the frozen selection, so the desktop can
// call it through executeRemoteToolkitTool (issue 1231). The saved toolkit's
// projection is unchanged.
func TestClientApplicationVersionAddressesPlatformMCPThroughARef(t *testing.T) {
	t.Parallel()
	service, err := NewClientApplicationVersionService(clientVersionSource(clientVersionStoredDetails), newClientVersionFreezer(t))
	require.NoError(t, err)
	resolved, err := service.Resolve(t.Context(), objectids.ProjectIDFromTestNumber(90106), objectids.UserIDFromTestNumber(11), objectids.ApplicationIDFromTestNumber(1), objectids.ApplicationVersionIDFromTestNumber(2))
	require.NoError(t, err)
	var details map[string]any
	require.NoError(t, json.Unmarshal(resolved.VersionDetails, &details))
	identity := ClientVersionIdentity{ProjectID: objectids.ProjectIDFromTestNumber(90106), ApplicationID: objectids.ApplicationIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(2)}
	refs := map[string]bool{}
	platforms := 0
	for _, raw := range details["tools"].([]any) {
		tool := raw.(map[string]any)
		switch tool["kind"] {
		case ClientToolKindPlatformMCP:
			platforms++
			serverName := tool["server_name"].(string)
			require.Equal(t, tool["type"], serverName)
			ref := tool["toolkit_ref"].(map[string]any)
			require.Nil(t, ref["toolkit_id"])
			require.Equal(t, objectids.ProjectIDFromTestNumber(90106).String(), ref["project_id"])
			require.Equal(t, ClientToolkitRef(identity, objectids.ToolkitIDFromTestNumber(0), serverName), ref["ref"])
			require.Equal(t, []any{}, tool["selected_tools"])
			require.Equal(t, true, tool["all_tools"], "a cloud turn's internal MCP has every tool of the category")
			require.False(t, refs[ref["ref"].(string)], "each server has its own reference")
			refs[ref["ref"].(string)] = true
		case ClientToolKindRemoteToolkit:
			require.Equal(t, []any{"read_file"}, tool["selected_tools"])
			require.Equal(t, false, tool["all_tools"])
			require.Equal(t, objectids.ToolkitIDFromTestNumber(7).String(), tool["toolkit_ref"].(map[string]any)["toolkit_id"])
		}
	}
	require.Equal(t, 1, platforms, "internal_mcp selects the unified Elitea Builder server")
	require.True(t, refs[ClientToolkitRef(identity, objectids.ToolkitIDFromTestNumber(0), "mcp_elitea_internal_builder")])
}

// The Web search module is made up when a cloud run starts. A desktop reaches a
// cloud toolkit only through the toolkits saved in the version, so its
// definition must hold neither the made-up toolkit nor the module's name, and
// the same freeze for a cloud run (no marker) must hold the toolkit: the first
// half is what the desktop path adds, the second shows the test would see it.
func TestClientApplicationVersionHasNoWebSearchModuleToolkit(t *testing.T) {
	t.Parallel()
	details := strings.Replace(clientVersionStoredDetails, `["internal_mcp"]`, `["web_search"]`, 1)
	require.NotEqual(t, clientVersionStoredDetails, details)
	freezer := newClientVersionFreezer(t)
	request := agentexecutionapp.CurrentApplicationVersionFreezeRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(90106), ActorUserID: objectids.UserIDFromTestNumber(11), VersionDetails: json.RawMessage(details),
	}
	cloud, err := freezer.FreezeCurrentApplicationVersion(t.Context(), request)
	require.NoError(t, err)
	require.Contains(t, string(cloud), `"type":"web"`, "a cloud run gets the module's toolkit")

	service, err := NewClientApplicationVersionService(clientVersionSource(details), freezer)
	require.NoError(t, err)
	resolved, err := service.Resolve(t.Context(), objectids.ProjectIDFromTestNumber(90106), objectids.UserIDFromTestNumber(11), objectids.ApplicationIDFromTestNumber(1), objectids.ApplicationVersionIDFromTestNumber(2))
	require.NoError(t, err)
	encoded := string(resolved.VersionDetails)
	require.NotContains(t, encoded, `"type":"web"`)
	require.NotContains(t, encoded, "web_search")
}
