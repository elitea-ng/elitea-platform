package adminaccess

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// DirectGrantField prefixes a role in the Fields of a role_assignment event
// of a direct grant (issue 2622).
const DirectGrantField = "direct_grant:"

// RoleSubjectID is the SubjectID of a central role's admin.access.changed
// event (subject type "role"): "<mode>:<name>". Every producer builds it here
// and touchedCentralRoles reads it back, so the two cannot drift.
func RoleSubjectID(mode, name string) string { return mode + ":" + name }

// WithLockedRoles completes the admin.access.changed event of change with
// the locked roles it touched (securityaudit.AccessChange.LockedRoles), read
// in q, the transaction of the change, so the fact is the one the change
// was made against (ADR-0059 R1.6 rates the change by it and never re-reads
// role state). It changes nothing for a kind that touches no central role.
func WithLockedRoles(ctx context.Context, q Querier, change securityaudit.AdminAccessChanged) (securityaudit.AdminAccessChanged, error) {
	mode, names := touchedCentralRoles(change)
	if len(names) == 0 {
		return change, nil
	}
	locked, err := LockedRoleNames(ctx, q, mode, names)
	if err != nil {
		return change, err
	}
	change.Change.LockedRoles = locked
	return change, nil
}

// touchedCentralRoles answers the central roles of mode that change touched:
// on a role assignment the roles assigned or removed and those of a direct
// grant; on a role permissions edit the subject role ("<mode>:<name>").
// A project role (subject project_role, no mode) is never locked.
func touchedCentralRoles(change securityaudit.AdminAccessChanged) (string, []string) {
	c := change.Change
	if c.Mode == "" {
		return "", nil
	}
	switch c.Kind {
	case securityaudit.AccessRoleAssignment:
		var names []string
		for _, name := range c.Before {
			if !slices.Contains(c.After, name) {
				names = append(names, name)
			}
		}
		for _, name := range c.After {
			if !slices.Contains(c.Before, name) {
				names = append(names, name)
			}
		}
		for _, field := range c.Fields {
			if name, ok := strings.CutPrefix(field, DirectGrantField); ok && name != "" {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		return c.Mode, slices.Compact(names)
	case securityaudit.AccessRolePermissions:
		if change.SubjectType != "role" {
			return "", nil
		}
		name, ok := strings.CutPrefix(change.SubjectID, RoleSubjectID(c.Mode, ""))
		if !ok || name == "" {
			return "", nil
		}
		return c.Mode, []string{name}
	}
	return "", nil
}

// LockedRoleNames answers which of names, central roles of mode, are locked
// (StoredRole.Locked: a row in elitea_auth.admin_role_seeds), sorted; nil
// for none. A database without the record table (before shared 0263) has
// no locked role.
func LockedRoleNames(ctx context.Context, q Querier, mode string, names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	var seeded bool
	if err := q.QueryRow(ctx,
		`SELECT to_regclass('elitea_auth.admin_role_seeds') IS NOT NULL`).Scan(&seeded); err != nil {
		return nil, fmt.Errorf("read the locked roles: %w", err)
	}
	if !seeded {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
SELECT DISTINCT role.name
FROM public.auth_core__role AS role
JOIN elitea_auth.admin_role_seeds AS seed ON seed.role_id = role.id
WHERE role.mode = $1 AND role.name = ANY($2::text[])
ORDER BY 1`, mode, names)
	if err != nil {
		return nil, fmt.Errorf("read the locked roles: %w", err)
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the locked roles: %w", err)
	}
	if len(locked) == 0 {
		return nil, nil
	}
	return locked, nil
}
