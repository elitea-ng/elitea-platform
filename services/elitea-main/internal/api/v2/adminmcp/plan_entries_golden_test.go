package adminmcp

// The plan entries golden (ADR-0064, story 3839): for every entry a plan tool
// can put in a plan, the confirmation level it asks for, the permission the
// action table gives it, and the built-in roles that hold that permission. The
// end-to-end suite (conformance/adminmcp) predicts what each role may plan and
// what a plan asks of its person from this file, so its predictions come from
// the server's own declarations, the action table and the built-in roles, not
// from a copy written beside the suite.
//
// UPDATE_GOLDEN=1 go test ./internal/api/v2/adminmcp -run TestPlanEntriesGolden

import (
	"cmp"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

type planEntryFact struct {
	Tool        string   `json:"tool"`
	Entry       string   `json:"entry"`
	Name        string   `json:"name,omitempty"`
	Level       string   `json:"level"`
	ConsoleOnly bool     `json:"console_only,omitempty"`
	Permission  string   `json:"permission"`
	Roles       []string `json:"roles"`
}

func TestPlanEntriesGolden(t *testing.T) {
	table := adminaccess.ActionTable()
	var facts []planEntryFact
	for _, decl := range WriteDecls() {
		for _, entry := range decl.Entries {
			action, ok := table.Lookup(entry.Method, entry.Pattern, entry.Name)
			if !ok {
				t.Fatalf("%s declares %s, which the action table lacks", decl.Tool, entry.Key())
			}
			fact := planEntryFact{
				Tool: decl.Tool, Entry: entry.Key(), Name: entry.Name, Level: string(entry.Confirmation),
				ConsoleOnly: entry.ConsoleOnly, Permission: action.Permission, Roles: []string{},
			}
			for _, role := range adminaccess.BuiltInRoles() {
				if action.Permission != "" && slices.Contains(role.Set(), action.Permission) {
					fact.Roles = append(fact.Roles, role.Name)
				}
			}
			slices.Sort(fact.Roles)
			facts = append(facts, fact)
		}
	}
	slices.SortFunc(facts, func(a, b planEntryFact) int {
		return cmp.Or(strings.Compare(a.Tool, b.Tool), strings.Compare(a.Entry, b.Entry))
	})
	goldenJSON(t, "plan_entries", map[string]any{"entries": facts})
}
