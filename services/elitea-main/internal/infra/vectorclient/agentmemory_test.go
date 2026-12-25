package vectorclient

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentmemoryvector"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/platformops"
	"github.com/google/uuid"
)

func project(n uint64) objectids.ProjectID   { return objectids.ProjectIDFromTestNumber(n) }
func agent(n uint64) objectids.ApplicationID { return objectids.ApplicationIDFromTestNumber(n) }

func TestAgentMemoryNamespaceIsStableAndPerProjectAndAgent(t *testing.T) {
	first := AgentMemoryNamespace(project(7), agent(10))
	if _, err := uuid.Parse(first); err != nil || first != uuid.MustParse(first).String() {
		t.Fatalf("not a canonical lower-case uuid: %q (%v)", first, err)
	}
	if AgentMemoryNamespace(project(7), agent(10)) != first {
		t.Fatal("the namespace is not stable")
	}
	for name, other := range map[string]string{
		"another agent":   AgentMemoryNamespace(project(7), agent(11)),
		"another project": AgentMemoryNamespace(project(8), agent(10)),
		// The two ids are joined by "/", which a GUID never holds, so a split
		// cannot move between them.
		"swapped ids":   AgentMemoryNamespace(project(10), agent(7)),
		"the inventory": InventoryGraphNamespace(project(7), objectids.ToolkitIDFromTestNumber(10)),
	} {
		if other == first {
			t.Errorf("%s shares the namespace", name)
		}
	}
}

func TestAgentMemoryCallsRefuseBadArgumentsBeforeTheWire(t *testing.T) {
	var client *Client
	if err := client.DeleteAgentMemoryEntries(context.Background(), project(7), agent(10), []objectids.ObjectID{objectids.ObjectIDFromTestNumber(1)}); !errors.Is(err, platformops.ErrConfig) {
		t.Fatalf("a nil client: %v", err)
	}
	live := &Client{}
	if err := live.DeleteAgentMemoryEntries(context.Background(), objectids.ProjectID{}, agent(10), []objectids.ObjectID{objectids.ObjectIDFromTestNumber(1)}); !errors.Is(err, platformops.ErrConfig) {
		t.Fatalf("no project: %v", err)
	}
	if err := live.DeleteAgentMemoryEntries(context.Background(), project(7), agent(10), nil); !errors.Is(err, platformops.ErrConfig) {
		t.Fatalf("no entries: %v", err)
	}
	if err := live.UpsertAgentMemory(context.Background(), "", project(7), agent(10), agentmemoryvector.Space{ModelSlug: "m", Dimension: 3}, nil); !errors.Is(err, platformops.ErrConfig) {
		t.Fatalf("no token or points: %v", err)
	}
	if _, err := live.SearchAgentMemory(context.Background(), "token", project(7), agent(10), agentmemoryvector.Space{ModelSlug: "m", Dimension: 3}, nil, 5); !errors.Is(err, platformops.ErrConfig) {
		t.Fatalf("no vector: %v", err)
	}
}
