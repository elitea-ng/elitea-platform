package scimdirectory

// The ADMINISTRATION half of the group binding (ADR-0059 R4.4a, issue 2550):
// a group bound to a central administration role, such as `llm_manager`,
// rather than to a project role.
//
// # Which roles a group may give
//
// Only a built-in role: one with a seed row in elitea_auth.admin_role_seeds
// marked `declared`, other than `super_admin` and `admin`. A group is filled
// by the identity provider long after the binding is written, so the binding
// is a trust decision, and:
//
//   - `super_admin` and `admin` are never given by a group;
//   - a custom role, a custom role that uses a built-in name (no seed row),
//     an `unassignable` role (`system`) and an `as_found` role (`editor`,
//     `viewer` on a legacy-backed database) are not bindable.
//
// The admin route checks who may write such a binding (only a holder of
// identity.sso.trust.manage, never under an elevation); this file checks the
// role, at the write and again at every push.
//
// # The grant, the removal and the history
//
// Every change goes through rolegrants, the single writer of central role
// assignments, with the source `scim` and the binding id as the source
// reference, and appends one admin.access.changed event in the same
// transaction. The ledger row (binding, user) in elitea_auth.scim_group_members
// marks the assignment as managed: the assignment routes refuse to remove it
// (managedRoles, in internal/api/v2/admin).
//
// A person removed from the group loses the role unless it still has another
// source: a second administration binding that claims it, or a grant whose
// latest history row has a source other than `scim` (a console, api, operator,
// bootstrap or review grant). The history decides, because only the history
// records who gave the role.
//
// # The last administrator
//
// Every write that can take an administration role takes
// adminaccess.BeginLastAdministratorGuard first and checks it before the
// commit: a group change that would remove the last administrator is refused
// whole (ADR-0059 R0.11).

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess/rolegrants"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit/accessevent"
)

// The binding modes (shared 0291).
const (
	// BindingModeProject: the binding gives a role of one project.
	BindingModeProject = "project"
	// BindingModeAdministration: the binding gives a central administration
	// role; it names no project.
	BindingModeAdministration = "administration"
)

// RoleNotBindableError reports an administration role that no group may give.
type RoleNotBindableError struct {
	RoleName string
	Reason   string
}

func (e RoleNotBindableError) Error() string {
	return fmt.Sprintf("scimdirectory: the administration role %q cannot be bound to a group: %s", e.RoleName, e.Reason)
}

// The reasons of a RoleNotBindableError. Each is a full clause an operator
// reads.
const (
	notBindableTopRole = "a group never gives super_admin or admin: whoever fills the group would " +
		"become a global administrator"
	notBindableUnknown = "the deployment defines no administration role of that name"
	notBindableCustom  = "only a built-in role can be bound, and this role has no built-in record " +
		"(a custom role, or a custom role that uses a built-in name)"
	notBindableMarker = "the built-in role is not assignable to a group"
)

// bindableAdministrationRole answers the auth_core__role id of an
// administration role that a group may give, or a RoleNotBindableError.
func bindableAdministrationRole(ctx context.Context, q queryRower, roleName string) (objectids.RoleID, error) {
	if roleName == adminaccess.RoleSuperAdmin || roleName == adminaccess.RoleAdmin {
		return objectids.RoleID{}, RoleNotBindableError{RoleName: roleName, Reason: notBindableTopRole}
	}
	var seeded bool
	if err := q.QueryRow(ctx,
		`SELECT to_regclass('elitea_auth.admin_role_seeds') IS NOT NULL`).Scan(&seeded); err != nil {
		return objectids.RoleID{}, err
	}
	if !seeded {
		// Without the built-in record no role is built-in.
		return objectids.RoleID{}, RoleNotBindableError{RoleName: roleName, Reason: notBindableCustom}
	}
	var (
		roleID objectids.RoleID
		marker *string
	)
	err := q.QueryRow(ctx, `
SELECT role.id, seed.marker
FROM public.auth_core__role AS role
LEFT JOIN elitea_auth.admin_role_seeds AS seed ON seed.role_id = role.id
WHERE role.mode = $1 AND role.name = $2`, adminaccess.ModeAdministration, roleName).Scan(&roleID, &marker)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return objectids.RoleID{}, RoleNotBindableError{RoleName: roleName, Reason: notBindableUnknown}
	case err != nil:
		return objectids.RoleID{}, err
	case marker == nil:
		return objectids.RoleID{}, RoleNotBindableError{RoleName: roleName, Reason: notBindableCustom}
	case *marker != string(adminaccess.MarkerDeclared):
		return objectids.RoleID{}, RoleNotBindableError{RoleName: roleName, Reason: notBindableMarker}
	}
	return roleID, nil
}

