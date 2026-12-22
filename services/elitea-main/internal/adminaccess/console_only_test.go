package adminaccess_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// consoleOnlyKind answers whether an entry is of a kind no agent applies
// (ADR-0064 decision 3, "console_only steps"): it assigns or removes an
// administrator role, edits the role matrix or a role, binds a group to an
// administration role, or changes identity trust. It is written from the
// entry's permission and route, NOT from the ConsoleOnly mark, so the test
// below holds the table to it from the outside.
func consoleOnlyKind(entry adminaccess.Action) bool {
	switch entry.Permission {
	case adminaccess.IdentitySSOTrustManage,
		adminaccess.ConfigurationRolesPermissionsEdit,
		adminaccess.ConfigurationRolesUserProjectPermsEdit,
		adminaccess.ConfigurationRolesRolesCreate,
		adminaccess.ConfigurationRolesRolesEdit,
		adminaccess.ConfigurationRolesRolesDelete:
		return true
	}
	switch {
	case entry.Pattern == adminaccess.AuthUsersActionPattern && entry.Name == "set_admin_role":
		return true
	case entry.Pattern == "/api/v2/admin/modes/administration" &&
		(entry.Method == http.MethodPost || entry.Method == http.MethodDelete):
		// The second assignment route: it writes auth_core__user_role.
		return true
	case strings.HasPrefix(entry.Pattern, "/api/v2/admin/scim_group_bindings/administration"):
		return true
	}
	return false
}

func TestConsoleOnlyIsSetOnExactlyTheRoleMatrixBindingAndTrustEntries(t *testing.T) {
	marked, kinds := 0, 0
	for _, entry := range adminaccess.ActionTable().Entries() {
		want := consoleOnlyKind(entry)
		if want {
			kinds++
		}
		if entry.ConsoleOnly {
			marked++
		}
		if entry.ConsoleOnly != want {
			t.Errorf("%s: console_only = %v, want %v (an entry that assigns or removes an administrator role, "+
				"edits the role matrix or a role, binds a group to an administration role or changes identity "+
				"trust is console only, and no other is)", entry.Key(), entry.ConsoleOnly, want)
		}
	}
	if marked == 0 || marked != kinds {
		t.Errorf("%d entries are marked, %d are of the kinds", marked, kinds)
	}
}
