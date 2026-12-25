package admin_test

// Acceptance for gating the admin panel's READ surface, and for the migration
// that has to land with it.
//
// `GET /admin/auth_users/{mode}` returns id, name, email, last_login,
// suspended and administration role for every row of auth_core__user. It had
// no permission middleware, so any authenticated session could read the whole
// global user list — ~30k rows on the legacy dev database — while its legacy
// original (legacy/plugins/admin/api/v2/auth_users.py) gates `get()` on
// `admin.auth.users`, the same permission it requires for `post()`.
//
// Unit A14 gated the writes and left this read open on purpose: no deployment
// bootstrapped by elitea-migrate had a single administration-mode role, so
// `legacyrbac.PostgresResolver` resolved every central permission to the empty
// set and a gated read would have answered 403 to everyone. That is why the
// tests here are NOT just "403 without, 200 with". A hand-granted permission
// would prove the middleware works and say nothing about whether any real
// deployment can still reach the page. So the grants under test are the ones a
// fresh install holds, read through the real `legacyrbac.PostgresResolver` and
// the real `middleware.RequireCentralPermissions` — not a stub resolver.
//
// migrations/shared/0060_admin_central_rbac.sql runs before the ids become
// GUIDs, so its own tests run it on a database whose ids are still numbers.
//
// Requires a PostgreSQL to create an isolated database in; skipped otherwise,
// like every other *_postgres_integration_test.go in this service.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const adminCentralRBACMigration = "shared/0060_admin_central_rbac.sql"

// gatedAuthUsersRouter mounts the listing exactly as internal/api/router.go
// does — same middleware constructor, same mode, same permission — over the
// REAL database-backed resolver. Nothing here is a test double except the
// principal, which stands in for the authentication middleware that would have
// put it in the context.
func gatedAuthUsersRouter(pool *pgxpool.Pool, principal auth.User) chi.Router {
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), principal)))
		})
	})
	router.With(middleware.RequireCentralPermissions(
		legacyrbac.NewPostgresResolver(pool),
		auth.PermissionModeAdministration,
		"admin.auth.users",
	)).Get("/admin/auth_users/{mode}", admin.NewHandler(pool).AuthUsers)
	return router
}

func getAuthUsers(t *testing.T, pool *pgxpool.Pool, id objectids.UserID) *httptest.ResponseRecorder {
	t.Helper()
	principal := auth.User{ID: id.String(), UserID: id.String(), CredentialKind: auth.CredentialKindSession}
	recorder := httptest.NewRecorder()
	gatedAuthUsersRouter(pool, principal).ServeHTTP(
		recorder,
		httptest.NewRequest(http.MethodGet, "/admin/auth_users/administration?limit=100&offset=0", nil),
	)
	return recorder
}

