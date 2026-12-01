package admin

// The administration roles a SCIM group binding manages (ADR-0059 R4.4a,
// issue 2550): see adminaccess/managed_roles.go for the rule.

import (
	"context"
	"fmt"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// managedRoles answers, for each role of `roles` in `mode`, the
// administration bindings that give it to the user, by binding id. A role no
// binding manages is absent. Only the administration mode has managed roles;
// a database without the binding tables has none.
func managedRoles(ctx context.Context, q adminaccess.Querier, userID int64, mode string, roles []string) (map[string][]adminaccess.ManagedBinding, error) {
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
ORDER BY role.name, binding.id`, userID, roles)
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
