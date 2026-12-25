package repos

import (
	"fmt"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
)

// Issue 3542: the pipeline Agent node picker disables an agent nested too
// deeply to attach. With include_nesting_tiers the list answers, per row, the
// agent tiers the default version uses (agent_subtree_tiers) and the limit
// (max_agent_nesting_tiers); without it, neither field. The top of a chain of
// MaxAgentTiers does not fit under a root (1 + 6 > 6), the one below it does.
func TestApplicationsRepoPostgres_ListReportsNestingTiersOnlyWhenAsked(t *testing.T) {
	repo, pool := newApplicationsTestRepo(t)
	ctx := testContext(t)
	seedUser(t, pool, 1, "one@elitea.ai")

	chain := make([]applications.Application, applicationcomposition.MaxAgentTiers)
	for i := range chain {
		chain[i] = createTestApplication(t, repo, fmt.Sprintf("Tier %d", i+1), objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", Instructions: "work"})
	}
	for i := len(chain) - 2; i >= 0; i-- {
		attachAgentForTest(t, pool, chain[i].Versions[0].ID, chain[i+1])
	}

	list := func(include bool) map[string]applications.Application {
		t.Helper()
		resp, err := repo.List(ctx, applications.ListRequest{ProjectID: testProjectID, Page: 1, PageSize: 50, IncludeNestingTiers: include})
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		rows := map[string]applications.Application{}
		for _, row := range resp.Rows {
			rows[row.ID] = row
		}
		return rows
	}

	for id, row := range list(false) {
		if row.AgentSubtreeTiers != nil || row.MaxAgentNestingTiers != nil {
			t.Fatalf("row %s carries nesting tiers without the flag", id)
		}
	}
	rows := list(true)
	for i, app := range chain {
		row := rows[app.ID]
		want := applicationcomposition.MaxAgentTiers - i
		if row.AgentSubtreeTiers == nil || *row.AgentSubtreeTiers != want {
			t.Errorf("%s: agent_subtree_tiers = %v, want %d", app.Name, row.AgentSubtreeTiers, want)
		}
		if row.MaxAgentNestingTiers == nil || *row.MaxAgentNestingTiers != applicationcomposition.MaxAgentTiers {
			t.Errorf("%s: max_agent_nesting_tiers = %v, want %d", app.Name, row.MaxAgentNestingTiers, applicationcomposition.MaxAgentTiers)
		}
	}
}
