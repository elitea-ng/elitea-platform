// Package projectaccess owns the SQL meaning of "this user may act inside this
// project". It is the one definition shared by the HTTP gate
// (internal/api/middleware RequireProjectAccess) and by writes that must make
// the same decision inside their own statement, so the two cannot drift.
//
// The rule: the user is not suspended, the project is not suspended, and the
// user holds a role assignment in the project or holds the central
// `super_admin` role in the `administration` mode. auth_core__role is UNIQUE
// (name, mode), so a database also carries `super_admin` in the `default` and
// `developer` modes; only the administration mode grants cross-project access.
//
// The administrator branch tests the role NAME on purpose (ADR-0059 decision
// 7, "Checks by role name", story R0.13): an elevation gives permissions, not
// the name, so break-glass repairs the platform and does not open project
// content, and a custom role does not either, whatever it holds. Do not turn
// it into a permission check. internal/api/middleware's
// project_authorization_elevation_postgres_integration_test.go pins it, and
// internal/api/testdata/role_name_literals.reviewed lists it as kept.
//
// Suspension is the same refusal the default-mode RBAC resolver makes
// (internal/infra/legacyrbac/postgres.go requireUser and requireActiveProject):
// a suspended account acts nowhere and a suspended project grants nothing, the
// administrator branch included. Evaluated inside the effect's own statement,
// a suspension that lands after the route gate still refuses the write.
package projectaccess

import (
	"fmt"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/assistantproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/provisionalgrants"
)

// Membership returns a boolean SQL expression that is true when the user bound
// at placeholder userParam may act inside the project bound at projectParam.
// The project placeholder is a GUID and so is the user one. The expression reads only shared tables (the
// auth tables and centry.project); it never names a tenant schema, so it is
// safe to evaluate for a project whose schema does not exist.
//
// Suspension refuses when it is anything but false, so a NULL flag fails
// closed. A user or project with no row is not refused by the suspension
// terms: an assignment row cannot outlive its user, and an unknown project is
// answered by ProjectExists on the administrator branch (404, not 403).
//
// The administrator branch does not admit the admin assistant's hidden project
// (ADR-0064 section 4): nobody opens it through a project route, the
// administrator included. Its own routes fix the project.
//
// A membership given under an elevation that is still active admits too
// (ADR-0059 R2.12b): the rows of provisionalgrants.MembershipRows, the same
// fragment the resolver's project queries union, evaluated at now(). The
// suspension terms above bind it like any member.
func Membership(projectParam, userParam int) string {
	return MembershipAt(projectParam, userParam, "now()")
}

// MembershipAt is Membership with the provisional memberships evaluated at
// the SQL time expression at (a placeholder such as "$3"), for a test clock.
func MembershipAt(projectParam, userParam int, at string) string {
	return fmt.Sprintf(`(NOT EXISTS (
					SELECT 1 FROM auth_core__user
					WHERE id = $%[2]d AND suspended IS NOT FALSE
				) AND NOT EXISTS (
					SELECT 1 FROM centry.project
					WHERE id = $%[1]d AND suspended IS NOT FALSE
				) AND EXISTS (
					SELECT 1 FROM auth_core__project_user_role
					WHERE project_id = $%[1]d AND user_id = $%[2]d
					UNION ALL
					SELECT 1
					FROM auth_core__user_role ur
					JOIN auth_core__role role ON role.id = ur.role_id
					WHERE ur.user_id = $%[2]d AND role.name = 'super_admin'
						AND role.mode = 'administration'
						AND %[4]s
					UNION ALL
					SELECT 1 FROM %[3]s AS provisional
					WHERE provisional.project_id = $%[1]d AND provisional.user_id = $%[2]d
				))`, projectParam, userParam, provisionalgrants.MembershipRows(at),
		assistantproject.NotHidden(fmt.Sprintf("$%d", projectParam)))
}

// ProjectExists returns a boolean SQL expression that is true when
// centry.project holds a row for the project bound at projectParam. A member
// always implies existence, so it only matters on the administrator branch,
// which admits every project id.
func ProjectExists(projectParam int) string {
	return fmt.Sprintf(`EXISTS (SELECT 1 FROM centry.project WHERE id = $%d)`, projectParam)
}
