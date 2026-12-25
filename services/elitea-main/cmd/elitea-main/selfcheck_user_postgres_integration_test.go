package main

// The self-check's test identity on a converted database. CI-only: skipped
// without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	v2projects "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projects"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
)

// The project list refuses an account that may view no project of its own, on a
// healthy server too. An upgrade of a deployment whose lowest-numbered account
// has no membership was returned for that reason, so the check must pass over it.
func TestSelfCheckUserMayViewAProjectOfItsOwn(t *testing.T) {
	ctx := context.Background()
	db := dbtest.New(t)
	db.Exec(t, `DELETE FROM public.auth_core__project_user_role`)

	_, found, err := selfCheckUser(ctx, db.Pool)
	require.NoError(t, err)
	require.False(t, found, "nobody belongs to a project, so nobody can be the test identity")

	project := db.CreateProject(t, objectids.ProjectIDFromTestNumber(4242), "")
	outsider := db.SeedUser(t, "outsider@example.com", "Outsider")
	reader := db.SeedUser(t, "reader@example.com", "Reader")
	member := db.SeedUser(t, "member@example.com", "Member")
	db.Exec(t, `INSERT INTO public.auth_core__project_role (id, project_id, name) VALUES ('00000000-0000-0000-0000-000000990001', $1, 'selfcheck-other'), ('00000000-0000-0000-0000-000000990002', $1, 'selfcheck-viewer')`, project)
	db.Exec(t, `INSERT INTO public.auth_core__project_role_permission (project_id, role_id, permission) VALUES ($1, '00000000-0000-0000-0000-000000990001', 'models.something.else'), ($1, '00000000-0000-0000-0000-000000990002', $2)`,
		project, v2projects.CurrentProjectListPermission)
	db.Exec(t, `INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id) VALUES ($1, $2, '00000000-0000-0000-0000-000000990001'), ($1, $3, '00000000-0000-0000-0000-000000990002')`, project, reader, member)

	got, found, err := selfCheckUser(ctx, db.Pool)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, member, got)

	// The query and the gate of the route must agree on each account.
	resolver := legacyrbac.NewPostgresResolver(db.Pool)
	for id, want := range map[objectids.UserID]bool{outsider: false, reader: false, member: true} {
		text := id.String()
		resolution, err := resolver.ResolveMembershipPermissions(ctx,
			auth.User{ID: text, UserID: text, CredentialKind: auth.CredentialKindSession}, auth.PermissionModeDefault)
		require.NoError(t, err)
		if want {
			require.Contains(t, resolution.Permissions, v2projects.CurrentProjectListPermission)
		} else {
			require.NotContains(t, resolution.Permissions, v2projects.CurrentProjectListPermission)
		}
	}

	db.Exec(t, `UPDATE centry.project SET suspended = true WHERE id = $1`, project)
	_, found, err = selfCheckUser(ctx, db.Pool)
	require.NoError(t, err)
	require.False(t, found, "a suspended project gives nobody a view")
}
