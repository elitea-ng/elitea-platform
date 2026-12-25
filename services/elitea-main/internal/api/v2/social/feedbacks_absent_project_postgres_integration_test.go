package social_test

// DEFECT: a request for a project that does not exist answered 500.
//
// `RequireProjectAccess` asked only "may this user enter?". Its central
// administrator branch matches on a role row, not on the project, so it
// admitted a super_admin to EVERY project id. The request then reached
// the old tenant-table feedback list, which built the schema name `p_<id>` and ran the query, and
// PostgreSQL answered SQLSTATE 3F000 (invalid_schema_name). The handler maps
// every query error to `500 {"error":"failed to list feedback"}`.
//
// Live reproduction before the fix: GET /api/v2/social/feedbacks/default/1
// answered 200 {"items":[],"total":0} and /999999 answered 500, although the
// server understood the request perfectly. The condition is reachable in
// normal use: DeleteProject drops the tenant schema and clears
// auth_core__project_user_role, so after a real delete an ordinary member
// correctly reads 403 while a platform administrator with a stale tab read
// 500. A 5xx for a known client condition also denies the SPA any way to tell
// "project gone" from "server broken".
//
// The middleware now answers the project-existence question in the same query
// and returns 404. The membership refusal stays FIRST, so the status is not an
// id-enumeration oracle for a non-member.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/social"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

func TestFeedbacksAnswer404ForAProjectThatDoesNotExist(t *testing.T) {
	pool := newSocialFeedbackPool(t)
	adminID := seedPlatformAdministrator(t, pool)

	routes := handler.NewHandler(pool, handler.WithPermissionResolver(feedbackGrantAll{})).Routes()
	do := func(path string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request = request.WithContext(auth.ContextWithUser(request.Context(),
			auth.User{ID: fmt.Sprintf("%s", adminID)}))
		recorder := httptest.NewRecorder()
		routes.ServeHTTP(recorder, request)
		return recorder
	}

	// The control: the default project exists and the administrator reads it.
	if recorder := do("/feedbacks/default/00000000-0000-0000-0000-000000000001"); recorder.Code != http.StatusOK {
		t.Fatalf("existing project status = %d, want 200 (body %s)", recorder.Code, recorder.Body.String())
	}

	// The defect: the same caller, a project id that has no row.
	recorder := do("/feedbacks/default/00000000-0000-0000-0000-000000999999")
	if recorder.Code == http.StatusInternalServerError {
		t.Fatalf("a project that does not exist answered 500: %s", recorder.Body.String())
	}
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body %s)", recorder.Code, recorder.Body.String())
	}
}

// A caller who is not a member reads 403 for an absent project, not 404. The
// opposite order would let a stranger enumerate the project ids that exist.
func TestFeedbacksAnswer403ForANonMemberOfAnAbsentProject(t *testing.T) {
	pool := newSocialFeedbackPool(t)
	seedPlatformAdministrator(t, pool)

	var strangerID objectids.UserID
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ('stranger@autotest.local', 'Stranger') RETURNING id`,
	).Scan(&strangerID); err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodGet, "/feedbacks/default/00000000-0000-0000-0000-000000999999", nil)
	request = request.WithContext(auth.ContextWithUser(request.Context(),
		auth.User{ID: strangerID.String()}))
	recorder := httptest.NewRecorder()
	handler.NewHandler(pool, handler.WithPermissionResolver(feedbackGrantAll{})).Routes().ServeHTTP(recorder, request)

	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (body %s)", recorder.Code, recorder.Body.String())
	}
}

// seedPlatformAdministrator creates one user holding the administration-mode
// super_admin role — the principal that reaches every project.
func seedPlatformAdministrator(t *testing.T, pool *pgxpool.Pool) objectids.UserID {
	t.Helper()
	ctx := context.Background()

	var userID objectids.UserID
	if err := pool.QueryRow(ctx,
		`INSERT INTO public.auth_core__user (email, name) VALUES ('platform-admin@autotest.local', 'Admin') RETURNING id`,
	).Scan(&userID); err != nil {
		t.Fatalf("seed administrator: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT $1, role.id FROM public.auth_core__role role
WHERE role.name = 'super_admin' AND role.mode = 'administration'`, userID); err != nil {
		t.Fatalf("assign super_admin: %v", err)
	}
	var assigned int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM public.auth_core__user_role WHERE user_id = $1`, userID).Scan(&assigned); err != nil {
		t.Fatal(err)
	}
	if assigned != 1 {
		t.Fatalf("fixture holds %d central role rows, want 1", assigned)
	}
	return userID
}

func newSocialFeedbackPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return dbtest.New(t).Pool
}