// adminOrigin is the history origin of a change a binding makes: the source
// `scim` with the binding id. actor is the administrator who wrote the binding
// when the change comes from the admin route, and 0 for a push.
func adminOrigin(binding Group, actor objectids.UserID) rolegrants.Origin {
	return rolegrants.Origin{
		ActorUserID: actor,
		Source:      rolegrants.SourceSCIM,
		SourceRef:   binding.ID.String(),
	}
}

// grantAdminMembers gives each member the bound administration role.
func (s *Store) grantAdminMembers(ctx context.Context, tx pgx.Tx, binding Group, members []objectids.UserID, actor objectids.UserID) error {
	if len(members) == 0 {
		return nil
	}
	roleID, err := bindableAdministrationRole(ctx, tx, binding.RoleName)
	if err != nil {
		return err
	}
	for _, member := range members {
		var exists bool
		if err := tx.QueryRow(ctx,
			`SELECT true FROM auth_core__user WHERE id = $1`, member).Scan(&exists); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return UnknownMemberError{Value: fmt.Sprint(member)}
			}
			return err
		}
		before, err := adminaccess.UserCentralRoles(ctx, tx, member, adminaccess.ModeAdministration)
		if err != nil {
			return err
		}
		created, err := rolegrants.Grant(ctx, tx, member, adminaccess.ModeAdministration,
			binding.RoleName, adminOrigin(binding, actor))
		if errors.Is(err, rolegrants.ErrReservedAccount) {
			return &ProtectedError{Reason: "the member " + member.String() +
				" is the reserved break-glass account, which holds no role"}
		}
		if err != nil {
			return err
		}
		claimed := created
		if !created {
			// The same rule as a project binding: a role another binding gave is
			// still a role SCIM gave.
			if err := tx.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1 FROM elitea_auth.scim_group_members AS member
    JOIN elitea_auth.scim_group_bindings AS other ON other.id = member.binding_id
    WHERE other.mode = $3 AND member.user_id = $1 AND member.role_id = $2 AND member.granted
)`, member, roleID, BindingModeAdministration).Scan(&claimed); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO elitea_auth.scim_group_members (binding_id, user_id, role_id, granted)
			 VALUES ($1, $2, $3, $4)
			 ON CONFLICT (binding_id, user_id) DO UPDATE
			     SET role_id = EXCLUDED.role_id,
			         granted = elitea_auth.scim_group_members.granted OR EXCLUDED.granted`,
			binding.ID, member, roleID, claimed); err != nil {
			return err
		}
		if created {
			if err := s.appendAdminRoleChange(ctx, tx, member, before, actor); err != nil {
				return err
			}
		}
	}
	return nil
}

// revokeAdminMembers withdraws the claim of this binding on each member, and
// takes the role when nothing else gives it.
func (s *Store) revokeAdminMembers(ctx context.Context, tx pgx.Tx, binding Group, members []objectids.UserID, actor objectids.UserID) error {
	for _, member := range members {
		var roleID objectids.RoleID
		err := tx.QueryRow(ctx,
			`DELETE FROM elitea_auth.scim_group_members
			  WHERE binding_id = $1 AND user_id = $2
			  RETURNING role_id`,
			binding.ID, member).Scan(&roleID)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // the group never claimed this person
		}
		if err != nil {
			return err
		}
		var roleName string
		err = tx.QueryRow(ctx, `SELECT name FROM public.auth_core__role WHERE id = $1 AND mode = $2`,
			roleID, adminaccess.ModeAdministration).Scan(&roleName)
		if errors.Is(err, pgx.ErrNoRows) {
			continue // the role is gone, and its assignments with it
		}
		if err != nil {
			return err
		}
		keep, err := adminRoleHasOtherSource(ctx, tx, member, roleID, roleName)
		if err != nil {
			return err
		}
		if keep {
			continue
		}
		if err := guardPendingReviewer(ctx, tx, member, roleName, actor); err != nil {
			return err
		}
		before, err := adminaccess.UserCentralRoles(ctx, tx, member, adminaccess.ModeAdministration)
		if err != nil {
			return err
		}
		removed, err := rolegrants.Revoke(ctx, tx, member, adminaccess.ModeAdministration,
			roleName, adminOrigin(binding, actor))
		if err != nil {
			return err
		}
		if removed {
			if err := s.appendAdminRoleChange(ctx, tx, member, before, actor); err != nil {
				return err
			}
		}
	}
	return nil
}

