package api_test

// The `mcp` column of the separation matrix for a session that holds ONE
// area's scope (ADR-0064 decision 4, "Scopes"; story M0.8, issue 3816).
//
// testdata/separation_matrix.txt pins an admin MCP session with every area
// scope. A client normally holds far less. This test drives the same composed
// router with the standing set of super_admin cut to one area, and holds the
// answers to the committed column. It adds no column and no row to the file,
// so every REST column stays as it is.
//
// What the cut is: the scope names an AREA, either half of it covers the
// permissions of the area (adminaccess.AgentScopeCovers), and the HALF is
// decided later, by the step runner, which opens a read on a read scope and an
// apply on a write scope. So at the route gate the read and the write scope of
// one area answer alike, and that is pinned here too: a gate that began to
// tell them apart would be a second, unreviewed rule.

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/adminsurface"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
)

func TestAnMCPSessionOfOneAreaIsCutToTheAreaAndHoldsTheCommittedColumn(t *testing.T) {
	driven := drivenComposedSurface(t)
	file := map[string]matrixRow{}
	for _, row := range readSeparationMatrix(t) {
		file[row.key()] = row
	}
	role, _ := adminaccess.LookupBuiltInRole(adminaccess.RoleSuperAdmin)
	standing := role.Set()

	// gate answers the routes the administration checks admit for scopes.
	gate := func(scopes []string) map[string]bool {
		set := legacyrbac.AdministrationSet(auth.CredentialKindMCP, legacyrbac.TokenAdminAccess{Scopes: scopes}, standing)
		admitted := map[string]bool{}
		for _, entry := range driven.result.Surface {
			if mcpRefusedByTokenRule(entry) {
				continue
			}
			variant := variantFor(driven.opts, entry)
			send := func(grant []string) adminsurface.Answer {
				return adminsurface.Send(driven.composed.Handler, entry.Route, variant, driven.opts, grant)
			}
			class, err := classify(send(set), send(driven.opts.Registry), send(nil))
			if err == nil && class == classAllowed {
				admitted[matrixRow{Method: entry.Method, Pattern: entry.Pattern, Action: entryAction(entry)}.key()] = true
			}
		}
		return admitted
	}

	// What every person is admitted to whatever they hold (the console shell,
	// the person's own permission list): no scope opens it.
	everyone := gate(nil)

	for _, area := range adminaccess.Areas() {
		read := gate([]string{adminaccess.AgentScopeName(area, adminaccess.ScopeRead)})
		write := gate([]string{adminaccess.AgentScopeName(area, adminaccess.ScopeWrite)})
		t.Run(string(area), func(t *testing.T) {
			opened := 0
			for key := range read {
				if everyone[key] {
					continue
				}
				opened++
				if row, ok := file[key]; !ok || row.MCP != classAllowed {
					t.Errorf("%s: the scope of %s admits it and the committed column says %q", key, area, row.MCP)
				}
				if !write[key] {
					t.Errorf("%s: the read scope of %s admits it and the write scope does not", key, area)
				}
			}
			for key := range write {
				if !everyone[key] && !read[key] {
					t.Errorf("%s: the write scope of %s admits it and the read scope does not", key, area)
				}
			}
			// The control: the cut is not empty, so a setup that admits
			// nothing cannot make the refusals above look right.
			if opened == 0 {
				t.Errorf("the scope of %s admits no route of the surface", area)
			}
		})
	}

	// The read scopes of all six areas together are the column: a route that
	// needs the permissions of two areas (the access suggestion needs the roles
	// and the audit trail) opens only for both, and the write halves add nothing
	// at the gate.
	var reads []string
	for _, area := range adminaccess.Areas() {
		reads = append(reads, adminaccess.AgentScopeName(area, adminaccess.ScopeRead))
	}
	together := gate(reads)
	for key, row := range file {
		if (row.MCP == classAllowed) != together[key] {
			t.Errorf("%s: the column says %q and the six read scopes together answer admitted=%v", key, row.MCP, together[key])
		}
	}
}