// grantsFor reads the administration-mode grants of one role straight out of
// the table the resolver reads.
func grantsFor(t *testing.T, pool *pgxpool.Pool, roleName string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT grant_row.permission
FROM public.auth_core__role AS role
JOIN public.auth_core__role_permission AS grant_row ON grant_row.role_id = role.id
WHERE role.name = $1 AND role.mode = 'administration'
ORDER BY grant_row.permission`, roleName)
	if err != nil {
		t.Fatalf("read grants for %s: %v", roleName, err)
	}
	defer rows.Close()
	permissions := []string{}
	for rows.Next() {
		var permission string
		if err := rows.Scan(&permission); err != nil {
			t.Fatalf("scan grant: %v", err)
		}
		permissions = append(permissions, permission)
	}
	return permissions
}

func TestAuthUsersListingIsGatedOnTheSeededPermission(t *testing.T) {
	pool := dbtest.New(t).Pool
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	holder, member, outsider := objectids.UserIDFromTestNumber(101), objectids.UserIDFromTestNumber(102), objectids.UserIDFromTestNumber(103)
	for _, seed := range []struct {
		statement string
		args      []any
	}{
		{`INSERT INTO public.auth_core__user (id, email, name) VALUES
			($1, 'read-gate-holder@autotest.local', 'Read Gate Holder'),
			($2, 'read-gate-member@autotest.local', 'Read Gate Member'),
			($3, 'read-gate-outsider@autotest.local', 'Read Gate Outsider')`, []any{holder, member, outsider}},
		// The holder and the member hold the DEFAULT-mode admin role: "admin of a
		// project" must not imply "may read every account on the platform", and
		// before the gate it did.
		{`INSERT INTO public.auth_core__user_role (user_id, role_id)
			SELECT person, role.id FROM unnest($1::uuid[]) AS person, public.auth_core__role AS role
			WHERE role.name = 'admin' AND role.mode = 'default'`, []any{[]objectids.UserID{holder, member}}},
	} {
		if _, err := pool.Exec(ctx, seed.statement, seed.args...); err != nil {
			t.Fatalf("seed %q: %v", seed.statement, err)
		}
	}
	for _, id := range []objectids.UserID{holder, member, outsider} {
		if recorder := getAuthUsers(t, pool, id); recorder.Code != http.StatusForbidden {
			t.Fatalf("GET as %s without an administration role = %d, want 403 (body %s)", id, recorder.Code, recorder.Body.String())
		}
	}

	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT $1, id FROM public.auth_core__role WHERE name = 'admin' AND mode = 'administration'`, holder); err != nil {
		t.Fatalf("give the holder the administration role: %v", err)
	}
	// The escalation permission is super_admin-only: the guard of users.go would
	// be unreachable in practice if `admin` held it.
	if adminGrants := grantsFor(t, pool, "admin"); contains(adminGrants, "admin.auth.users.super_admin") {
		t.Fatalf("administration admin must NOT hold admin.auth.users.super_admin, got %v", adminGrants)
	}

	// WITH the permission: 200, and the rows are really there. A gate that
	// answered 200 with an empty listing would be the #130/#132 failure shape.
	recorder := getAuthUsers(t, pool, holder)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET as the holder status = %d, want 200 (body %s)", recorder.Code, recorder.Body.String())
	}
	var listing adminUsersListing
	if err := json.Unmarshal(recorder.Body.Bytes(), &listing); err != nil {
		t.Fatalf("decode listing %q: %v", recorder.Body.String(), err)
	}
	for _, email := range []string{
		"read-gate-holder@autotest.local", "read-gate-member@autotest.local", "read-gate-outsider@autotest.local",
	} {
		if _, found := userByEmail(t, listing, email); !found {
			t.Fatalf("listing does not contain %s: %+v", email, listing.Rows)
		}
	}

	// WITHOUT it: still 403. Central resolution ignores the DEFAULT-mode role.
	for _, id := range []objectids.UserID{member, outsider} {
		recorder := getAuthUsers(t, pool, id)
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("GET as %s = %d, want 403 (body %s)", id, recorder.Code, recorder.Body.String())
		}
		if body := recorder.Body.String(); strings.Contains(body, "read-gate-holder") {
			t.Fatalf("403 body leaked the listing: %s", body)
		}
	}
}

/* ── the migration, on numbers ─────────────────────────────────────────── */

// newReadGateNumberPool is a database of the bootstrap schema alone, whose ids
// are numbers, in the shape before 0060: default-mode roles only, the bootstrap
// account at id 1 with the default `admin` role, a second person with the same
// role, a third with none, and no administration mode at all.
func newReadGateNumberPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	owner := dbtest.NewBare(t).Pool
	name := fmt.Sprintf("elitea_read_gate_%d_%d", os.Getpid(), time.Now().UnixNano())
	quoted := pgx.Identifier{name}.Sanitize()
	if _, err := owner.Exec(ctx, "CREATE DATABASE "+quoted); err != nil {
		t.Fatalf("create the database: %v", err)
	}
	config := owner.Config().Copy()
	config.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer dropCancel()
		if _, err := owner.Exec(dropCtx, "DROP DATABASE "+quoted+" WITH (FORCE)"); err != nil {
			t.Errorf("drop the database: %v", err)
		}
	})
	if _, err := migrate.Bootstrap(ctx, pool, bootstrapschema.Initial); err != nil {
		t.Fatalf("apply the bootstrap schema: %v", err)
	}
	for _, statement := range []string{
		`DELETE FROM public.auth_core__role WHERE mode = 'administration'`,
		`DELETE FROM public.auth_core__user_role`,
		`DELETE FROM public.auth_core__user WHERE id <> 1`,
		`INSERT INTO public.auth_core__user (id, email, name) VALUES
			(2, 'read-gate-member@autotest.local', 'Read Gate Member'),
			(3, 'read-gate-outsider@autotest.local', 'Read Gate Outsider')`,
		`INSERT INTO public.auth_core__user_role (user_id, role_id)
			SELECT person, role.id FROM unnest(ARRAY[1, 2]) AS person, public.auth_core__role AS role
			WHERE role.name = 'admin' AND role.mode = 'default'`,
		`SELECT setval('auth_core__role_id_seq', (SELECT MAX(id) FROM public.auth_core__role) + 1, false)`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
	return pool
}

