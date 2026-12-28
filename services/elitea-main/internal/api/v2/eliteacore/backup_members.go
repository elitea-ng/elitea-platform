package eliteacore

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

// BackupMembers is the members category of a backup and a restore (issue 3920).
// A restore only adds people who already have an account here. It never makes
// an account, never invites, never changes a member who is already in the
// project, and never changes a member that the identity provider manages. The
// roles it gives are limited to what the person who restores holds in the
// project: the rule of every other member change, without the exemption of a
// global administrator (the safer variant, for a job that runs without a request).
type BackupMembers struct{ h *Handler }

// NewBackupMembers builds the members access on the handler that owns the member code.
func NewBackupMembers(h *Handler) *BackupMembers { return &BackupMembers{h: h} }

var _ projectbackup.MembersAccess = (*BackupMembers)(nil)

// May says whether the person may read the members of the project and add some.
func (b *BackupMembers) May(ctx context.Context, project objectids.ProjectID, person objectids.UserID) (bool, error) {
	held, err := b.held(ctx, project, person)
	if err != nil {
		return false, err
	}
	for _, need := range []string{
		adminaccess.ConfigurationUsersUsersView, adminaccess.ConfigurationUsersUsersCreate, adminaccess.ConfigurationUsersUsersEdit,
	} {
		if !held[need] {
			return false, nil
		}
	}
	return true, nil
}

func (b *BackupMembers) held(ctx context.Context, project objectids.ProjectID, person objectids.UserID) (adminaccess.Set, error) {
	if b.h.permissionResolver == nil {
		return adminaccess.Set{}, nil
	}
	id := person.String()
	resolution, err := b.h.permissionResolver.ResolvePermissions(ctx, auth.User{ID: id, UserID: id}, auth.PermissionModeDefault, project.String())
	if errors.Is(err, auth.ErrPermissionDenied) {
		return adminaccess.Set{}, nil
	}
	if err != nil {
		return nil, err
	}
	return adminaccess.SetOf(resolution.Permissions...), nil
}

// Read lists the members with their roles. The reserved account, the internal
// roles and the provisional grants of an elevated operator are not members of
// the project in this sense and are not listed.
func (b *BackupMembers) Read(ctx context.Context, project objectids.ProjectID) ([]projectbackup.MemberRecord, error) {
	rows, err := b.h.pool.Query(ctx, `
SELECT member.id, member.email, role.name,
       EXISTS (SELECT 1 FROM elitea_auth.scim_group_members ledger
               JOIN elitea_auth.scim_group_bindings binding ON binding.id = ledger.binding_id
               WHERE ledger.user_id = assignment.user_id AND ledger.role_id = assignment.role_id
                 AND binding.project_id = assignment.project_id)
FROM auth_core__project_user_role assignment
JOIN auth_core__user member ON member.id = assignment.user_id
JOIN auth_core__project_role role ON role.id = assignment.role_id AND role.project_id = assignment.project_id
WHERE assignment.project_id = $1 AND role.name <> ALL($2::text[]) AND lower(member.email) <> lower($3)
ORDER BY member.id, role.name`, project, unassignableProjectRoleNames, adminaccess.ReservedBreakGlassEmail)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byUser := map[objectids.UserID]*projectbackup.MemberRecord{}
	var order []objectids.UserID
	for rows.Next() {
		var id objectids.UserID
		var email, role string
		var directory bool
		if err := rows.Scan(&id, &email, &role, &directory); err != nil {
			return nil, err
		}
		record, ok := byUser[id]
		if !ok {
			record = &projectbackup.MemberRecord{User: id.String(), Email: email}
			byUser[id] = record
			order = append(order, id)
		}
		record.Roles = append(record.Roles, role)
		record.DirectoryManaged = record.DirectoryManaged || directory
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]projectbackup.MemberRecord, 0, len(order))
	for _, id := range order {
		out = append(out, *byUser[id])
	}
	return out, nil
}

