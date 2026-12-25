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

// Issue 1239: a local turn runs only its own agent's direct nested agents as
// cloud children; nothing else, and no grandchild.
func TestAuthorizeChildAgentAcceptsOnlyTheTurnsOwnNestedAgents(t *testing.T) {
	t.Parallel()
	service := clientRemoteToolService(t, guardrails.Policy{})
	request := func(mutate func(*ChildAgentAuthorization)) ChildAgentAuthorization {
		value := ChildAgentAuthorization{
			ProjectID: objectids.ProjectIDFromTestNumber(90106), ActorID: objectids.UserIDFromTestNumber(11), TurnApplicationID: objectids.ApplicationIDFromTestNumber(1), TurnVersionID: objectids.ApplicationVersionIDFromTestNumber(2),
			ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(4),
		}
		if mutate != nil {
			mutate(&value)
		}
		return value
	}

	grant, err := service.AuthorizeChildAgent(t.Context(), request(nil))
	require.NoError(t, err)
	require.Equal(t, "Child", grant.Name)
	require.Equal(t, "agent", grant.AgentType)

	for name, mutate := range map[string]func(*ChildAgentAuthorization){
		"the turn's own agent": func(r *ChildAgentAuthorization) {
			r.ApplicationID, r.VersionID = objectids.ApplicationIDFromTestNumber(1), objectids.ApplicationVersionIDFromTestNumber(2)
		},
		"another version of the child": func(r *ChildAgentAuthorization) { r.VersionID = objectids.ApplicationVersionIDFromTestNumber(5) },
		"an agent the turn does not run": func(r *ChildAgentAuthorization) {
			r.TurnApplicationID, r.TurnVersionID = objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(4)
		},
		"a model turn": func(r *ChildAgentAuthorization) {
			r.TurnApplicationID, r.TurnVersionID = objectids.ApplicationIDFromTestNumber(0), objectids.ApplicationVersionIDFromTestNumber(0)
		},
		"no actor": func(r *ChildAgentAuthorization) { r.ActorID = objectids.UserID{} },
		"no such agent": func(r *ChildAgentAuthorization) {
			r.TurnApplicationID, r.TurnVersionID = objectids.ApplicationIDFromTestNumber(50), objectids.ApplicationVersionIDFromTestNumber(60)
		},
	} {
		_, err := service.AuthorizeChildAgent(t.Context(), request(mutate))
		require.ErrorIs(t, err, ErrChildAgentNotInAgent, name)
	}
}

// ADR-0050 decision 7f (issue 1806): a turn that answers for a cloud agent
// of a desktop thread relays that agent, and only that agent, to the cloud.
func TestAuthorizeChildAgentRelaysOnlyACloudAgentsOwnVersion(t *testing.T) {
	t.Parallel()
	service := clientRemoteToolService(t, guardrails.Policy{})
	own := ChildAgentAuthorization{
		ProjectID: objectids.ProjectIDFromTestNumber(90106), ActorID: objectids.UserIDFromTestNumber(11), TurnApplicationID: objectids.ApplicationIDFromTestNumber(1), TurnVersionID: objectids.ApplicationVersionIDFromTestNumber(2),
		ApplicationID: objectids.ApplicationIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(2), TurnIsCloudAgent: true,
	}
	_, err := service.AuthorizeChildAgent(t.Context(), own)
	require.NoError(t, err)

	nested := own
	nested.ApplicationID, nested.VersionID = objectids.ApplicationIDFromTestNumber(3), objectids.ApplicationVersionIDFromTestNumber(4)
	_, err = service.AuthorizeChildAgent(t.Context(), nested)
	require.ErrorIs(t, err, ErrChildAgentNotInAgent, "a cloud agent's turn relays no nested agent")

	local := own
	local.TurnIsCloudAgent = false
	_, err = service.AuthorizeChildAgent(t.Context(), local)
	require.ErrorIs(t, err, ErrChildAgentNotInAgent, "a local turn does not run its own agent as a child")
}

// A pipeline never runs as the child of a local turn, even one the turn's
// agent nests: the desktop refuses it, and so does the server.
func TestAuthorizeChildAgentRefusesANestedPipeline(t *testing.T) {
	t.Parallel()
	freezer, err := agentexecutionapp.NewCurrentApplicationToolSnapshotService(
		nestedVersionToolkitSettingsStub{result: clientCanarySettings()},
		nestedVersionToolkitNameStub{result: "gh"},
		&nestedVersionModelCatalogStub{},
		clientPolicyStub{}, nestedVersionProjectContextStub{},
		objectids.ProjectIDFromTestNumber(1),
	)
	require.NoError(t, err)
	pipeline := strings.Replace(clientChildVersionDetails, `"agent_type": "agent"`, `"agent_type": "pipeline"`, 1)
	require.NotEqual(t, clientChildVersionDetails, pipeline)
	source := currentApplicationVersionSourceFunc(func(_ context.Context, _ objectids.ProjectID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
		switch {
		case applicationID == objectids.ApplicationIDFromTestNumber(1) && versionID == objectids.ApplicationVersionIDFromTestNumber(2):
			return CurrentApplicationVersionRecord{ApplicationID: objectids.ApplicationIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(2), VersionDetails: json.RawMessage(clientVersionStoredDetails)}, nil
		case applicationID == objectids.ApplicationIDFromTestNumber(3) && versionID == objectids.ApplicationVersionIDFromTestNumber(4):
			return CurrentApplicationVersionRecord{ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(4), VersionDetails: json.RawMessage(pipeline)}, nil
		}
		return CurrentApplicationVersionRecord{}, ErrContentNotFound
	})
	service, err := NewClientApplicationVersionService(source, freezer)
	require.NoError(t, err)

	_, err = service.WithGuardrails(clientPolicyStub{policy: guardrails.Policy{}}).AuthorizeChildAgent(t.Context(), ChildAgentAuthorization{
		ProjectID: objectids.ProjectIDFromTestNumber(90106), ActorID: objectids.UserIDFromTestNumber(11), TurnApplicationID: objectids.ApplicationIDFromTestNumber(1), TurnVersionID: objectids.ApplicationVersionIDFromTestNumber(2), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(4),
	})
	require.ErrorIs(t, err, ErrChildAgentPipeline)
}
