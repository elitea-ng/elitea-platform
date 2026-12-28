package storage

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type applicationDataClassStub struct {
	classes []string
	calls   [][2]string
}

func (s *applicationDataClassStub) AgentDataClasses(_ context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) ([]string, error) {
	s.calls = append(s.calls, [2]string{projectID.String(), applicationID.String()})
	return s.classes, nil
}

func dataClassVersionService(t *testing.T) *RuntimeApplicationVersionService {
	t.Helper()
	source := currentApplicationVersionSourceFunc(func(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
		return CurrentApplicationVersionRecord{
			ApplicationID: objectids.ApplicationIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(2), VersionDetails: json.RawMessage(nestedVersionStoredDetails),
		}, nil
	})
	authorizer := agentRuntimeContextAuthorizerFunc(func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
		return RuntimeContextAuthorization{ResourceProjectID: objectids.ProjectIDFromTestNumber(90106), ActorID: "00000000-0000-0000-0000-000000000011", Initiator: runtimeContextInitiatorUser}, nil
	})
	return nestedApplicationVersionService(t, authorizer, source, newNestedVersionFreezer(t))
}

// ADR-0044 decision 3: a served child carries its declared data classes,
// read for the claim's project, so the worker narrows the delegation to
// them; a child that declares none keeps the envelope unchanged.
func TestNestedApplicationVersionCarriesTheChildsDataClasses(t *testing.T) {
	t.Parallel()
	classes := &applicationDataClassStub{classes: []string{"PII", "finance.restricted"}}
	service := dataClassVersionService(t).WithDataClasses(classes)
	value, err := service.Resolve(context.Background(), ContentClaim{ExecutionID: "execution-1"}, objectids.ApplicationIDFromTestNumber(1), objectids.ApplicationVersionIDFromTestNumber(2))
	require.NoError(t, err)
	require.Equal(t, []string{"pii", "finance.restricted"}, value.DataClasses)
	require.Equal(t, [][2]string{{objectids.ProjectIDFromTestNumber(90106).String(), objectids.ApplicationIDFromTestNumber(1).String()}}, classes.calls)
	encoded, err := json.Marshal(value)
	require.NoError(t, err)
	require.Contains(t, string(encoded), `"data_classes":["pii","finance.restricted"]`)

	none := dataClassVersionService(t).WithDataClasses(&applicationDataClassStub{})
	value, err = none.Resolve(context.Background(), ContentClaim{ExecutionID: "execution-1"}, objectids.ApplicationIDFromTestNumber(1), objectids.ApplicationVersionIDFromTestNumber(2))
	require.NoError(t, err)
	encoded, err = json.Marshal(value)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "data_classes")
}

func TestNestedApplicationVersionRefusesAMalformedRegistryRow(t *testing.T) {
	t.Parallel()
	service := dataClassVersionService(t).WithDataClasses(&applicationDataClassStub{classes: []string{"Not A Class"}})
	_, err := service.Resolve(context.Background(), ContentClaim{ExecutionID: "execution-1"}, objectids.ApplicationIDFromTestNumber(1), objectids.ApplicationVersionIDFromTestNumber(2))
	require.Error(t, err, "a malformed class must never be served as none")
}
