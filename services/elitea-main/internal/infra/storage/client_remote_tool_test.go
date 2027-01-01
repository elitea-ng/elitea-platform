package storage

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
)

type clientPolicyStub struct{ policy guardrails.Policy }

func (stub clientPolicyStub) ResolveCurrentAgentGuardrails(context.Context) (guardrails.Policy, error) {
	return stub.policy, nil
}

// The nested agent (3, 4) holds toolkit 9; the parent (1, 2) holds toolkit 7
// and the child.
const clientChildVersionDetails = `{
  "id": "00000000-0000-0000-0000-000000000004", "application_id": "00000000-0000-0000-0000-000000000003", "name": "Child", "status": "all", "agent_type": "agent",
  "instructions": "", "welcome_message": "", "llm_settings": {"model_name": "model"},
  "meta": {}, "conversation_starters": [], "pipeline_settings": {}, "author_id": "00000000-0000-0000-0000-000000000011",
  "tools": [
    {"id": "00000000-0000-0000-0000-000000000009", "type": "jira", "name": "jr", "toolkit_name": "jr", "description": "Jira",
     "author_id": "00000000-0000-0000-0000-000000000011", "settings": {"selected_tools": ["read_file"]},
     "meta": {}, "created_at": "2026-01-01T00:00:00Z",
     "author": null, "agent_type": null, "online": null, "icon_meta": null,
     "variables": [], "is_pinned": false, "indexes_count": null}
  ],
  "skills": [], "tags": [], "variables": []
}`

func clientRemoteToolService(t *testing.T, policy guardrails.Policy) *ClientApplicationVersionService {
	t.Helper()
	freezer, err := agentexecutionapp.NewCurrentApplicationToolSnapshotService(
		nestedVersionToolkitSettingsStub{result: clientCanarySettings()},
		nestedVersionToolkitNameStub{result: "gh"},
		&nestedVersionModelCatalogStub{},
		clientPolicyStub{policy: policy}, nestedVersionProjectContextStub{},
		objectids.ProjectIDFromTestNumber(1),
	)
	require.NoError(t, err)
	source := currentApplicationVersionSourceFunc(func(_ context.Context, _ objectids.ProjectID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
		switch {
		case applicationID == objectids.ApplicationIDFromTestNumber(1) && versionID == objectids.ApplicationVersionIDFromTestNumber(2):
			return CurrentApplicationVersionRecord{ApplicationID: objectids.ApplicationIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(2), VersionDetails: json.RawMessage(clientVersionStoredDetails)}, nil
		case applicationID == objectids.ApplicationIDFromTestNumber(3) && versionID == objectids.ApplicationVersionIDFromTestNumber(4):
			return CurrentApplicationVersionRecord{ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(4), VersionDetails: json.RawMessage(clientChildVersionDetails)}, nil
		}
		return CurrentApplicationVersionRecord{}, ErrContentNotFound
	})
	service, err := NewClientApplicationVersionService(source, freezer)
	require.NoError(t, err)
	return service.WithGuardrails(clientPolicyStub{policy: policy})
}

func clientRemoteToolRequest(mutate func(*RemoteToolAuthorization)) RemoteToolAuthorization {
	request := RemoteToolAuthorization{
		ProjectID: objectids.ProjectIDFromTestNumber(90106), ActorID: objectids.UserIDFromTestNumber(11), TurnApplicationID: objectids.ApplicationIDFromTestNumber(1), TurnVersionID: objectids.ApplicationVersionIDFromTestNumber(2),
		ApplicationID: objectids.ApplicationIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(2), ToolkitID: objectids.ToolkitIDFromTestNumber(7), ToolName: "read_file",
		ToolkitRef: ClientToolkitRef(ClientVersionIdentity{ProjectID: objectids.ProjectIDFromTestNumber(90106), ApplicationID: objectids.ApplicationIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(2)}, objectids.ToolkitIDFromTestNumber(7), "github"),
	}
	if mutate != nil {
		mutate(&request)
	}
	return request
}

