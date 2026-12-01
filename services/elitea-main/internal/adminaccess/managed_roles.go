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

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// CodeRoleManagedByGroup: the write would remove an administration role that a
// SCIM group binding gives the person. It is a 409.
const CodeRoleManagedByGroup = "role_managed_by_group"

// ManagedRoleAuditAction is the action the audit row of a request refused
// with CodeRoleManagedByGroup carries.
const ManagedRoleAuditAction = "role.managed_change_refused"

// ManagedBinding is one administration binding that gives a person a role.
type ManagedBinding struct {
	ID          int64
	DisplayName string
}

// ManagedRoles answers, for each role of `roles` in `mode`, the
// administration bindings that give it to the user, by binding id. A role no
// binding manages is absent. Only the administration mode has managed roles;
// a database without the binding tables has none.
func ManagedRoles(ctx context.Context, q Querier, userID int64, mode string, roles []string) (map[string][]ManagedBinding, error) {
	if mode != ModeAdministration || len(roles) == 0 {
		return nil, nil
	}
	var present bool
	if err := q.QueryRow(ctx,
		`SELECT to_regclass('elitea_auth.scim_group_members') IS NOT NULL`).Scan(&present); err != nil {
		return nil, fmt.Errorf("read managed roles: %w", err)
	}
	if !present {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
SELECT role.name, binding.id, binding.display_name
FROM elitea_auth.scim_group_members AS member
JOIN elitea_auth.scim_group_bindings AS binding ON binding.id = member.binding_id
JOIN public.auth_core__role AS role ON role.id = member.role_id
WHERE binding.mode = 'administration'
  AND role.mode = 'administration'
  AND member.user_id = $1
  AND role.name = ANY($2::text[])
ORDER BY role.name, binding.id`, userID, roles)
	if err != nil {
		return nil, fmt.Errorf("read managed roles: %w", err)
	}
	defer rows.Close()
	managed := map[string][]ManagedBinding{}
	for rows.Next() {
		var (
			role    string
			binding ManagedBinding
		)
		if err := rows.Scan(&role, &binding.ID, &binding.DisplayName); err != nil {
			return nil, fmt.Errorf("read managed roles: %w", err)
		}
		managed[role] = append(managed[role], binding)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read managed roles: %w", err)
	}
	return managed, nil
}

// ManagedByGroup is the 409 of a removal of a managed role. It names each
// binding that gives the role.
func ManagedByGroup(role string, bindings []ManagedBinding) *Refusal {
	names := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		names = append(names, strconv.FormatInt(binding.ID, 10)+" ("+strconv.Quote(binding.DisplayName)+")")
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
