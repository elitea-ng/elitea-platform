package eliteacore

// The member writes of a central route under an elevation (ADR-0059
// decision 5, "A project membership given under an elevation is
// provisional"; story R2.12b, issue 2606). See adminaccess/provisional.go.

import (
	"context"
	"slices"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// provisionalMember is one person a membership was given to under an
// elevation that is still active, in the project's member listing: the
// project's own administrators see who was let in, marked. Not paged: the
// listing's rows and total stay the standing members.
type provisionalMember struct {
	ID          string           `json:"id"`
	Email       string           `json:"email"`
	Name        string           `json:"name"`
	Roles       []string         `json:"roles"`
	ElevationID string           `json:"elevation_id"`
	GrantedBy   objectids.UserID `json:"granted_by"`
	Provisional bool             `json:"provisional"`
}

// provisionalMembers answers the provisional members of the project, by
// person; a read failure answers none (the listing degrades as its own reads
// do).
func (h *Handler) provisionalMembers(ctx context.Context, projectID objectids.ProjectID) []provisionalMember {
	out := []provisionalMember{}
	grants, err := adminaccess.ProvisionalProjectMembers(ctx, h.pool, projectID, time.Now())
	if err != nil || len(grants) == 0 {
		return out
	}
	byUser := map[objectids.UserID]int{}
	ids := []objectids.UserID{}
	for _, grant := range grants {
		i, seen := byUser[grant.UserID]
		if !seen {
			i = len(out)
			byUser[grant.UserID] = i
			ids = append(ids, grant.UserID)
			out = append(out, provisionalMember{ID: grant.UserID.String(), Roles: []string{},
				ElevationID: grant.ElevationID.String(), GrantedBy: grant.GrantedBy, Provisional: true})
		}
		if !slices.Contains(out[i].Roles, grant.ProjectRoleName) {
			out[i].Roles = append(out[i].Roles, grant.ProjectRoleName)
		}
	}
	rows, err := h.pool.Query(ctx,
		`SELECT id, COALESCE(email, ''), COALESCE(name, '') FROM auth_core__user WHERE id = ANY($1::uuid[])`, objectids.PGs(ids))
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id objectids.UserID
		var email, name string
		if rows.Scan(&id, &email, &name) == nil {
			out[byUser[id]].Email, out[byUser[id]].Name = email, name
		}
	}
	return out
}

// replaceMemberRoles makes roleIDs the user's roles in the project, the
// standing write of the update: the rows go and come straight back in the
// transaction, so the user never stops being a member.
func replaceMemberRoles(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, userID objectids.UserID, roleIDs []objectids.RoleID) error {
	if _, err := tx.Exec(ctx,
		`DELETE FROM auth_core__project_user_role WHERE project_id = $1 AND user_id = $2`,
		projectID, userID); err != nil {
		return err
	}
	for _, roleID := range roleIDs {
		if _, err := tx.Exec(ctx,
			`INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
			 VALUES ($1, $2, $3) ON CONFLICT (project_id, user_id, role_id) DO NOTHING`,
			projectID, userID, roleID); err != nil {
			return err
		}
	}
	return nil
}

// replaceMemberRolesProvisionally is the update under an elevation: a role
// of roleIDs the user does not hold in the project is a provisional grant of
// the caller's elevation, and a held role that is not in roleIDs is removed,
// a standing removal that the restriction rule flags for the review. A role
// held and asked for is left as it is. It answers the roles given
// provisionally, none when the person held them all.
func replaceMemberRolesProvisionally(
	ctx context.Context, tx pgx.Tx, caller adminaccess.Caller, projectID objectids.ProjectID, userID objectids.UserID, roleIDs []objectids.RoleID,
) ([]objectids.RoleID, error) {
	held, err := adminaccess.MembersProjectRoleIDs(ctx, tx, projectID, []objectids.UserID{userID})
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM auth_core__project_user_role
		 WHERE project_id = $1 AND user_id = $2 AND NOT (role_id = ANY($3::uuid[]))`,
		projectID, userID, objectids.PGs(roleIDs)); err != nil {
		return nil, err
	}
	given := slices.DeleteFunc(slices.Clone(roleIDs), func(id objectids.RoleID) bool { return slices.Contains(held, id) })
	if len(given) == 0 {
		return nil, nil
	}
	if err := adminaccess.GiveProvisionalMembership(ctx, tx, caller, projectID, userID, given, time.Now()); err != nil {
		return nil, err
	}
	return given, nil
}