// A remote call has the authority of a chat turn of the turn's agent: one of
// its toolkits, one of that toolkit's selected tools, nothing the guardrails
// block, through the reference the resolved version handed out.
func TestAuthorizeRemoteToolHasExactlyTheTurnsAuthority(t *testing.T) {
	t.Parallel()
	service := clientRemoteToolService(t, guardrails.Policy{})

	grant, err := service.AuthorizeRemoteTool(t.Context(), clientRemoteToolRequest(nil))
	require.NoError(t, err)
	require.Equal(t, "github", grant.ToolkitType)
	require.Equal(t, "gh", grant.ToolkitName)
	require.Nil(t, grant.Sensitive)
	// The model is the version's, as the freeze resolved it.
	require.NotEmpty(t, grant.LLMModel)

	for name, mutate := range map[string]func(*RemoteToolAuthorization){
		"a tool outside selected_tools": func(r *RemoteToolAuthorization) { r.ToolName = "create_file" },
		"a toolkit the agent does not have": func(r *RemoteToolAuthorization) {
			r.ToolkitID = objectids.ToolkitIDFromTestNumber(99)
			r.ToolkitRef = ClientToolkitRef(ClientVersionIdentity{ProjectID: objectids.ProjectIDFromTestNumber(90106), ApplicationID: objectids.ApplicationIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(2)}, objectids.ToolkitIDFromTestNumber(99), "github")
		},
		"a version the turn does not run": func(r *RemoteToolAuthorization) {
			r.TurnApplicationID, r.TurnVersionID = objectids.ApplicationIDFromTestNumber(5), objectids.ApplicationVersionIDFromTestNumber(6)
		},
		"a model turn": func(r *RemoteToolAuthorization) {
			r.TurnApplicationID, r.TurnVersionID = objectids.ApplicationIDFromTestNumber(0), objectids.ApplicationVersionIDFromTestNumber(0)
		},
		"a nested agent's toolkit named under the parent": func(r *RemoteToolAuthorization) {
			r.ToolkitID = objectids.ToolkitIDFromTestNumber(9)
			r.ToolkitRef = ClientToolkitRef(ClientVersionIdentity{ProjectID: objectids.ProjectIDFromTestNumber(90106), ApplicationID: objectids.ApplicationIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(2)}, objectids.ToolkitIDFromTestNumber(9), "jira")
		},
	} {
		_, err := service.AuthorizeRemoteTool(t.Context(), clientRemoteToolRequest(mutate))
		require.ErrorIs(t, err, ErrRemoteToolNotInAgent, name)
	}

	_, err = service.AuthorizeRemoteTool(t.Context(), clientRemoteToolRequest(func(r *RemoteToolAuthorization) {
		r.ToolkitRef = ClientToolkitRef(ClientVersionIdentity{ProjectID: objectids.ProjectIDFromTestNumber(90106), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(4)}, objectids.ToolkitIDFromTestNumber(7), "github")
	}))
	require.ErrorIs(t, err, ErrRemoteToolkitRefMismatch, "a reference from another version")
	_, err = service.AuthorizeRemoteTool(t.Context(), clientRemoteToolRequest(func(r *RemoteToolAuthorization) { r.ToolkitRef = "" }))
	require.ErrorIs(t, err, ErrRemoteToolkitRefMismatch)

	// A nested agent reachable from the turn's agent, named as the running
	// version, reaches ITS toolkits.
	grant, err = service.AuthorizeRemoteTool(t.Context(), clientRemoteToolRequest(func(r *RemoteToolAuthorization) {
		r.ApplicationID, r.VersionID, r.ToolkitID = objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(4), objectids.ToolkitIDFromTestNumber(9)
		r.ToolkitRef = ClientToolkitRef(ClientVersionIdentity{ProjectID: objectids.ProjectIDFromTestNumber(90106), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(4)}, objectids.ToolkitIDFromTestNumber(9), "jira")
	}))
	require.NoError(t, err)
	require.Equal(t, "jira", grant.ToolkitType)
}

