package admin

// The report of broad legacy permissions and their early replacement
// (ADR-0059 decision 2, "Until then"; story R4.5, issue 2551):
//
//	GET  /api/v2/console/access/legacy_permissions                 the custom roles that hold a legacy name
//	POST /api/v2/console/access/legacy_permissions/{role}/replace  replace them in one role
//
// A legacy name (runtime.plugins, configuration.governance) ends on the
// sunset date, when the migration of R4.7 replaces it in every role. The
// report shows each custom administration role that still holds one, with
// the narrow set the registry proposes (adminaccess.LegacyReplacement). The
// replacement takes that set early, as one matrix edit: it removes every
// legacy name the role holds and adds exactly the proposed names the role
// does not hold yet.
//
// The replacement is a matrix edit and follows its rules
// (checkMatrixEdit): the caller holds every permission it adds or removes
// (403 role_permission_not_held), the caller's own role is locked unless the
// caller is a global administrator (403 role_own_set_locked), and a built-in role
// is locked for everyone (403 role_set_locked). It writes admin.access.changed
// with the sets before and after, from which the access.admin_role_changed
// signal is derived. The action table marks it critical.

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// The routes, relative to the /api/v2/console group.
const (
	LegacyPermissionsPath       = "/access/legacy_permissions"
	LegacyPermissionReplacePath = "/access/legacy_permissions/{role}/replace"
)

// legacyRole is one custom role that holds a legacy name.
type legacyRole struct {
	Name string `json:"name"`
	// Legacy are the legacy names the role holds.
	Legacy []string `json:"legacy"`
	// Proposed is the full narrow set that replaces them.
	Proposed []string `json:"proposed"`
	// Add are the proposed names the role does not hold yet: what the
	// replacement adds.
	Add []string `json:"add"`
}

// AccessLegacyPermissions serves `GET /console/access/legacy_permissions`.
func (h *Handler) AccessLegacyPermissions(w http.ResponseWriter, r *http.Request) {
	if h.pool == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	roles, err := h.legacyRoles(r.Context(), h.pool)
	if err != nil {
		apierr.WriteStatus(w, http.StatusInternalServerError, "the custom roles could not be read")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"roles": roles})
}

// legacyRoles reads the custom administration roles that hold a legacy
// name, by name. A role with a seed row is built-in: the migration of R4.7
// handles it, and its set is locked.
func (h *Handler) legacyRoles(ctx context.Context, q adminaccess.Querier) ([]legacyRole, error) {
	rows, err := q.Query(ctx, `
SELECT role.name
FROM public.auth_core__role AS role
WHERE role.mode = $1
  AND EXISTS (SELECT 1 FROM public.auth_core__role_permission AS grant_row
              WHERE grant_row.role_id = role.id AND grant_row.permission = ANY($2::text[]))
ORDER BY role.name`, scopeAdministration, adminaccess.LegacyNames())
	if err != nil {
		return nil, fmt.Errorf("read the roles with a legacy permission: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the roles with a legacy permission: %w", err)
	}
	seeded, err := h.seededRoles(ctx, q, scopeAdministration, names)
	if err != nil {
		return nil, err
	}
	out := make([]legacyRole, 0, len(names))
	for _, name := range names {
		if slices.Contains(seeded, name) {
			continue
		}
		set, err := roleSet(ctx, q, scopeAdministration, scopeAdministration, name)
		if err != nil {
			return nil, err
		}
		plan := adminaccess.PlanLegacyReplacement(set)
		out = append(out, legacyRole{Name: name, Legacy: plan.Remove, Proposed: plan.Proposed, Add: plan.Add})
	}
	return out, nil
}

// errReplacementMoved is a role whose set changed between the plan and the
// write.
var errReplacementMoved = matrixError{
	status:  http.StatusConflict,
	message: "the role's permissions changed while the replacement was prepared; read the report again",
}

// AccessLegacyPermissionReplace serves
// `POST /console/access/legacy_permissions/{role}/replace`.
//
// The body may carry only the reason of the critical action (reason_code,
// reason), which the reason check reads. The answer names what moved.
func (h *Handler) AccessLegacyPermissionReplace(w http.ResponseWriter, r *http.Request) {
	if h.pool == nil {
		apierr.WriteStatus(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	role := chi.URLParam(r, "role")
	if strings.TrimSpace(role) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "the role name is empty"})
		return
	}
	plan, err := h.replacementPlan(r.Context(), h.pool, role)
	if err != nil {
		writeRoleWriteError(w, r, err)
		return
	}
	caller, refusal := adminaccess.ResolveCaller(r, h.resolver)
	if refusal != nil {
		adminaccess.Write(w, r, refusal)
		return
	}
	toGrant := cellsOf(role, plan.Add)
	toRevoke := cellsOf(role, plan.Remove)
	check := func(ctx context.Context, q adminaccess.Querier) error {
		// Under the role write lock: the set the plan was made from must
		// still be the set, or the edit would not be "exactly the proposed
		// set".
		again, err := h.replacementPlan(ctx, q, role)
		if err != nil {
			return err
		}
		if !slices.Equal(again.Remove, plan.Remove) || !slices.Equal(again.Add, plan.Add) {
			return errReplacementMoved
		}
		return h.checkMatrixEdit(ctx, q, caller, true, scopeAdministration, permissionMatrix{}, toGrant, toRevoke)
	}
	if err := h.applyGrantChanges(r, scopeAdministration, scopeAdministration, toGrant, toRevoke, caller, false, check); err != nil {
		writeRoleWriteError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"role": role, "removed": plan.Remove, "added": plan.Add, "proposed": plan.Proposed,
	})
}

// replacementPlan reads the role's set and plans its replacement. A role
// that does not exist answers 404, a built-in role 403 role_set_locked, and
// a role without a legacy name 409.
func (h *Handler) replacementPlan(ctx context.Context, q adminaccess.Querier, role string) (adminaccess.LegacyReplacementPlan, error) {
	var exists bool
	if err := q.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM public.auth_core__role WHERE mode = $1 AND name = $2)`,
		scopeAdministration, role).Scan(&exists); err != nil {
		return adminaccess.LegacyReplacementPlan{}, fmt.Errorf("read the role %s: %w", role, err)
	}
	if !exists {
		return adminaccess.LegacyReplacementPlan{}, matrixError{status: http.StatusNotFound, message: "no administration role is named " + role}
	}
	seeded, err := h.seededRoles(ctx, q, scopeAdministration, []string{role})
	if err != nil {
		return adminaccess.LegacyReplacementPlan{}, err
	}
	if len(seeded) > 0 {
		return adminaccess.LegacyReplacementPlan{}, adminaccess.SetLocked(seeded)
	}
	set, err := roleSet(ctx, q, scopeAdministration, scopeAdministration, role)
	if err != nil {
		return adminaccess.LegacyReplacementPlan{}, err
	}
	plan := adminaccess.PlanLegacyReplacement(set)
	if len(plan.Remove) == 0 {
		return plan, matrixError{status: http.StatusConflict, message: "the role " + role + " holds no legacy permission"}
	}
	return plan, nil
}

func cellsOf(role string, permissions []string) []grant {
	cells := make([]grant, 0, len(permissions))
	for _, permission := range permissions {
		cells = append(cells, grant{role: role, permission: permission})
	}
	return cells
}