// applyAdminCentralRBACMigration runs the shipped migration body. It reads the
// EMBEDDED corpus rather than a path on disk, so a migration that is present in
// the working tree but missing from `platformmigrations.Files` fails here.
func applyAdminCentralRBACMigration(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	body, err := platformmigrations.Files.ReadFile(adminCentralRBACMigration)
	if err != nil {
		t.Fatalf("read embedded %s: %v", adminCentralRBACMigration, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, string(body)); err != nil {
		t.Fatalf("apply %s: %v", adminCentralRBACMigration, err)
	}
}

// administrationHolders lists who holds an administration-mode role, as
// "number role".
func administrationHolders(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT assignment.user_id::text || ' ' || role.name
FROM public.auth_core__user_role AS assignment
JOIN public.auth_core__role AS role ON role.id = assignment.role_id
WHERE role.mode = 'administration'
ORDER BY 1`)
	if err != nil {
		t.Fatalf("read the administration roles: %v", err)
	}
	holders, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the administration roles: %v", err)
	}
	return holders
}

func TestAdminCentralRBACMigrationSeedsTheGrantsAndPromotesOnlyTheBootstrapAccount(t *testing.T) {
	pool := newReadGateNumberPool(t)
	applyAdminCentralRBACMigration(t, pool)

	superAdmin := grantsFor(t, pool, "super_admin")
	for _, permission := range []string{
		"admin.auth.users", "admin.auth.users.super_admin", "runtime.plugins",
		"projects.projects.projects.view", "configuration.roles.permissions.view", "admin.moderation",
	} {
		if !contains(superAdmin, permission) {
			t.Fatalf("administration super_admin grants = %v, missing %q", superAdmin, permission)
		}
	}
	if adminGrants := grantsFor(t, pool, "admin"); contains(adminGrants, "admin.auth.users.super_admin") {
		t.Fatalf("administration admin must NOT hold admin.auth.users.super_admin, got %v", adminGrants)
	}
	for _, roleName := range []string{"editor", "viewer"} {
		if grants := grantsFor(t, pool, roleName); len(grants) != 0 {
			t.Fatalf("administration %s grants = %v, want none", roleName, grants)
		}
	}
	// User 2 also holds the default-mode `admin` role. Promoting "everyone who
	// looks like an admin" would be an escalation. The bootstrap account gets
	// `admin`, not `super_admin`: least privilege.
	if got := administrationHolders(t, pool); len(got) != 1 || got[0] != "1 admin" {
		t.Fatalf("administration roles after the migration = %v, want exactly [1 admin]", got)
	}
}

func TestAdminCentralRBACMigrationLeavesAConfiguredDeploymentAlone(t *testing.T) {
	pool := newReadGateNumberPool(t)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// A deployment whose operator has an administration mode and has REVOKED
	// `admin.auth.users` from `admin`: the shape a migration must never quietly
	// undo. Absent is not the same as configured-to-empty, which is why the guard
	// keys on "any administration-mode role exists" and not on the missing rows.
	for _, statement := range []string{
		`INSERT INTO public.auth_core__role (name, mode) VALUES
			('super_admin', 'administration'),
			('admin', 'administration')`,
		`INSERT INTO public.auth_core__role_permission (role_id, permission)
			SELECT id, 'runtime.plugins' FROM public.auth_core__role
			WHERE name = 'admin' AND mode = 'administration'`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}

	applyAdminCentralRBACMigration(t, pool)

	if got := grantsFor(t, pool, "admin"); len(got) != 1 || got[0] != "runtime.plugins" {
		t.Fatalf("admin grants after migration = %v, want exactly [runtime.plugins]: the revoke was undone", got)
	}
	if got := grantsFor(t, pool, "super_admin"); len(got) != 0 {
		t.Fatalf("super_admin grants after migration = %v, want none", got)
	}
	if got := administrationHolders(t, pool); len(got) != 0 {
		t.Fatalf("a person was promoted on a configured deployment: %v", got)
	}
}