// guardPendingReviewer applies the pending-reviewer rule (ADR-0059 R2.9a) to
// a removal that takes access.breakglass.review from the member: the same rule
// as the console's. A push from the identity provider has no standing
// super_admin behind it, so it is refused (*adminaccess.Refusal, code
// elevation_pending_reviewer) until the review ends. A move or a delete of
// the binding by a global administrator (actor; the admin route allowed it
// only to a standing holder of identity.sso.trust.manage, which only
// super_admin holds) is allowed, and listed in each pending review.
func guardPendingReviewer(ctx context.Context, tx pgx.Tx, member objectids.UserID, roleName string, actor objectids.UserID) error {
	takes, err := adminaccess.RolesTakePermission(ctx, tx, adminaccess.ModeAdministration, member,
		[]string{roleName}, nil, adminaccess.AccessBreakglassReview)
	if err != nil || !takes {
		return err
	}
	caller := adminaccess.Caller{UserID: actor, SuperAdmin: actor.Valid()}
	refusal, err := adminaccess.GuardPendingReviewer(ctx, tx, caller, member,
		adminaccess.ReviewerChangeRoleRemoved, time.Now())
	if err != nil {
		return err
	}
	if refusal != nil {
		return refusal
	}
	return nil
}

// adminRoleHasOtherSource reports whether the person keeps the role when this
// binding lets go: another administration binding still claims it, or the
// latest grant of it in the history came from somewhere other than SCIM. A
// role with no grant row at all predates the history (or came from a
// migration) and was not given by a group, so it is kept too.
func adminRoleHasOtherSource(ctx context.Context, tx pgx.Tx, member objectids.UserID, roleID objectids.RoleID, roleName string) (bool, error) {
	var claimed bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1 FROM elitea_auth.scim_group_members AS member
    JOIN elitea_auth.scim_group_bindings AS other ON other.id = member.binding_id
    WHERE other.mode = $3 AND member.user_id = $1 AND member.role_id = $2
)`, member, roleID, BindingModeAdministration).Scan(&claimed); err != nil {
		return false, err
	}
	if claimed {
		return true, nil
	}
	var source string
	err := tx.QueryRow(ctx, `
SELECT source FROM elitea_auth.admin_role_grants
WHERE user_id = $1 AND role_mode = $2 AND role_name = $3 AND action = $4
ORDER BY seq DESC LIMIT 1`,
		member, adminaccess.ModeAdministration, roleName, rolegrants.ActionGranted).Scan(&source)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return source != rolegrants.SourceSCIM, nil
}

// appendAdminRoleChange appends the admin.access.changed event of one
// person's administration roles, in the transaction of the change.
func (s *Store) appendAdminRoleChange(ctx context.Context, tx pgx.Tx, member objectids.UserID, before []string, actor objectids.UserID) error {
	after, err := adminaccess.UserCentralRoles(ctx, tx, member, adminaccess.ModeAdministration)
	if err != nil {
		return err
	}
	appender := s.accessAudit
	if appender == nil {
		appender, err = securityaudit.NewPostgresAppender(auditSource)
		if err != nil {
			return err
		}
	}
	change := securityaudit.AdminAccessChanged{
		ActorUserID: actor,
		SubjectType: "user",
		SubjectID:   member.String(),
		Change: securityaudit.AccessChange{
			Kind:   securityaudit.AccessRoleAssignment,
			Mode:   adminaccess.ModeAdministration,
			Source: rolegrants.SourceSCIM,
			Before: nonNilStrings(before),
			After:  nonNilStrings(after),
		},
	}
	if actor.Valid() {
		// An administrator's binding write: the event carries the request's
		// credential reference, elevation and trace id, as a console write's
		// does. A push carries none: its actor is the identity provider.
		change = accessevent.FromRequest(ctx, change)
	}
	change, err = adminaccess.WithLockedRoles(ctx, tx, change)
	if err != nil {
		return err
	}
	return appender.Append(ctx, tx, securityaudit.NewAdminAccessChanged(change))
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
