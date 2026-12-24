package vectorintrospection

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fakeGUIDs struct {
	asked []objectids.ProjectID
	fail  bool
}

func (f *fakeGUIDs) Resolve(_ context.Context, projectID objectids.ProjectID, _ vectorv1.Source, namespaceID string, toolkitID objectids.ToolkitID) (string, string, error) {
	f.asked = append(f.asked, projectID)
	if f.fail {
		return "", "", errors.New("db down")
	}
	return "project-guid", "owner-guid:" + namespaceID, nil
}

func TestResolveObjectGuidsAnswersOnlyConfiguredClients(t *testing.T) {
	server := newTestServer(t)
	guids := &fakeGUIDs{}
	server.WithObjectGUIDs(guids)
	request := &vectorv1.ResolveObjectGuidsRequest{ProjectId: 7, Source: vectorv1.Source_SOURCE_TOOLKIT_INDEX, NamespaceId: "ns"}

	response, err := server.ResolveObjectGuids(peerContext("elitea-vector"), request)
	if err != nil {
		t.Fatal(err)
	}
	if response.GetProjectGuid() != "project-guid" || response.GetOwnerGuid() != "owner-guid:ns" {
		t.Fatalf("unexpected response %v", response)
	}
	if _, err := server.ResolveObjectGuids(peerContext("elitea-worker"), request); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("another identity: %v", err)
	}
	if _, err := server.ResolveObjectGuids(context.Background(), request); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("no peer: %v", err)
	}
	if len(guids.asked) != 1 {
		t.Fatalf("the database was read for a caller that is not admitted: %v", guids.asked)
	}
}

func TestResolveObjectGuidsWithoutAResolverOrAProjectIsAnEmptyAnswer(t *testing.T) {
	server := newTestServer(t)
	response, err := server.ResolveObjectGuids(peerContext("elitea-vector"), &vectorv1.ResolveObjectGuidsRequest{ProjectId: 7})
	if err != nil || response.GetProjectGuid() != "" || response.GetOwnerGuid() != "" {
		t.Fatalf("without a resolver: %v %v", response, err)
	}
	guids := &fakeGUIDs{}
	server.WithObjectGUIDs(guids)
	if response, err = server.ResolveObjectGuids(peerContext("elitea-vector"), &vectorv1.ResolveObjectGuidsRequest{}); err != nil ||
		response.GetProjectGuid() != "" || len(guids.asked) != 0 {
		t.Fatalf("without a project: %v %v %v", response, err, guids.asked)
	}
}

func TestResolveObjectGuidsReportsADatabaseFailureAsUnavailable(t *testing.T) {
	server := newTestServer(t)
	server.WithObjectGUIDs(&fakeGUIDs{fail: true})
	_, err := server.ResolveObjectGuids(peerContext("elitea-vector"), &vectorv1.ResolveObjectGuidsRequest{ProjectId: 7})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("got %v, want Unavailable", err)
	}
}
