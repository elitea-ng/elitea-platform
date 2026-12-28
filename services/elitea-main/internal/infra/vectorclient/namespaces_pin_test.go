package vectorclient_test

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/vectorclient"
)

// The upgrade (internal/infra/vectorguids) computes the namespaces of stored
// vectors with its own copy of these formulas, and its test pins the same two
// values for the same inputs (namespaces_test.go). If the client and the
// upgrade ever disagree, a project's vectors are written under one namespace
// and read under another. Change either side only together with the other.
const (
	pinnedProject = "0b0f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5b"
	pinnedToolkit = "1c1f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5c"
	pinnedAgent   = "a0a0a0a0-1111-4222-8333-444455556666"
)

func TestTheNamespacesEqualTheOnesTheUpgradePins(t *testing.T) {
	project, err := objectids.ParseProjectID(pinnedProject)
	if err != nil {
		t.Fatal(err)
	}
	toolkit, err := objectids.ParseToolkitID(pinnedToolkit)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := objectids.ParseApplicationID(pinnedAgent)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := vectorclient.InventoryGraphNamespace(project, toolkit), "dddf8a4e-1eee-52a5-a26b-10089e8125c5"; got != want {
		t.Errorf("Inventory namespace = %s, want %s", got, want)
	}
	if got, want := vectorclient.AgentMemoryNamespace(project, agent), "96837dcd-2dc9-528e-9a2c-4b8f9e91cc84"; got != want {
		t.Errorf("agent memory namespace = %s, want %s", got, want)
	}
}
