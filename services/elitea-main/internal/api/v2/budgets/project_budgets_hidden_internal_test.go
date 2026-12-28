package budgets

import (
	"strings"
	"testing"
)

// The project budget listing leaves the admin assistant's hidden project out
// whatever the filter (ADR-0064 section 4).
func TestTheProjectBudgetFilterLeavesTheHiddenProjectOut(t *testing.T) {
	for _, params := range []projectBudgetListParams{{}, {projectType: "team"}, {projectType: "personal", search: "x"}} {
		where, _ := projectBudgetFilters(params, 1)
		if !strings.Contains(where, "admin_assistant_project") {
			t.Fatalf("the filter %+v does not leave the hidden project out: %q", params, where)
		}
	}
}
