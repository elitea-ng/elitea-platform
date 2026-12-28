package projects_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
)

// projectGUID is the GUID of the project this test names by a small number.
func projectGUID(n uint64) string { return objectids.ProjectIDFromTestNumber(n).String() }

// projectGUIDs puts those GUIDs into the SQL of the fixture (@p1@ is project 1).
var projectGUIDs = strings.NewReplacer("@p1@", projectGUID(1), "@p2@", projectGUID(2), "@p3@", projectGUID(3))

// TestCurrentProjectListPostgresCompatibility crosses the real PostgreSQL
// protocol in an isolated opt-in database. The transaction rolls back every
// current-schema fixture.
func TestCurrentProjectListPostgresCompatibility(t *testing.T) {
	databaseURL := testpg.DSN(os.Getenv("ELITEA_PROJECTS_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_PROJECTS_TEST_DATABASE_URL to an isolated PostgreSQL database")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	connection, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := connection.Close(context.Background()); err != nil {
			t.Errorf("close PostgreSQL connection: %v", err)
		}
	})
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("rollback PostgreSQL transaction: %v", err)
		}
	})

	var publicUserTable, centrySchema *string
	if err := tx.QueryRow(ctx, `SELECT to_regclass('public.auth_core__project_user_role')::text`).Scan(&publicUserTable); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT to_regnamespace('centry')::text`).Scan(&centrySchema); err != nil {
		t.Fatal(err)
	}
	if publicUserTable != nil || centrySchema != nil {
		t.Skip("project-list integration test requires an empty isolated database")
	}

	if _, err := tx.Exec(ctx, projectGUIDs.Replace(`
CREATE SCHEMA centry;
CREATE TABLE centry.project (
    id uuid PRIMARY KEY,
    name varchar(256) NOT NULL,
    owner_id uuid NOT NULL,
    plugins text[],
    keycloak_groups json NOT NULL,
    create_success boolean NOT NULL,
    suspended boolean NOT NULL DEFAULT false
);
CREATE TABLE centry.project_group (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), name varchar(256) NOT NULL UNIQUE);
CREATE TABLE centry.project_group_association (project_id uuid, group_id uuid);
CREATE TABLE public.auth_core__project_role (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id uuid NOT NULL,
    name text NOT NULL
);
CREATE TABLE public.auth_core__project_user_role (
    id integer PRIMARY KEY,
    project_id uuid NOT NULL,
    user_id uuid,
    role_id uuid
);

INSERT INTO centry.project (id, name, owner_id, plugins, keycloak_groups, create_success, suspended) VALUES
    ('@p1@', 'promptlib_public', '00000000-0000-0000-0000-000000000001', ARRAY['configuration', 'models'], '{}', true, false),
    ('@p2@', 'inaccessible_between_page_rows', '00000000-0000-0000-0000-000000000002', NULL, '{}', true, false),
    ('@p3@', 'project_user_00000000-0000-0000-0000-000000000007', '00000000-0000-0000-0000-000000000007', ARRAY['configuration', 'models'], '{}', true, false);
INSERT INTO centry.project_group (id, name) VALUES ('00000000-0000-0000-0000-000000000008', 'delivery');
INSERT INTO centry.project_group_association (project_id, group_id) VALUES ('@p3@', '00000000-0000-0000-0000-000000000008'), ('@p3@', '00000000-0000-0000-0000-000000000008');
INSERT INTO public.auth_core__project_role (id, project_id, name) VALUES
    ('00000000-0000-0000-0000-000000000010', '@p1@', 'admin'),
    ('00000000-0000-0000-0000-000000000011', '@p3@', 'editor'),
    ('00000000-0000-0000-0000-000000000012', '@p1@', 'viewer');
INSERT INTO public.auth_core__project_user_role (id, project_id, user_id, role_id) VALUES
    (20, '@p1@', '00000000-0000-0000-0000-000000000007', '00000000-0000-0000-0000-000000000010'),
    (21, '@p3@', '00000000-0000-0000-0000-000000000007', '00000000-0000-0000-0000-000000000011'),
    (22, '@p1@', '00000000-0000-0000-0000-000000000008', '00000000-0000-0000-0000-000000000012');`)); err != nil {
		t.Fatal(err)
	}

	queries := sqlcgen.New(tx)
	router := setupProjectRouter(queries)

	for _, test := range []struct {
		name   string
		userID string
		query  string
		want   string
	}{
		{
			name:   "admin sees public and private with exact DTO",
			userID: "00000000-0000-0000-0000-000000000007",
			query:  "?check_public_role=true&public_project_id=" + projectGUID(1),
			// The list sorts by name, then id: a project has no time column (ADR-0068).
			want: `[{"id":"` + projectGUID(3) + `","name":"project_user_00000000-0000-0000-0000-000000000007","owner_id":"00000000-0000-0000-0000-000000000007","plugins":["configuration","models"],"keycloak_groups":{},"create_success":true,"suspended":false,"groups":[{"id":"00000000-0000-0000-0000-000000000008","name":"delivery"}]},{"id":"` + projectGUID(1) + `","name":"promptlib_public","owner_id":"00000000-0000-0000-0000-000000000001","plugins":["configuration","models"],"keycloak_groups":{},"create_success":true,"suspended":false,"groups":[]}]`,
		},
		{
			name:   "non-admin public membership is hidden",
			userID: "00000000-0000-0000-0000-000000000008",
			query:  "?check_public_role=true&public_project_id=" + projectGUID(1),
			want:   `[]`,
		},
		{
			name:   "pagination precedes membership filtering",
			userID: "00000000-0000-0000-0000-000000000007",
			// Sorted by name the first two rows are inaccessible_between_page_rows and
			// project_user_7: the page is cut before the membership filter.
			query: "?limit=2&offset=0",
			want:  `[{"id":"` + projectGUID(3) + `","name":"project_user_00000000-0000-0000-0000-000000000007","owner_id":"00000000-0000-0000-0000-000000000007","plugins":["configuration","models"],"keycloak_groups":{},"create_success":true,"suspended":false,"groups":[{"id":"00000000-0000-0000-0000-000000000008","name":"delivery"}]}]`,
		},
		{
			name:   "search uses current case-insensitive wildcard behavior",
			userID: "00000000-0000-0000-0000-000000000007",
			query:  "?search=PROJECT_USER",
			want:   `[{"id":"` + projectGUID(3) + `","name":"project_user_00000000-0000-0000-0000-000000000007","owner_id":"00000000-0000-0000-0000-000000000007","plugins":["configuration","models"],"keycloak_groups":{},"create_success":true,"suspended":false,"groups":[{"id":"00000000-0000-0000-0000-000000000008","name":"delivery"}]}]`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/projects/project/default"+test.query, nil)
			request = withUser(request, auth.User{ID: test.userID, UserID: test.userID, AuthType: "user"})
			recorder := httptest.NewRecorder()

			router.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d; body=%s", recorder.Code, http.StatusOK, recorder.Body.String())
			}
			if got := strings.TrimSpace(recorder.Body.String()); got != test.want {
				t.Fatalf("body = %s\nwant = %s", got, test.want)
			}
		})
	}
}