func TestAuthorizeRemoteToolRefusesWhatTheFreezeDrops(t *testing.T) {
	t.Parallel()
	for name, policy := range map[string]guardrails.Policy{
		"blocked toolkit": guardrails.NewPolicy(guardrails.PolicyInput{BlockedToolkits: []string{"github"}}),
		"blocked tool":    guardrails.NewPolicy(guardrails.PolicyInput{BlockedTools: map[string][]string{"github": {"read_file"}}}),
	} {
		_, err := clientRemoteToolService(t, policy).AuthorizeRemoteTool(t.Context(), clientRemoteToolRequest(nil))
		require.ErrorIs(t, err, ErrRemoteToolBlocked, name)
	}
}

// The freeze strips a blocked name out of selected_tools; a selection emptied
// that way must not read as "every tool".
func TestAuthorizeRemoteToolKeepsTheSavedSelectionWhenTheFreezeEmptiesIt(t *testing.T) {
	t.Parallel()
	policy := guardrails.NewPolicy(guardrails.PolicyInput{BlockedTools: map[string][]string{"github": {"read_file"}}})
	_, err := clientRemoteToolService(t, policy).AuthorizeRemoteTool(t.Context(),
		clientRemoteToolRequest(func(r *RemoteToolAuthorization) { r.ToolName = "delete_repository" }))
	require.ErrorIs(t, err, ErrRemoteToolNotInAgent)
}

// selectionService resolves version (1, 2) whose github toolkit (7) is saved
// with savedSelection and whose settings resolve with frozenSettings'
// selected_tools, under policy.
func selectionService(t *testing.T, policy guardrails.Policy, savedSelection string, frozenSelection []any) *ClientApplicationVersionService {
	t.Helper()
	settings := clientCanarySettings()
	if frozenSelection == nil {
		delete(settings, "selected_tools")
	} else {
		settings["selected_tools"] = frozenSelection
	}
	freezer, err := agentexecutionapp.NewCurrentApplicationToolSnapshotService(
		nestedVersionToolkitSettingsStub{result: settings}, nestedVersionToolkitNameStub{result: "gh"},
		&nestedVersionModelCatalogStub{}, clientPolicyStub{policy: policy}, nestedVersionProjectContextStub{}, objectids.ProjectIDFromTestNumber(1),
	)
	require.NoError(t, err)
	const savedFixture = `"settings": {"selected_tools": ["read_file"]}`
	require.Contains(t, clientVersionStoredDetails, savedFixture)
	details := strings.Replace(clientVersionStoredDetails, savedFixture, `"settings": {"selected_tools": `+savedSelection+`}`, 1)
	service, err := NewClientApplicationVersionService(clientVersionSource(details), freezer)
	require.NoError(t, err)
	return service.WithGuardrails(clientPolicyStub{policy: policy})
}

