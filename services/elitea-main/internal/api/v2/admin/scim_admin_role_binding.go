package admin

// SCIM group bindings to ADMINISTRATION roles (ADR-0059 R4.4a, issue 2550).
//
// # Why a binding to an administration role is a trust decision
//
// A binding gives its role to whoever the identity provider puts into the
// group, long after the binding is written. A group bound to `llm_manager`
// makes the directory's group owner the one who decides who manages the LLM
// estate. So:
//
//   - only a holder of identity.sso.trust.manage by a standing role (in
//     practice a global administrator) creates, changes or deletes such a
//     binding; `admin` and identity.sso.settings.manage do not;
//   - no elevation does it, at any level and on any path: 403
//     elevation_restricted (ADR-0059 decision 5, `deny`);
//   - `super_admin` and `admin` are never bound to a group, and neither is a
//     role without a built-in seed row (a custom role, or a custom role that
//     uses a built-in name): 403 role_not_bindable. The store checks the seed
//     row (scimdirectory.bindableAdministrationRole).
//
// The action table classes every binding write `critical` and `deny`
// (adminaccess action_rows.go). Its route gate admits the settings name, so
// that this handler writes the refusal of the trust rule with its own code and
// audit action, as the identity provider trust gate does.

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// The refusal codes of an administration binding. Clients key their message
// on these, so they are stable.
const (
	// CodeSCIMAdminBindingTrustRequired: the caller does not hold
	// identity.sso.trust.manage by a standing role, and the write creates,
	// changes or deletes a binding to an administration role.
	CodeSCIMAdminBindingTrustRequired = "scim_admin_binding_trust_required"
	// CodeRoleNotBindable: the administration role cannot be bound to a group
	// (super_admin, admin, or a role with no built-in seed row).
	CodeRoleNotBindable = "role_not_bindable"
)

// administrationBindingRule is the rule of an administration binding write
// for caller. role is the role the write gives, "" for a write that only
// takes one (a move away from, or a delete of, an administration binding).
func administrationBindingRule(caller adminaccess.Caller, role string) *adminaccess.Refusal {
	if caller.Elevated {
		return &adminaccess.Refusal{
			Code: adminaccess.CodeElevationRestricted,
			Message: "an elevation cannot bind a group to an administration role, or change or remove " +
				"such a binding: a global administrator does it without an elevation",
		}
	}
	if !caller.SuperAdmin && !caller.Administration[adminaccess.IdentitySSOTrustManage] {
		return &adminaccess.Refusal{
			Code: CodeSCIMAdminBindingTrustRequired,
			Message: "a group bound to an administration role gives that role to whoever the identity " +
				"provider puts into the group, so only a global administrator writes, changes or " +
				"removes such a binding",
			Role:        role,
			Permissions: []string{adminaccess.IdentitySSOTrustManage},
		}
	}
	if role == adminaccess.RoleSuperAdmin || role == adminaccess.RoleAdmin {
		return roleNotBindable(role, "a group never gives super_admin or admin: whoever fills the "+
			"group would become a global administrator")
	}
	return nil
}

// roleNotBindable is the refusal of a role no group may give.
func roleNotBindable(role, reason string) *adminaccess.Refusal {
	return &adminaccess.Refusal{
		Code:    CodeRoleNotBindable,
		Message: "the administration role cannot be bound to a group: " + reason,
		Role:    role,
	}
}

// writeBindingRefusal writes a refusal of a binding write through the writer
// of its rule: an elevation refusal through the elevation rule's writer (audit
// action admin.elevation_restricted), every other through the role rule's
// writer (role.escalation_refused, or role.last_administrator_refused).
func writeBindingRefusal(w http.ResponseWriter, r *http.Request, refusal *adminaccess.Refusal) {
	if refusal.Code == adminaccess.CodeElevationRestricted {
		name := r.Method + " " + r.URL.Path
		if route := chi.RouteContext(r.Context()); route != nil && route.RoutePattern() != "" {
			name = r.Method + " " + route.RoutePattern()
		}
		adminaccess.WriteElevationRefusal(w, r, name, refusal)
		return
	}
	adminaccess.Write(w, r, refusal)
}
