package admin

// The administration roles a SCIM group binding manages (ADR-0059 R4.4a,
// issue 2550): see adminaccess/managed_roles.go for the rule.

import (
	"context"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// managedRoles answers, for each role of `roles` in `mode`, the
// administration bindings that give it to the user, by binding id. A role no
// binding manages is absent. Only the administration mode has managed roles;
// a database without the binding tables has none.
func managedRoles(ctx context.Context, q adminaccess.Querier, userID objectids.UserID, mode string, roles []string) (map[string][]adminaccess.ManagedBinding, error) {
	if mode != adminaccess.ModeAdministration || len(roles) == 0 {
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
ORDER BY role.name, binding.seq`, userID, roles)
	if err != nil {
		return nil, fmt.Errorf("read managed roles: %w", err)
	}
	defer rows.Close()
	managed := map[string][]adminaccess.ManagedBinding{}
	for rows.Next() {
		var (
			role    string
			binding adminaccess.ManagedBinding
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

// managedAssignment is one administration role a SCIM group binding gives a
// person, for the Access listing (ADR-0059 R4.4b, issue 2622).
type managedAssignment struct {
	bindings []adminaccess.ManagedBinding
	// direct is true when the role also has another source: the latest
	// `granted` history row of it is not from SCIM (rolegrants), or it has no
	// such row (it predates the history), so it stays when the person leaves
	// the group. The same rule as the removal (scimdirectory
	// adminRoleHasOtherSource).
	direct bool
}

// managedAssignments answers every managed administration assignment, by user
// and role name. A database without the binding tables has none.
func managedAssignments(ctx context.Context, q adminaccess.Querier) (map[objectids.UserID]map[string]*managedAssignment, error) {
	var present bool
	if err := q.QueryRow(ctx, `
SELECT to_regclass('elitea_auth.scim_group_members') IS NOT NULL
   AND to_regclass('elitea_auth.admin_role_grants') IS NOT NULL`).Scan(&present); err != nil {
		return nil, fmt.Errorf("read managed roles: %w", err)
	}
	if !present {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
SELECT member.user_id, role.name, binding.id, binding.display_name,
       COALESCE((SELECT grant_row.source <> 'scim'
                 FROM elitea_auth.admin_role_grants AS grant_row
                 WHERE grant_row.user_id = member.user_id
                   AND grant_row.role_mode = 'administration'
                   AND grant_row.role_name = role.name
                   AND grant_row.action = 'granted'
                 ORDER BY grant_row.seq DESC LIMIT 1), true)
FROM elitea_auth.scim_group_members AS member
JOIN elitea_auth.scim_group_bindings AS binding ON binding.id = member.binding_id
JOIN public.auth_core__role AS role ON role.id = member.role_id
WHERE binding.mode = 'administration'
  AND role.mode = 'administration'
ORDER BY member.user_id, role.name, binding.display_name, binding.id`)
	if err != nil {
		return nil, fmt.Errorf("read managed roles: %w", err)
	}
	defer rows.Close()
	managed := map[objectids.UserID]map[string]*managedAssignment{}
	for rows.Next() {
		var (
			userID  objectids.UserID
			role    string
			binding adminaccess.ManagedBinding
			direct  bool
		)
		if err := rows.Scan(&userID, &role, &binding.ID, &binding.DisplayName, &direct); err != nil {
			return nil, fmt.Errorf("read managed roles: %w", err)
		}
		if managed[userID] == nil {
			managed[userID] = map[string]*managedAssignment{}
		}
		assignment := managed[userID][role]
		if assignment == nil {
			assignment = &managedAssignment{direct: direct}
			managed[userID][role] = assignment
		}
		assignment.bindings = append(assignment.bindings, binding)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read managed roles: %w", err)
	}
	return managed, nil
}