// resolvedGithubSelection answers toolkit 7's selected_tools and all_tools in
// the desktop's resolved document, and whether the document has the toolkit.
func resolvedGithubSelection(t *testing.T, service *ClientApplicationVersionService) (selected []any, allTools any, found bool) {
	t.Helper()
	document, err := service.Resolve(t.Context(), objectids.ProjectIDFromTestNumber(90106), objectids.UserIDFromTestNumber(11), objectids.ApplicationIDFromTestNumber(1), objectids.ApplicationVersionIDFromTestNumber(2))
	require.NoError(t, err)
	var details struct {
		Tools []map[string]any `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(document.VersionDetails, &details))
	for _, tool := range details.Tools {
		if tool["kind"] == ClientToolKindRemoteToolkit && tool["id"] == objectids.ToolkitIDFromTestNumber(7).String() {
			names, _ := tool["selected_tools"].([]any)
			return names, tool["all_tools"], true
		}
	}
	return nil, nil, false
}

// The desktop's document and the remote call agree on a toolkit's selection:
// both use the frozen selection, and a toolkit whose selected tools are all
// blocked is in neither; a blocked tool is still refused as blocked.
func TestRemoteToolSelectionIsTheResolvedDocumentsSelection(t *testing.T) {
	t.Parallel()
	authorize := func(service *ClientApplicationVersionService, tool string) error {
		_, err := service.AuthorizeRemoteTool(t.Context(), clientRemoteToolRequest(func(r *RemoteToolAuthorization) { r.ToolName = tool }))
		return err
	}

	// Every selected tool blocked: the freeze leaves the toolkit out.
	emptied := selectionService(t, guardrails.NewPolicy(guardrails.PolicyInput{BlockedTools: map[string][]string{"github": {"read_file"}}}),
		`["read_file"]`, []any{"read_file"})
	_, _, found := resolvedGithubSelection(t, emptied)
	require.False(t, found, "a toolkit whose selected tools are all blocked offers nothing")
	require.ErrorIs(t, authorize(emptied, "read_file"), ErrRemoteToolBlocked)
	require.ErrorIs(t, authorize(emptied, "delete_repository"), ErrRemoteToolNotInAgent)

	// One of two selected tools blocked.
	partial := selectionService(t, guardrails.NewPolicy(guardrails.PolicyInput{BlockedTools: map[string][]string{"github": {"create_file"}}}),
		`["read_file", "create_file"]`, []any{"read_file", "create_file"})
	selected, allTools, found := resolvedGithubSelection(t, partial)
	require.True(t, found)
	require.Equal(t, []any{"read_file"}, selected)
	require.Equal(t, false, allTools)
	require.NoError(t, authorize(partial, "read_file"))
	require.ErrorIs(t, authorize(partial, "create_file"), ErrRemoteToolBlocked)
	require.ErrorIs(t, authorize(partial, "delete_repository"), ErrRemoteToolNotInAgent)

	// Nothing selected by the author: every tool, as the SDK reads it, except
	// what the guardrails block.
	every := selectionService(t, guardrails.NewPolicy(guardrails.PolicyInput{BlockedTools: map[string][]string{"github": {"create_file"}}}),
		`[]`, nil)
	selected, allTools, found = resolvedGithubSelection(t, every)
	require.True(t, found)
	require.Empty(t, selected)
	require.Equal(t, true, allTools)
	require.NoError(t, authorize(every, "delete_repository"))
	require.ErrorIs(t, authorize(every, "create_file"), ErrRemoteToolBlocked)
}

func TestAuthorizeRemoteToolMarksASensitiveTool(t *testing.T) {
	t.Parallel()
	policy := guardrails.NewPolicy(guardrails.PolicyInput{SensitiveTools: map[string][]string{"github": {"read_file"}}})
	grant, err := clientRemoteToolService(t, policy).AuthorizeRemoteTool(t.Context(), clientRemoteToolRequest(nil))
	require.NoError(t, err)
	require.NotNil(t, grant.Sensitive)
	require.Equal(t, "gh.read_file", grant.Sensitive.ActionLabel)
	require.Contains(t, grant.Sensitive.PolicyMessage, "gh.read_file")
}

func TestAuthorizeRemoteToolNeedsThePolicy(t *testing.T) {
	t.Parallel()
	service, err := NewClientApplicationVersionService(clientVersionSource(clientVersionStoredDetails), newClientVersionFreezer(t))
	require.NoError(t, err)
	_, err = service.AuthorizeRemoteTool(t.Context(), clientRemoteToolRequest(nil))
	require.ErrorIs(t, err, ErrContentUnavailable)
}

func TestFrozenRunModelKeepsOnlyTheRunsModelSettings(t *testing.T) {
	t.Parallel()
	model, settings := frozenRunModel(json.RawMessage(
		`{"llm_settings":{"model_name":"gpt-x","model_project_id":"00000000-0000-0000-0000-000000000001","temperature":0.3,"max_tokens":512,` +
			`"reasoning_effort":"low","openai_compatible":true,"max_tokens_auto":true}}`))
	require.Equal(t, "gpt-x", model)
	require.JSONEq(t, `{"temperature":0.3,"max_tokens":512,"reasoning_effort":"low"}`, string(settings))
	model, settings = frozenRunModel(json.RawMessage(`{"llm_settings":{"model_name":"m","temperature":7}}`))
	require.Equal(t, "m", model)
	require.Nil(t, settings)
}

func platformToolRequest(toolkitType string, mutate func(*RemoteToolAuthorization)) RemoteToolAuthorization {
	return clientRemoteToolRequest(func(r *RemoteToolAuthorization) {
		r.ToolkitID, r.ToolName = objectids.ToolkitIDFromTestNumber(0), "get_elitea_core_applications"
		r.ToolkitRef = ClientToolkitRef(ClientVersionIdentity{ProjectID: objectids.ProjectIDFromTestNumber(90106), ApplicationID: objectids.ApplicationIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(2)}, objectids.ToolkitIDFromTestNumber(0), toolkitType)
		if mutate != nil {
			mutate(r)
		}
	})
}

// A platform MCP server (toolkit id 0) is authorized from the frozen version
// exactly as a saved toolkit: the reference must name one builder of THIS
// version, the version must select it, and the guardrails apply (issue 1231).
func TestAuthorizeRemoteToolPlatformMCP(t *testing.T) {
	t.Parallel()
	service := clientRemoteToolService(t, guardrails.Policy{})
	grant, err := service.AuthorizeRemoteTool(t.Context(), platformToolRequest("mcp_elitea_internal_builder", nil))
	require.NoError(t, err)
	require.True(t, grant.PlatformMCP)
	require.Equal(t, "mcp_elitea_internal_builder", grant.ToolkitType)
	require.Equal(t, "Elitea Builder", grant.ToolkitName)
	require.Empty(t, grant.LLMModel, "no worker runs a platform tool, so no model is granted")

	// Another version's reference, or one for a type that is no builder.
	_, err = service.AuthorizeRemoteTool(t.Context(), platformToolRequest("mcp_elitea_internal_builder", func(r *RemoteToolAuthorization) {
		r.ToolkitRef = ClientToolkitRef(ClientVersionIdentity{ProjectID: objectids.ProjectIDFromTestNumber(90106), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(4)}, objectids.ToolkitIDFromTestNumber(0), "mcp_elitea_internal_builder")
	}))
	require.ErrorIs(t, err, ErrRemoteToolkitRefMismatch)
	_, err = service.AuthorizeRemoteTool(t.Context(), platformToolRequest("github", nil))
	require.ErrorIs(t, err, ErrRemoteToolkitRefMismatch)
	// A saved toolkit's reference under toolkit id 0.
	_, err = service.AuthorizeRemoteTool(t.Context(), platformToolRequest("", func(r *RemoteToolAuthorization) {
		r.ToolkitRef = ClientToolkitRef(ClientVersionIdentity{ProjectID: objectids.ProjectIDFromTestNumber(90106), ApplicationID: objectids.ApplicationIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(2)}, objectids.ToolkitIDFromTestNumber(7), "github")
	}))
	require.ErrorIs(t, err, ErrRemoteToolkitRefMismatch)

	// The child version selects no internal MCP: its builder reference is
	// valid for it, and still not in the agent.
	_, err = service.AuthorizeRemoteTool(t.Context(), platformToolRequest("", func(r *RemoteToolAuthorization) {
		r.ApplicationID, r.VersionID = objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(4)
		r.ToolkitRef = ClientToolkitRef(ClientVersionIdentity{ProjectID: objectids.ProjectIDFromTestNumber(90106), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(4)}, objectids.ToolkitIDFromTestNumber(0), "mcp_elitea_internal_builder")
	}))
	require.ErrorIs(t, err, ErrRemoteToolNotInAgent)

	for name, policy := range map[string]guardrails.Policy{
		"blocked builder": guardrails.NewPolicy(guardrails.PolicyInput{BlockedToolkits: []string{"mcp_elitea_internal_builder"}}),
		"blocked mcp":     guardrails.NewPolicy(guardrails.PolicyInput{BlockedToolkits: []string{"mcp"}}),
		"blocked tool": guardrails.NewPolicy(guardrails.PolicyInput{BlockedTools: map[string][]string{
			"mcp_elitea_internal_builder": {"get_elitea_core_applications"},
		}}),
	} {
		_, err := clientRemoteToolService(t, policy).AuthorizeRemoteTool(t.Context(), platformToolRequest("mcp_elitea_internal_builder", nil))
		require.ErrorIs(t, err, ErrRemoteToolBlocked, name)
	}
}
