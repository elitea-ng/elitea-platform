package repos

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
)

// Issue 3425: an agent whose default version has Swarm Mode on cannot be
// attached as a tool, so its list row says so (`has_swarm`) and the + Agent
// menu can show it disabled before the click. The flag follows the default
// version, the one the menu attaches, and a missing or malformed
// `internal_tools` reads as false.
func TestApplicationsRepoPostgres_ListReportsSwarmModeOfTheDefaultVersion(t *testing.T) {
	repo, pool := newApplicationsTestRepo(t)
	ctx := testContext(t)
	seedUser(t, pool, 43, "swarm@elitea.ai")

	swarm := createTestApplication(t, repo, "swarm-on", objectids.UserIDFromTestNumber(43), &applications.Version{
		Name: "base",
		Meta: map[string]any{"internal_tools": []any{"planner", "swarm"}},
	})
	plain := createTestApplication(t, repo, "swarm-off", objectids.UserIDFromTestNumber(43), &applications.Version{
		Name: "base",
		Meta: map[string]any{"internal_tools": []any{"planner"}},
	})
	malformed := createTestApplication(t, repo, "swarm-malformed", objectids.UserIDFromTestNumber(43), &applications.Version{
		Name: "base",
		Meta: map[string]any{"internal_tools": "swarm"},
	})
	later := createTestApplication(t, repo, "swarm-on-a-later-version", objectids.UserIDFromTestNumber(43), &applications.Version{Name: "base"})
	laterVersion, err := repo.CreateVersion(ctx, testProjectID, later.ID, applications.Version{
		Name:     "v2",
		AuthorID: objectids.UserIDFromTestNumber(43),
		Meta:     map[string]any{"internal_tools": []any{"swarm"}},
	})
	if err != nil {
		t.Fatalf("create version: %v", err)
	}

	hasSwarm := func() map[string]bool {
		t.Helper()
		list, err := repo.List(ctx, applications.ListRequest{ProjectID: testProjectID, Page: 1, PageSize: 50})
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		out := map[string]bool{}
		for _, row := range list.Rows {
			out[row.ID] = row.HasSwarm
		}
		return out
	}

	got := hasSwarm()
	if !got[swarm.ID] {
		t.Errorf("has_swarm = false for an agent with Swarm Mode on")
	}
	if got[plain.ID] || got[malformed.ID] {
		t.Errorf("has_swarm = true for an agent without Swarm Mode (plain %v, malformed %v)", got[plain.ID], got[malformed.ID])
	}
	if got[later.ID] {
		t.Errorf("has_swarm = true while the default version (base) has Swarm Mode off")
	}

	if err := repo.SetDefaultVersion(ctx, testProjectID, later.ID, laterVersion.ID); err != nil {
		t.Fatalf("set default version: %v", err)
	}
	if !hasSwarm()[later.ID] {
		t.Errorf("has_swarm = false after the default moved to the version with Swarm Mode on")
	}
}
