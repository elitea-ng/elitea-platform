package nativeauth

// The project of a project MCP resource (ADR-0064 Amendment 2, A2.1). The
// session is bound to the project in its resource URI. The person must belong
// to that project when they consent, when they refresh, and at every call,
// where the roles are read from the database as they are then.

import (
	"context"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// ErrProjectAccessLost is a call to a project MCP resource by a person who is
// no longer a member of its project, or whose project is no longer active. It
// wraps auth.ErrCredentialRejected: the client refreshes, and the refresh
// refuses the audience.
var ErrProjectAccessLost = fmt.Errorf("%w: the person has no access to the project of this resource", auth.ErrCredentialRejected)

// projectRoles reads the person's roles in the project now, by name. An
// empty answer is no access: not a member, or the project is suspended, not
// created or gone. A role counts only when it belongs to the project of the
// assignment, as in the platform's own membership read. A membership that an
// active elevation gives is NOT counted: it is time-bound and a person under
// elevation is not a person an MCP client may act for, so it fails closed.
func projectRoles(ctx context.Context, q Querier, projectID objectids.ProjectID, userID objectids.UserID) ([]string, error) {
	rows, err := q.Query(ctx, `
		SELECT DISTINCT role.name
		FROM public.auth_core__project_user_role AS assignment
		JOIN public.auth_core__project_role AS role
		  ON role.id = assignment.role_id AND role.project_id = assignment.project_id
		JOIN centry.project AS project ON project.id = assignment.project_id
		WHERE assignment.project_id = $1 AND assignment.user_id = $2
		  AND project.suspended IS FALSE AND project.create_success IS TRUE
		ORDER BY 1`, projectID, userID)
	if err != nil {
		return nil, fmt.Errorf("read the roles in the project: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the roles in the project: %w", err)
	}
	return names, nil
}

// admitProjectMember refuses a person who has no role in the project of the
// resource. The answer is ErrInvalidTarget, the same as for a project that
// does not exist, so that consent never says whether a project exists.
func admitProjectMember(ctx context.Context, q Querier, resource Resource, person ResourcePerson) error {
	if !resource.ProjectID.Valid() {
		return ErrInvalidTarget
	}
	roles, err := projectRoles(ctx, q, resource.ProjectID, person.UserID)
	if err != nil {
		return unavailable("read the project membership", err)
	}
	if len(roles) == 0 {
		return ErrInvalidTarget
	}
	return nil
}

// projectCall reads the live access of a call to a project resource: the
// project and the roles the person holds in it now.
func projectCall(ctx context.Context, q Querier, resource Resource, userID objectids.UserID) (projectID string, roles []string, err error) {
	roles, err = projectRoles(ctx, q, resource.ProjectID, userID)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %w", auth.ErrCredentialValidationUnavailable, err)
	}
	if len(roles) == 0 {
		return "", nil, ErrProjectAccessLost
	}
	return resource.ProjectID.String(), roles, nil
}

// admitDefaultProject holds a session's default project to the audience it is
// made for (ADR-0064 A2.8). A model endpoint session needs one, and the person
// must belong to it now, in the transaction that makes the session; any other
// audience has none. The answer is ErrInvalidTarget, which the token endpoint
// reads as it reads an audience it does not serve, so it names no project.
func (s *Store) admitDefaultProject(ctx context.Context, q Querier, audience *Resource, userID objectids.UserID, projectID objectids.ProjectID) error {
	if audience == nil {
		if projectID.Valid() {
			return ErrInvalidTarget
		}
		return nil
	}
	if audience.Kind != ResourceModel {
		if projectID.Valid() {
			return ErrInvalidTarget
		}
		return nil
	}
	if !projectID.Valid() {
		return ErrInvalidTarget
	}
	roles, err := projectRoles(ctx, q, projectID, userID)
	if err != nil {
		return unavailable("read the default project membership", err)
	}
	if len(roles) == 0 {
		return ErrInvalidTarget
	}
	return nil
}
