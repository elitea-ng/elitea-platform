package adminaccess

import (
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// The roles a change touched are the ones WithLockedRoles looks up: the
// assigned, removed and directly granted roles of an assignment, the
// subject of a central permission edit, and none for any other change.
func TestTouchedCentralRoles(t *testing.T) {
	cases := []struct {
		name      string
		change    securityaudit.AdminAccessChanged
		wantMode  string
		wantNames []string
	}{
		{
			name: "assignment: added and removed, not kept",
			change: securityaudit.AdminAccessChanged{Change: securityaudit.AccessChange{
				Kind: securityaudit.AccessRoleAssignment, Mode: ModeAdministration,
				Before: []string{"editor", "viewer"}, After: []string{"admin", "editor"},
			}},
			wantMode: ModeAdministration, wantNames: []string{"admin", "viewer"},
		},
		{
			name: "assignment: a direct grant leaves the set unchanged",
			change: securityaudit.AdminAccessChanged{Change: securityaudit.AccessChange{
				Kind: securityaudit.AccessRoleAssignment, Mode: ModeAdministration,
				Before: []string{"admin"}, After: []string{"admin"},
				Fields: []string{DirectGrantField + "admin"},
			}},
			wantMode: ModeAdministration, wantNames: []string{"admin"},
		},
		{
			name: "central permission edit: the subject role",
			change: securityaudit.AdminAccessChanged{SubjectType: "role", SubjectID: "administration:ops",
				Change: securityaudit.AccessChange{Kind: securityaudit.AccessRolePermissions, Mode: ModeAdministration}},
			wantMode: ModeAdministration, wantNames: []string{"ops"},
		},
		{
			name: "project role permission edit: never locked",
			change: securityaudit.AdminAccessChanged{SubjectType: "project_role", SubjectID: "5:ops",
				Change: securityaudit.AccessChange{Kind: securityaudit.AccessRolePermissions}},
		},
		{
			name: "membership: project roles, never locked",
			change: securityaudit.AdminAccessChanged{Change: securityaudit.AccessChange{
				Kind: securityaudit.AccessProjectMembership, After: []string{"admin"},
				Membership: &securityaudit.MembershipFacts{},
			}},
		},
		{
			name: "role rename: refused for a locked role",
			change: securityaudit.AdminAccessChanged{SubjectType: "role", SubjectID: "administration:new",
				Change: securityaudit.AccessChange{Kind: securityaudit.AccessRoleRenamed, Mode: ModeAdministration,
					Before: []string{"old"}, After: []string{"new"}}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mode, names := touchedCentralRoles(tc.change)
			if mode != tc.wantMode || !slices.Equal(names, tc.wantNames) {
				t.Fatalf("touched = %q %v, want %q %v", mode, names, tc.wantMode, tc.wantNames)
			}
		})
	}
}

// Every producer builds a role subject with RoleSubjectID, and the lookup
// reads the name back from it, in every mode and for a name with a colon.
func TestRoleSubjectIDRoundTrips(t *testing.T) {
	for _, tc := range []struct{ mode, name string }{
		{ModeAdministration, RoleAdmin}, {"default", "viewer"}, {"developer", "a:b"},
	} {
		change := securityaudit.AdminAccessChanged{
			SubjectType: "role", SubjectID: RoleSubjectID(tc.mode, tc.name),
			Change: securityaudit.AccessChange{Kind: securityaudit.AccessRolePermissions, Mode: tc.mode},
		}
		mode, names := touchedCentralRoles(change)
		if mode != tc.mode || !slices.Equal(names, []string{tc.name}) {
			t.Fatalf("%s/%s read back as %q %v", tc.mode, tc.name, mode, names)
		}
	}
}
