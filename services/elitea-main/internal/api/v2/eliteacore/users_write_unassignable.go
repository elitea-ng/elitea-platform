package eliteacore

// Project roles that no client can assign (#4408).
//
// PUT /console/users/{mode}/{projectID} replaces the whole role set of a member.
// The roles an administrator can pick are the project's own; the internal
// `system` role is defined in every project but is offered to nobody. A client
// that sends only the roles it offers used to remove it. The write now keeps
// the unassignable roles a member holds, whatever the request says, and never
// gives one the member does not hold. Removing one is not a role edit.

import (
	"context"
	"slices"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// unassignableProjectRoleNames are the project role names no member write
// gives or takes. The web client's role list hides the same name.
var unassignableProjectRoleNames = []string{"system"}

// unassignableProjectRoleIDs are the ids of the project's unassignable roles.
func unassignableProjectRoleIDs(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID) ([]objectids.RoleID, error) {
	rows, err := tx.Query(ctx,
		`SELECT id FROM auth_core__project_role WHERE project_id = $1 AND name = ANY($2::text[])`,
		projectID, unassignableProjectRoleNames)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []objectids.RoleID{}
	for rows.Next() {
		var id objectids.RoleID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// keepUnassignableRoles answers, per user, the roles the user holds after a
// write of assignable: assignable plus the unassignable roles the user holds
// now. It reads in tx, under the role-writes lock, so the held set cannot
// change before the write.
func keepUnassignableRoles(
	ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, userIDs []objectids.UserID, assignable, reserved []objectids.RoleID,
) (map[objectids.UserID][]objectids.RoleID, error) {
	finals := make(map[objectids.UserID][]objectids.RoleID, len(userIDs))
	for _, userID := range userIDs {
		final := slices.Clone(assignable)
		if len(reserved) > 0 {
			held, err := adminaccess.MembersProjectRoleIDs(ctx, tx, projectID, []objectids.UserID{userID})
			if err != nil {
				return nil, err
			}
			for _, id := range held {
				if slices.Contains(reserved, id) && !slices.Contains(final, id) {
					final = append(final, id)
				}
			}
		}
		finals[userID] = final
	}
	return finals, nil
}
