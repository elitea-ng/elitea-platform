package storage

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkitlaunch"
)

type startedToolkitReaderFunc func(objectids.ProjectID, objectids.UserID, objectids.ApplicationID) (StartedToolkit, bool, error)

func (f startedToolkitReaderFunc) ReadStartedToolkit(
	_ context.Context, _ ContentClaim, project objectids.ProjectID, actor objectids.UserID, application objectids.ApplicationID, _ objectids.ApplicationVersionID,
) (StartedToolkit, bool, error) {
	return f(project, actor, application)
}

// The worker reads a started toolkit on the route of a saved sub-agent: one
// toolkit, no model of its own, and the digest of the receipt. Nothing is stored,
// because the document has the settings of the toolkit.
func TestAStartedToolkitIsServedAsAnAgentWithOneToolkit(t *testing.T) {
	t.Parallel()
	definition := toolkitlaunch.Definition{
		ToolkitID: objectids.ToolkitIDFromTestNumber(7), Type: "jira", Name: "toolkit", Tools: []string{"get_issue"}, SettingsSHA256: "sha256:aa",
	}
	runnable, err := definition.Runnable(map[string]any{"url": "https://desk.invalid"}, nil)
	require.NoError(t, err)
	saved := 0
	source := currentApplicationVersionSourceFunc(func(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
		saved++
		return CurrentApplicationVersionRecord{}, ErrContentNotFound
	})
	serveWith := func(reader StartedToolkitReader) contentResult {
		service := nestedApplicationVersionService(t, agentRuntimeContextAuthorizerFunc(func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
			return RuntimeContextAuthorization{
				ResourceProjectID: objectids.ProjectIDFromTestNumber(90106), ActorID: objectids.UserIDFromTestNumber(11).String(), Initiator: runtimeContextInitiatorUser,
			}, nil
		}), source, newNestedVersionFreezer(t)).WithStartedToolkits(reader)
		server, err := NewNestedAgentRuntimeContentServerWithLimits(
			contentAuthorizerFunc(func(context.Context, ContentClaim) (ContentAuthorization, error) { return ContentAuthorization{}, nil }),
			contentStoreFunc(func(context.Context, string, string, string, string) (io.ReadCloser, error) { return nil, nil }),
			contentMaterializerFunc(func(context.Context, ContentAuthorization, []byte, int64) ([]byte, error) { return nil, nil }),
			&EliteaClientTokenService{}, service, 1024, 1)
		require.NoError(t, err)
		return serve(server, nestedApplicationVersionRawRequest(t, &x509.Certificate{}, make([]byte, sha256.Size),
			toolkitlaunch.ApplicationID(definition.ToolkitID).String(), definition.VersionID().String()))
	}
	digest := strings.Repeat("a", 64)
	response := serveWith(startedToolkitReaderFunc(func(project objectids.ProjectID, actor objectids.UserID, application objectids.ApplicationID) (StartedToolkit, bool, error) {
		require.Equal(t, objectids.ProjectIDFromTestNumber(90106), project)
		require.Equal(t, objectids.UserIDFromTestNumber(11), actor)
		require.Equal(t, toolkitlaunch.ApplicationID(definition.ToolkitID), application)
		return StartedToolkit{VersionDetails: runnable, DefinitionSHA256: digest}, true, nil
	}))
	require.Equal(t, codes.OK, response.Code)
	require.Zero(t, saved)
	var answer RuntimeApplicationVersionContext
	require.NoError(t, json.Unmarshal(response.Body, &answer))
	require.Equal(t, digest, answer.FrozenDefinitionSHA256)
	require.Equal(t, definition.VersionID(), answer.VersionID)
	var version struct {
		AgentType   string           `json:"agent_type"`
		LLMSettings map[string]any   `json:"llm_settings"`
		Tools       []map[string]any `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(answer.VersionDetails, &version))
	require.Equal(t, "agent", version.AgentType)
	require.Empty(t, version.LLMSettings)
	require.Len(t, version.Tools, 1)
	require.Equal(t, "jira", version.Tools[0]["type"])
	var fields map[string]any
	require.NoError(t, json.Unmarshal(answer.VersionDetails, &fields))
	for _, model := range []string{"model_reasoning", "model_context_limits", "supports_vision", "model_fallback"} {
		require.NotContains(t, fields, model)
	}

	// Changed or no longer allowed: not found, and no saved agent is looked for.
	response = serveWith(startedToolkitReaderFunc(func(objectids.ProjectID, objectids.UserID, objectids.ApplicationID) (StartedToolkit, bool, error) {
		return StartedToolkit{}, true, ErrContentNotFound
	}))
	require.Equal(t, codes.NotFound, response.Code)
	require.Zero(t, saved)
	// A store that does not answer is no "not found".
	response = serveWith(startedToolkitReaderFunc(func(objectids.ProjectID, objectids.UserID, objectids.ApplicationID) (StartedToolkit, bool, error) {
		return StartedToolkit{}, false, context.DeadlineExceeded
	}))
	require.Equal(t, codes.Unavailable, response.Code)
	// No started toolkit: a saved agent, as before.
	response = serveWith(startedToolkitReaderFunc(func(objectids.ProjectID, objectids.UserID, objectids.ApplicationID) (StartedToolkit, bool, error) {
		return StartedToolkit{}, false, nil
	}))
	require.Equal(t, codes.NotFound, response.Code)
	require.Equal(t, 1, saved)
}

type toolkitSettingsFunc func(configurationapp.CurrentToolkitSettingsRequest) (map[string]any, error)

func (f toolkitSettingsFunc) Resolve(_ context.Context, request configurationapp.CurrentToolkitSettingsRequest) (map[string]any, error) {
	return f(request)
}

// The credential of a started toolkit is looked for as the person of the run,
// whoever made the toolkit. When that person has none, the worker gets the
// toolkit with the reason, and no setting.
func TestAStartedToolkitUsesTheCredentialOfThePersonWhoRunsIt(t *testing.T) {
	t.Parallel()
	person := objectids.UserIDFromTestNumber(11)
	definition := toolkitlaunch.Definition{
		ToolkitID: objectids.ToolkitIDFromTestNumber(7), Type: "github", Name: "toolkit", Tools: []string{"get_issue"}, SettingsSHA256: "sha256:aa",
	}
	runnable, err := definition.Runnable(map[string]any{"github_configuration": map[string]any{"elitea_title": "mine", "private": true}}, nil)
	require.NoError(t, err)
	var asked []objectids.UserID
	freezer, err := agentexecutionapp.NewCurrentApplicationToolSnapshotService(
		toolkitSettingsFunc(func(request configurationapp.CurrentToolkitSettingsRequest) (map[string]any, error) {
			asked = append(asked, request.UserID)
			return nil, &configurationapp.CurrentToolkitSettingsValidationError{Violations: []configurationapp.CurrentToolkitSettingsViolation{
				{Field: "github_configuration", Code: configurationapp.CurrentToolkitConfigurationNotFoundCode},
			}}
		}),
		nestedVersionToolkitNameStub{result: "toolkit"}, &nestedVersionModelCatalogStub{},
		nestedVersionGuardrailStub{}, nestedVersionProjectContextStub{}, objectids.ProjectIDFromTestNumber(1),
	)
	require.NoError(t, err)
	frozen, err := freezer.FreezeCurrentApplicationVersion(t.Context(), agentexecutionapp.CurrentApplicationVersionFreezeRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(90106), ActorUserID: person, VersionDetails: runnable, Delegated: true, ModelOfCaller: true,
	})
	require.NoError(t, err)
	require.Equal(t, []objectids.UserID{person}, asked)
	var version struct {
		Tools []struct {
			Settings map[string]any `json:"settings"`
			Reason   string         `json:"unavailable_reason"`
		} `json:"tools"`
	}
	require.NoError(t, json.Unmarshal(frozen, &version))
	require.Len(t, version.Tools, 1)
	require.Equal(t, "toolkit.credential_unavailable", version.Tools[0].Reason)
	require.NotContains(t, version.Tools[0].Settings, "github_configuration")
}
