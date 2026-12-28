package admin

// The Access reads of this package (ADR-0059 R0.10b, issue 2588, decision 8
// "Recording role use"): who holds which administration role. The history of
// those roles, with the elevations and the central overrides, is
// internal/api/v2/adminaccess (history.go, R3.17).
//
// Both are gated on `access.roles.view` (or the names it narrows,
// `admin.auth.users` and `modes.users`), so a security auditor reads them
// without the user directory, which stays on `admin.auth.users`. Decision 6:
// a list of administrators by name is a target list for phishing, so the
// names are shown only here, to a holder of that permission.
//
//   - GET /console/access/roles lists the holders of administration roles and
//     nobody else: no pagination over every user, no search over
//     non-administrators. It is NOT the user directory.

import (
	"context"
	"fmt"
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// accessRoleHolderRole is one administration role a holder holds.
type accessRoleHolderRole struct {
	Name string `json:"name"`
	// BuiltIn is true when the role has a row in elitea_auth.admin_role_seeds.
	BuiltIn bool `json:"built_in"`
	// Marker is the seed row's marker (declared, as_found, unassignable),
	// null for a custom role.
	Marker *string `json:"marker"`
	// ManagedBy are the SCIM group bindings that give the role (ADR-0059
	// R4.4b, issue 2622). Empty for a role no group gives. The assignment
	// routes refuse to remove a managed role (role_managed_by_group).
	ManagedBy []accessManagedBinding `json:"managed_by"`
	// AlsoDirect is true for a managed role that also has another source
	// (the latest grant of it is not from SCIM): it stays when the person
	// leaves the group. Always false for a role no group gives.
	AlsoDirect bool `json:"also_direct"`
}

// accessManagedBinding is one SCIM group binding that gives a role.
type accessManagedBinding struct {
	ID          objectids.ScimGroupID `json:"id"`
	DisplayName string                `json:"display_name"`
}

// accessRoleHolder is one person who holds at least one administration role.
type accessRoleHolder struct {
	UserID    objectids.UserID       `json:"user_id"`
	Name      string                 `json:"name"`
	Email     string                 `json:"email"`
	Suspended bool                   `json:"suspended"`
	Roles     []accessRoleHolderRole `json:"roles"`
}

// accessPageMaxLimit bounds one page of the paged Access reads.
const accessPageMaxLimit = 200

// AccessRoles serves `GET /console/access/roles`.
func (h *Handler) AccessRoles(w http.ResponseWriter, r *http.Request) {
	if h.pool == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	ctx := r.Context()
	holders, err := h.accessRoleHolders(ctx)
	if err != nil {
		apierr.WriteStatus(w, http.StatusInternalServerError, "failed to list role holders")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": len(holders), "rows": holders})
}

func (h *Handler) accessRoleHolders(ctx context.Context) ([]accessRoleHolder, error) {
	seeded, err := h.seedRecordPresent(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	// The seed record is absent on a database whose auth_core tables arrived
	// after shared 0263; nothing is built-in there.
	marker := `NULL::text`
	seedJoin := ``
	if seeded {
		marker = `seed.marker`
		seedJoin = `LEFT JOIN elitea_auth.admin_role_seeds seed ON seed.role_id = role.id`
	}
	rows, err := h.pool.Query(ctx, `
SELECT account.id,
       COALESCE(account.name, account.email, ''),
       COALESCE(account.email, ''),
       account.suspended,
       role.name,
       `+marker+`
FROM public.auth_core__user_role assignment
JOIN public.auth_core__role role ON role.id = assignment.role_id AND role.mode = $1
JOIN public.auth_core__user account ON account.id = assignment.user_id
`+seedJoin+`
ORDER BY lower(COALESCE(account.name, account.email, '')), account.seq, role.name`,
		auth.PermissionModeAdministration)
	if err != nil {
		return nil, fmt.Errorf("list role holders: %w", err)
	}
	defer rows.Close()
	holders := make([]accessRoleHolder, 0)
	for rows.Next() {
		var holder accessRoleHolder
		var role accessRoleHolderRole
		if err := rows.Scan(&holder.UserID, &holder.Name, &holder.Email, &holder.Suspended,
			&role.Name, &role.Marker); err != nil {
			return nil, fmt.Errorf("scan role holder: %w", err)
		}
		role.BuiltIn = role.Marker != nil
		if last := len(holders) - 1; last >= 0 && holders[last].UserID == holder.UserID {
			holders[last].Roles = append(holders[last].Roles, role)
			continue
		}
		holder.Roles = []accessRoleHolderRole{role}
		holders = append(holders, holder)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list role holders: %w", err)
	}
	rows.Close()
	managed, err := managedAssignments(ctx, h.pool)
	if err != nil {
		return nil, err
	}
	for i := range holders {
		for j := range holders[i].Roles {
			role := &holders[i].Roles[j]
			role.ManagedBy = []accessManagedBinding{}
			assignment := managed[holders[i].UserID][role.Name]
			if assignment == nil {
				continue
			}
			role.AlsoDirect = assignment.direct
			for _, binding := range assignment.bindings {
				role.ManagedBy = append(role.ManagedBy, accessManagedBinding{ID: binding.ID, DisplayName: binding.DisplayName})
			}
		}
	}
	return holders, nil
}
