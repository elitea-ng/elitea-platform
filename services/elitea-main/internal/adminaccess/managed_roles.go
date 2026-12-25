package adminaccess

// Administration roles a SCIM group binding manages (ADR-0059 R4.4a, issue
// 2550).
//
// A group bound to an administration role gives the role to its members, and
// the ledger row (binding, user) in elitea_auth.scim_group_members records
// it. Such an assignment is MANAGED: the identity provider decides it. The
// assignment routes (set_admin_role and DELETE /admin/modes/administration)
// refuse to remove it with 409 role_managed_by_group, and the answer names the
// binding: the person leaves the group at the identity provider, or a global
// administrator deletes the binding. A console removal would last only until
// the next push gave the role back.
//
// The operator command (`elitea-main admin-role revoke`) is the repair path
// and is not refused, and neither is an account delete.
//
// The query of the managed roles (managedRoles) lives with the public admin
// handlers in internal/api/v2/admin, not here: this package is reachable from
// internal-listener handlers, which never name the administration mode
// (internal/transport TestInternalHandlersNeverResolveTheAdministrationMode).

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// CodeRoleManagedByGroup: the write would remove an administration role that a
// SCIM group binding gives the person. It is a 409.
const CodeRoleManagedByGroup = "role_managed_by_group"

// ManagedRoleAuditAction is the action the audit row of a request refused
// with CodeRoleManagedByGroup carries.
const ManagedRoleAuditAction = "role.managed_change_refused"

// ManagedBinding is one administration binding that gives a person a role.
type ManagedBinding struct {
	ID          objectids.ScimGroupID
	DisplayName string
}

// ManagedByGroup is the 409 of a removal of a managed role. It names each
// binding that gives the role.
func ManagedByGroup(role string, bindings []ManagedBinding) *Refusal {
	names := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		names = append(names, binding.ID.String()+" ("+strconv.Quote(binding.DisplayName)+")")
	}
	return &Refusal{
		Code: CodeRoleManagedByGroup,
		Message: strconv.Quote(role) + " is given by the SCIM group binding " + strings.Join(names, ", ") +
			": remove the person from the group at the identity provider, or delete the binding",
		Role:     role,
		Bindings: bindings,
		Status:   http.StatusConflict,
	}
}
