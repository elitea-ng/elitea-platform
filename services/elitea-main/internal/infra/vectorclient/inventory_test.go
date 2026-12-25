package vectorclient_test

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/vectorclient"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/platformops"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The ids are pinned with the Inventory engine's store::vectors::namespace_id
// (services/elitea-inventory-engine/src/store/vectors.rs) and Python's
// uuid.uuid5(uuid.uuid5(uuid.NAMESPACE_URL,
// "https://elitea.ai/ns/inventory/graph-vectors"), "<project>/<toolkit>") with
// both ids in canonical GUID text: a drift here deletes another namespace than
// the engine wrote.
func TestInventoryGraphNamespaceIsTheEnginesUUIDv5(t *testing.T) {
	for _, tc := range []struct {
		project objectids.ProjectID
		toolkit objectids.ToolkitID
		want    string
	}{
		{objectids.ProjectIDFromTestNumber(1), objectids.ToolkitIDFromTestNumber(1), "9ab82d82-ed04-56f6-bff3-034fb335bd57"},
		{objectids.ProjectIDFromTestNumber(7), objectids.ToolkitIDFromTestNumber(42), "189337d5-e32b-576c-a29d-5c5a8cedc109"},
		{
			mustID(objectids.ParseProjectID("0b0f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5b")),
			mustID(objectids.ParseToolkitID("1c1f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5c")),
			"dddf8a4e-1eee-52a5-a26b-10089e8125c5",
		},
	} {
		if got := vectorclient.InventoryGraphNamespace(tc.project, tc.toolkit); got != tc.want {
			t.Errorf("InventoryGraphNamespace(%s, %s) = %s, want %s", tc.project, tc.toolkit, got, tc.want)
		}
	}
}

func TestDeleteInventoryGraphIsAWholeNamespaceDeleteOfTheInventorySource(t *testing.T) {
	p := newPKI(t)
	vector := &fakeVector{}
	client := newClient(t, p, serve(t, p, vector))
	if err := client.DeleteInventoryGraph(context.Background(), testProject, objectids.ToolkitIDFromTestNumber(42)); err != nil {
		t.Fatalf("DeleteInventoryGraph: %v", err)
	}
	vector.mu.Lock()
	defer vector.mu.Unlock()
	if len(vector.deletes) != 1 {
		t.Fatalf("deletes = %d, want 1", len(vector.deletes))
	}
	request := vector.deletes[0]
	if request.GetProjectId() != testProject.String() ||
		request.GetNamespace().GetSource() != vectorv1.Source_SOURCE_INVENTORY ||
		request.GetNamespace().GetNamespaceId() != "189337d5-e32b-576c-a29d-5c5a8cedc109" ||
		request.GetWholeNamespace() == nil || request.GetSpace() != nil {
		t.Fatalf("request = %v", request)
	}
}

func TestDeleteInventoryGraphClassifiesForTheJournal(t *testing.T) {
	p := newPKI(t)
	for _, tc := range []struct {
		code codes.Code
		want error
	}{
		{codes.Unavailable, platformops.ErrRetryLater},
		{codes.PermissionDenied, platformops.ErrNotAllowed},
		{codes.InvalidArgument, platformops.ErrConfig},
	} {
		vector := &fakeVector{delete: func(*vectorv1.DeleteRequest) (*vectorv1.DeleteResponse, error) {
			return nil, status.Error(tc.code, "refused")
		}}
		client := newClient(t, p, serve(t, p, vector))
		if err := client.DeleteInventoryGraph(context.Background(), testProject, objectids.ToolkitIDFromTestNumber(42)); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.code, err, tc.want)
		}
	}
	var none *vectorclient.Client
	if err := none.DeleteInventoryGraph(context.Background(), testProject, objectids.ToolkitIDFromTestNumber(42)); !errors.Is(err, platformops.ErrConfig) {
		t.Errorf("nil client: %v", err)
	}
	client := newClient(t, p, serve(t, p, &fakeVector{}))
	if err := client.DeleteInventoryGraph(context.Background(), objectids.ProjectID{}, objectids.ToolkitIDFromTestNumber(42)); !errors.Is(err, platformops.ErrConfig) {
		t.Errorf("the zero project: %v", err)
	}
}

func mustID[T any](id T, err error) T {
	if err != nil {
		panic(err)
	}
	return id
}