// Restore matches and, when write is true, adds the members. See MembersAccess.
func (b *BackupMembers) Restore(ctx context.Context, target objectids.ProjectID, person objectids.UserID, members []projectbackup.MemberRecord, write bool) (projectbackup.MembersOutcome, error) {
	var outcome projectbackup.MembersOutcome
	if len(members) == 0 {
		return outcome, nil
	}
	tx, err := b.h.pool.Begin(ctx)
	if err != nil {
		return outcome, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := adminaccess.LockRoleWrites(ctx, tx); err != nil {
		return outcome, err
	}
	var roleIDs map[string]objectids.RoleID
	var held adminaccess.Set
	if target.Valid() {
		if roleIDs, err = projectRoleIDsByName(ctx, tx, target); err != nil {
			return outcome, err
		}
		if held, err = b.held(ctx, target, person); err != nil {
			return outcome, err
		}
	}
	skip := func(reason string) {
		for index := range outcome.Skipped {
			if outcome.Skipped[index].Reason == reason {
				outcome.Skipped[index].Count++
				return
			}
		}
		outcome.Skipped = append(outcome.Skipped, projectbackup.Skipped{Category: projectbackup.CategoryMembers, Reason: reason, Count: 1})
	}
	required := map[string][]string{}
	for _, record := range members {
		if record.DirectoryManaged {
			skip(projectbackup.ReasonDirectoryManaged)
			continue
		}
		email := strings.ToLower(strings.TrimSpace(record.Email))
		if email == "" {
			skip(projectbackup.ReasonPersonErased)
			continue
		}
		if adminaccess.IsReservedBreakGlassEmail(email) {
			skip(projectbackup.ReasonPersonNotFound)
			continue
		}
		user, found, err := matchAccount(ctx, tx, record.User, email)
		if err != nil {
			return outcome, err
		}
		if !found {
			skip(projectbackup.ReasonPersonNotFound)
			outcome.NotFound = append(outcome.NotFound, email)
			continue
		}
		var give []objectids.RoleID
		if target.Valid() {
			var already int
			if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM auth_core__project_user_role WHERE project_id = $1 AND user_id = $2`, target, user).Scan(&already); err != nil {
				return outcome, err
			}
			if already > 0 {
				skip(projectbackup.ReasonAlreadyMember)
				continue
			}
			missingRole := false
			for _, name := range record.Roles {
				id, ok := roleIDs[name]
				if !ok || containsString(unassignableProjectRoleNames, name) {
					missingRole = true
					continue
				}
				give = append(give, id)
			}
			if len(give) == 0 {
				skip(projectbackup.ReasonRoleNotFound)
				continue
			}
			if missingRole {
				skip(projectbackup.ReasonRoleNotFound)
			}
			key := roleSetKey(give)
			perms, ok := required[key]
			if !ok {
				if perms, err = adminaccess.ProjectRolesPermissions(ctx, tx, target, give); err != nil {
					return outcome, err
				}
				required[key] = perms
			}
			if len(adminaccess.Missing(held, perms)) > 0 {
				skip(projectbackup.ReasonRoleAboveOwn)
				continue
			}
		}
		outcome.Added++
		if !write {
			continue
		}
		for _, role := range give {
			if _, err := tx.Exec(ctx, `INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
				VALUES ($1, $2, $3) ON CONFLICT (project_id, user_id, role_id) DO NOTHING`, target, user, role); err != nil {
				return outcome, err
			}
		}
	}
	sort.Strings(outcome.NotFound)
	if len(outcome.NotFound) > projectbackup.MaxMembers {
		outcome.NotFound = outcome.NotFound[:projectbackup.MaxMembers]
	}
	if !write {
		return outcome, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return outcome, err
	}
	return outcome, nil
}

// matchAccount finds the account of an archived member: the same id with the
// same address (this installation made the archive), else the same address. An
// address belongs to one account, so it cannot match two.
func matchAccount(ctx context.Context, tx pgx.Tx, archivedID, email string) (objectids.UserID, bool, error) {
	var id objectids.UserID
	if archived, ok := objectids.Param[objectids.UserID](archivedID); ok {
		err := tx.QueryRow(ctx, `SELECT id FROM auth_core__user WHERE id = $1 AND lower(email) = $2`, archived, email).Scan(&id)
		if err == nil {
			return id, true, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return id, false, err
		}
	}
	err := tx.QueryRow(ctx, `SELECT id FROM auth_core__user WHERE lower(email) = $1`, email).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return id, false, nil
	}
	return id, err == nil, err
}

func projectRoleIDsByName(ctx context.Context, tx pgx.Tx, project objectids.ProjectID) (map[string]objectids.RoleID, error) {
	rows, err := tx.Query(ctx, `SELECT id, name FROM auth_core__project_role WHERE project_id = $1`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]objectids.RoleID{}
	for rows.Next() {
		var id objectids.RoleID
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[name] = id
	}
	return out, rows.Err()
}

func roleSetKey(ids []objectids.RoleID) string {
	parts := make([]string, len(ids))
	for index, id := range ids {
		parts[index] = id.String()
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}
