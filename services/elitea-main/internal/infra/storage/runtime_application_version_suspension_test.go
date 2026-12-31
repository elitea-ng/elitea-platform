package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
)

type suspensionGateStub struct {
	active []safety.Suspension
	err    error
}

func (s suspensionGateStub) Check(_ context.Context, subject safety.Subject) error {
	if s.err != nil {
		return s.err
	}
	return safety.CheckSnapshot(s.active, subject)
}

func nestedServerWithGate(t *testing.T, gate SuspensionChecker, source CurrentApplicationVersionSource) *ContentServer {
	t.Helper()
	authorizer := agentRuntimeContextAuthorizerFunc(func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
		return RuntimeContextAuthorization{
			ResourceProjectID: objectids.ProjectIDFromTestNumber(90106),
			ActorID:           "00000000-0000-0000-0000-000000000011",
			Initiator:         runtimeContextInitiatorUser,
		}, nil
	})
	service := nestedApplicationVersionService(t, authorizer, source, newNestedVersionFreezer(t)).WithSuspensionGate(gate)
	server, err := NewNestedAgentRuntimeContentServerWithLimits(
		contentAuthorizerFunc(func(context.Context, ContentClaim) (ContentAuthorization, error) {
			return ContentAuthorization{}, nil
		}),
		contentStoreFunc(func(context.Context, string, string, string, string) (io.ReadCloser, error) { return nil, nil }),
		contentMaterializerFunc(func(context.Context, ContentAuthorization, []byte, int64) ([]byte, error) { return nil, nil }),
		&EliteaClientTokenService{},
		service,
		1024,
		1,
	)
	require.NoError(t, err)
	return server
}

// A saved agent that a suspension covers is not served as a sub-agent: the
// worker gets the typed refusal before the definition is read, and the other
// agents of the project are served.
func TestNestedApplicationVersionRefusesASuspendedAgent(t *testing.T) {
	t.Parallel()

	fence := bytes.Repeat([]byte{4}, sha256.Size)
	reads := 0
	source := currentApplicationVersionSourceFunc(func(_ context.Context, _ objectids.ProjectID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
		reads++
		return CurrentApplicationVersionRecord{
			ApplicationID: applicationID, VersionID: versionID,
			VersionDetails: json.RawMessage(nestedVersionStoredDetails),
		}, nil
	})
	suspended := safety.Suspension{
		Target: safety.Target{
			Scope: safety.ScopeAgent, ProjectID: objectids.ProjectIDFromTestNumber(90106),
			ApplicationID: objectids.ApplicationIDFromTestNumber(1),
		},
		Source: safety.SourceManual,
	}
	server := nestedServerWithGate(t, suspensionGateStub{active: []safety.Suspension{suspended}}, source)

	response := serve(server, nestedApplicationVersionRequest(t, &x509.Certificate{}, fence, 1, 2))
	require.Equal(t, codes.FailedPrecondition, response.Code)
	require.Zero(t, reads, "the definition of a suspended agent is not read")

	response = serve(server, nestedApplicationVersionRequest(t, &x509.Certificate{}, fence, 3, 2))
	require.Equal(t, codes.OK, response.Code)
}

// The platform and project scopes cover a sub-agent too.
func TestNestedApplicationVersionRefusesUnderEveryScope(t *testing.T) {
	t.Parallel()

	fence := bytes.Repeat([]byte{4}, sha256.Size)
	source := currentApplicationVersionSourceFunc(func(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
		t.Fatal("the definition is read although a suspension covers it")
		return CurrentApplicationVersionRecord{}, nil
	})
	for name, target := range map[string]safety.Target{
		"platform": {Scope: safety.ScopePlatform},
		"project":  {Scope: safety.ScopeProject, ProjectID: objectids.ProjectIDFromTestNumber(90106)},
	} {
		server := nestedServerWithGate(t, suspensionGateStub{active: []safety.Suspension{{Target: target}}}, source)
		response := serve(server, nestedApplicationVersionRequest(t, &x509.Certificate{}, fence, 1, 2))
		require.Equal(t, codes.FailedPrecondition, response.Code, name)
	}
}

// A state that cannot be read does not serve the sub-agent either.
func TestNestedApplicationVersionFailsClosedWhenTheStateCannotBeRead(t *testing.T) {
	t.Parallel()

	fence := bytes.Repeat([]byte{4}, sha256.Size)
	source := currentApplicationVersionSourceFunc(func(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.ApplicationVersionID) (CurrentApplicationVersionRecord, error) {
		t.Fatal("the definition is read although the suspension state is unknown")
		return CurrentApplicationVersionRecord{}, nil
	})
	server := nestedServerWithGate(t, suspensionGateStub{err: safety.ErrStateUnavailable}, source)
	response := serve(server, nestedApplicationVersionRequest(t, &x509.Certificate{}, fence, 1, 2))
	require.Equal(t, codes.Unavailable, response.Code)
}
