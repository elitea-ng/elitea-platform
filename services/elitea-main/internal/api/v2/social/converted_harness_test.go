package social_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The PostgreSQL tests of this package run on the converted catalogue
// (dbtest): a project is a GUID, a user, a role and a message stay numbers
// (ADR-0068). The helpers below seed the public tables that the project gate
// reads, with the ids the test names.

// socialProject is the project the test names by a small number.
func socialProject(n uint64) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(n) }

// newSocialDatabase is a private copy of the converted catalogue with a
// project for each number named.
func newSocialDatabase(t *testing.T, projects ...uint64) *dbtest.Database {
	t.Helper()
	db := dbtest.New(t)
	for _, n := range projects {
		db.CreateProject(t, socialProject(n), "social project")
	}
	return db
}

func seedContextForSocial() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 30*time.Second)
}

// seedSocialUser adds a user with the id the test names. A nil email or name
// is a column left empty.
func seedSocialUser(t *testing.T, pool *pgxpool.Pool, id objectids.UserID, email, name any, suspended bool) {
	t.Helper()
	ctx, cancel := seedContextForSocial()
	defer cancel()
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__user (id, email, name, suspended) VALUES ($1, $2, $3, $4)
ON CONFLICT (id) DO UPDATE SET email = EXCLUDED.email, name = EXCLUDED.name, suspended = EXCLUDED.suspended`,
		id, email, name, suspended); err != nil {
		t.Fatalf("seed user %s: %v", id, err)
	}
}

// seedProjectRole adds a role of a project with the permissions named.
func seedProjectRole(t *testing.T, pool *pgxpool.Pool, project objectids.ProjectID, roleID objectids.RoleID, name string, permissions ...string) {
	t.Helper()
	ctx, cancel := seedContextForSocial()
	defer cancel()
	if _, err := pool.Exec(ctx, `INSERT INTO public.auth_core__project_role (id, project_id, name) VALUES ($1, $2, $3)`,
		roleID, project, name); err != nil {
		t.Fatalf("seed project role %s: %v", name, err)
	}
	for _, permission := range permissions {
		if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__project_role_permission (project_id, role_id, permission) VALUES ($1, $2, $3)`,
			project, roleID, permission); err != nil {
			t.Fatalf("seed permission %s of role %s: %v", permission, name, err)
		}
	}
}

// grantProjectRole makes a user a member of a project through a role.
func grantProjectRole(t *testing.T, pool *pgxpool.Pool, project objectids.ProjectID, userID objectids.UserID, roleID objectids.RoleID) {
	t.Helper()
	ctx, cancel := seedContextForSocial()
	defer cancel()
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id) VALUES ($1, $2, $3)`,
		project, userID, roleID); err != nil {
		t.Fatalf("grant role %d to user %s: %v", roleID, userID, err)
	}
}

// suspendProject marks a project suspended.
func suspendProject(t *testing.T, pool *pgxpool.Pool, project objectids.ProjectID) {
	t.Helper()
	ctx, cancel := seedContextForSocial()
	defer cancel()
	if _, err := pool.Exec(ctx, `UPDATE centry.project SET suspended = true WHERE id = $1`, project); err != nil {
		t.Fatalf("suspend project %s: %v", project, err)
	}
}

// grantPermission adds one permission to a role that exists.
func grantPermission(t *testing.T, pool *pgxpool.Pool, project objectids.ProjectID, roleID objectids.RoleID, permission string) {
	t.Helper()
	ctx, cancel := seedContextForSocial()
	defer cancel()
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__project_role_permission (project_id, role_id, permission) VALUES ($1, $2, $3)`,
		project, roleID, permission); err != nil {
		t.Fatalf("grant %s to role %d: %v", permission, roleID, err)
	}
}

// tenantOf is the tenant schema of a project: p_ and the 32 hexadecimal digits.
func tenantOf(project objectids.ProjectID) string {
	return "p_" + strings.ReplaceAll(project.String(), "-", "")
}
