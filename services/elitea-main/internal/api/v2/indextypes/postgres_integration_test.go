package indextypes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	platformapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/indextypes"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsvc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimecomposition"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCurrentIndexTypesHTTPPostgresRBACAndTenantMatrix(t *testing.T) {
	pool := newCurrentIndexTypesPostgresPool(t)
	prepareCurrentIndexTypesRBAC(t, pool)

	snapshot, err := runtimecomposition.LoadPinnedCurrentIndexTypesSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	route, err := handler.NewCurrentIndexTypesRoute(
		snapshot,
		apimw.AuthConfig{
			PrincipalValidator: authsvc.NewPrincipalValidator(pool),
			FormSessions:       authtest.FormSessions{},
		},
		legacyrbac.NewPostgresResolver(pool),
	)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(platformapi.NewRouter(platformapi.RouterConfig{
		CurrentIndexTypes: route,
	}))
	defer server.Close()

	fixture := currentIndexTypesUIFixture(t)

	tests := []struct {
		name       string
		projectID  string
		userID     string
		wantStatus int
	}{
		{
			name:       "project admin",
			projectID:  testProject(1),
			userID:     "00000000-0000-0000-0000-000000000017",
			wantStatus: http.StatusOK,
		},
		{
			name:       "project viewer",
			projectID:  testProject(1),
			userID:     "00000000-0000-0000-0000-000000000011",
			wantStatus: http.StatusOK,
		},
		{
			name:       "project editor",
			projectID:  testProject(1),
			userID:     "00000000-0000-0000-0000-000000000016",
			wantStatus: http.StatusOK,
		},
		{
			name:       "other project viewer",
			projectID:  testProject(2),
			userID:     "00000000-0000-0000-0000-000000000012",
			wantStatus: http.StatusOK,
		},
		{
			name:       "cross-project membership",
			projectID:  testProject(2),
			userID:     "00000000-0000-0000-0000-000000000011",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "project role without permission",
			projectID:  testProject(1),
			userID:     "00000000-0000-0000-0000-000000000013",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "custom role with exact permission",
			projectID:  testProject(1),
			userID:     "00000000-0000-0000-0000-000000000018",
			wantStatus: http.StatusOK,
		},
		{
			name:       "nonmember",
			projectID:  testProject(1),
			userID:     "00000000-0000-0000-0000-000000000019",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "dual-project member in project one",
			projectID:  testProject(1),
			userID:     "00000000-0000-0000-0000-000000000020",
			wantStatus: http.StatusOK,
		},
		{
			name:       "dual-project member in project two",
			projectID:  testProject(2),
			userID:     "00000000-0000-0000-0000-000000000020",
			wantStatus: http.StatusOK,
		},
		{
			name:       "suspended principal",
			projectID:  testProject(1),
			userID:     "00000000-0000-0000-0000-000000000014",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "platform admin does not inherit project access",
			projectID:  testProject(1),
			userID:     "00000000-0000-0000-0000-000000000015",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "a project number answers like an unknown GUID",
			projectID:  "1",
			userID:     "00000000-0000-0000-0000-000000000011",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "upper case answers like an unknown GUID",
			projectID:  strings.ToUpper("0000000a-0000-4000-8000-00000000000a"),
			userID:     "00000000-0000-0000-0000-000000000011",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "the nil GUID answers like an unknown GUID",
			projectID:  "00000000-0000-0000-0000-000000000000",
			userID:     "00000000-0000-0000-0000-000000000011",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "an unknown GUID",
			projectID:  testProject(9),
			userID:     "00000000-0000-0000-0000-000000000011",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "suspended project",
			projectID:  testProject(3),
			userID:     "00000000-0000-0000-0000-000000000011",
			wantStatus: http.StatusForbidden,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequest(
				http.MethodGet,
				server.URL+
					"/api/v2/elitea_core/index_types/prompt_lib/"+
					test.projectID,
				nil,
			)
			if err != nil {
				t.Fatal(err)
			}
			authtest.SignIn(request, test.userID)
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := io.ReadAll(response.Body)
			closeErr := response.Body.Close()
			if readErr != nil {
				t.Fatal(readErr)
			}
			if closeErr != nil {
				t.Fatal(closeErr)
			}
			if response.StatusCode != test.wantStatus {
				t.Fatalf(
					"status=%d want=%d body=%s",
					response.StatusCode,
					test.wantStatus,
					body,
				)
			}
			if test.wantStatus == http.StatusOK {
				// The body carries both halves since #394: the published
				// `items`/`total` envelope beside the three legacy maps. Read
				// the maps back out and hold them to the pinned SDK fixture,
				// and require the published half to be present.
				var legacyMaps handler.CurrentIndexTypes
				if err := json.Unmarshal(body, &legacyMaps); err != nil {
					t.Fatalf("UI response does not decode: %v", err)
				}
				if !reflect.DeepEqual(legacyMaps, fixture) {
					t.Fatalf("UI response drifted: %s", body)
				}
				var published struct {
					Items []map[string]any `json:"items"`
					Total int              `json:"total"`
				}
				if err := json.Unmarshal(body, &published); err != nil {
					t.Fatalf("published half does not decode: %v", err)
				}
				if len(published.Items) != 3 || published.Total != 3 {
					t.Fatalf("published half missing: %s", body)
				}
			}
			if strings.Contains(string(body), "tenant-one-canary") ||
				strings.Contains(string(body), "tenant-two-canary") ||
				strings.Contains(string(body), "suspended-project-canary") {
				t.Fatalf("tenant data leaked: %s", body)
			}
		})
	}
}

func newCurrentIndexTypesPostgresPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	const environment = "ELITEA_TEST_DATABASE_URL"
	databaseURL := testpg.DSN(os.Getenv(environment))
	if databaseURL == "" {
		t.Skipf("set %s to run the PostgreSQL service-integration test", environment)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	adminConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse %s: %v", environment, err)
	}
	adminConfig.MaxConns = 2
	adminPool, err := pgxpool.NewWithConfig(ctx, adminConfig)
	if err != nil {
		t.Fatalf("open PostgreSQL admin pool: %v", err)
	}
	if err := adminPool.Ping(ctx); err != nil {
		adminPool.Close()
		t.Fatalf("ping PostgreSQL: %v", err)
	}

	databaseName := fmt.Sprintf(
		"elitea_index_types_it_%d_%d",
		os.Getpid(),
		time.Now().UnixNano(),
	)
	quotedDatabase := pgx.Identifier{databaseName}.Sanitize()
	if _, err := adminPool.Exec(
		ctx,
		"CREATE DATABASE "+quotedDatabase,
	); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated PostgreSQL integration database: %v", err)
	}

	testConfig := adminConfig.Copy()
	testConfig.ConnConfig.Database = databaseName
	testConfig.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, testConfig)
	if err != nil {
		_, _ = adminPool.Exec(
			context.Background(),
			"DROP DATABASE "+quotedDatabase+" WITH (FORCE)",
		)
		adminPool.Close()
		t.Fatalf("open isolated PostgreSQL integration database: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		_, _ = adminPool.Exec(
			context.Background(),
			"DROP DATABASE "+quotedDatabase+" WITH (FORCE)",
		)
		adminPool.Close()
		t.Fatalf("ping isolated PostgreSQL integration database: %v", err)
	}

	t.Cleanup(func() {
		pool.Close()
		// 120 s, not the old 20 s to 30 s. This DROP queues behind the
		// CREATE DATABASE calls of every package that `go test ./...` runs at
		// the same time, so the wait is server load and not a hang. Two full
		// runs failed here with "drop isolated ... database: timeout" (#409).
		dropCtx, dropCancel := context.WithTimeout(
			context.Background(),
			120*time.Second,
		)
		defer dropCancel()
		if _, err := adminPool.Exec(
			dropCtx,
			"DROP DATABASE "+quotedDatabase+" WITH (FORCE)",
		); err != nil {
			t.Errorf("drop isolated PostgreSQL integration database: %v", err)
		}
		adminPool.Close()
	})
	return pool
}

// testProject is the GUID text of project number n of the fixture.
func testProject(n uint64) string { return objectids.ProjectIDFromTestNumber(n).String() }

func prepareCurrentIndexTypesRBAC(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := pool.Exec(ctx, currentIndexTypesSQL(t, `
CREATE SCHEMA centry;
CREATE TABLE centry.project (
    id UUID PRIMARY KEY,
    suspended BOOLEAN NOT NULL DEFAULT FALSE
);
INSERT INTO centry.project (id, suspended) VALUES
    ('@P1@', FALSE),
    ('@P2@', FALSE),
    ('@P3@', TRUE);

CREATE TABLE public.auth_core__user (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email TEXT,
    suspended BOOLEAN NOT NULL DEFAULT FALSE
);
INSERT INTO public.auth_core__user (id, email, suspended) VALUES
    ('00000000-0000-0000-0000-000000000011', 'viewer-one@example.test', FALSE),
    ('00000000-0000-0000-0000-000000000012', 'viewer-two@example.test', FALSE),
    ('00000000-0000-0000-0000-000000000013', 'wrong-permission@example.test', FALSE),
    ('00000000-0000-0000-0000-000000000014', 'suspended@example.test', TRUE),
    ('00000000-0000-0000-0000-000000000015', 'platform-admin@example.test', FALSE),
    ('00000000-0000-0000-0000-000000000016', 'editor-one@example.test', FALSE),
    ('00000000-0000-0000-0000-000000000017', 'admin-one@example.test', FALSE),
    ('00000000-0000-0000-0000-000000000018', 'custom-index-types@example.test', FALSE),
    ('00000000-0000-0000-0000-000000000019', 'nonmember@example.test', FALSE),
    ('00000000-0000-0000-0000-000000000020', 'dual-project@example.test', FALSE);

CREATE TABLE public.auth_core__role (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name TEXT NOT NULL,
    mode TEXT NOT NULL
);
CREATE TABLE public.auth_core__role_permission (
    role_id UUID NOT NULL,
    permission TEXT NOT NULL
);
CREATE TABLE public.auth_core__user_role (
    user_id UUID NOT NULL,
    role_id UUID NOT NULL
);
INSERT INTO public.auth_core__role (id, name, mode) VALUES
    ('00000000-0000-0000-0000-000000000001', 'super_admin', 'administration');
INSERT INTO public.auth_core__role_permission (role_id, permission) VALUES
    ('00000000-0000-0000-0000-000000000001', 'models.applications.index_types.details');
INSERT INTO public.auth_core__user_role (user_id, role_id) VALUES ('00000000-0000-0000-0000-000000000015', '00000000-0000-0000-0000-000000000001');

CREATE TABLE public.auth_core__project_role (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id UUID NOT NULL,
    name TEXT NOT NULL
);
CREATE TABLE public.auth_core__project_role_permission (
    project_id UUID NOT NULL,
    role_id UUID NOT NULL,
    permission TEXT NOT NULL
);
CREATE TABLE public.auth_core__project_user_role (
    project_id UUID NOT NULL,
    user_id UUID NOT NULL,
    role_id UUID NOT NULL
);
INSERT INTO public.auth_core__project_role (id, project_id, name) VALUES
    ('00000000-0000-0000-0000-000000000101', '@P1@', 'viewer'),
    ('00000000-0000-0000-0000-000000000102', '@P1@', 'editor'),
    ('00000000-0000-0000-0000-000000000103', '@P1@', 'restricted'),
    ('00000000-0000-0000-0000-000000000104', '@P1@', 'admin'),
    ('00000000-0000-0000-0000-000000000105', '@P1@', 'custom_index_types_reader'),
    ('00000000-0000-0000-0000-000000000201', '@P2@', 'viewer'),
    ('00000000-0000-0000-0000-000000000202', '@P2@', 'editor'),
    ('00000000-0000-0000-0000-000000000301', '@P3@', 'viewer');
INSERT INTO public.auth_core__project_role_permission (
    project_id, role_id, permission
) VALUES
    ('@P1@', '00000000-0000-0000-0000-000000000101', 'models.applications.index_types.details'),
    ('@P1@', '00000000-0000-0000-0000-000000000102', 'models.applications.index_types.details'),
    ('@P1@', '00000000-0000-0000-0000-000000000103', 'models.applications.details'),
    ('@P1@', '00000000-0000-0000-0000-000000000104', 'models.applications.index_types.details'),
    ('@P1@', '00000000-0000-0000-0000-000000000105', 'models.applications.index_types.details'),
    ('@P2@', '00000000-0000-0000-0000-000000000201', 'models.applications.index_types.details'),
    ('@P2@', '00000000-0000-0000-0000-000000000202', 'models.applications.index_types.details'),
    ('@P3@', '00000000-0000-0000-0000-000000000301', 'models.applications.index_types.details');
INSERT INTO public.auth_core__project_user_role (
    project_id, user_id, role_id
) VALUES
    ('@P1@', '00000000-0000-0000-0000-000000000011', '00000000-0000-0000-0000-000000000101'),
    ('@P1@', '00000000-0000-0000-0000-000000000013', '00000000-0000-0000-0000-000000000103'),
    ('@P1@', '00000000-0000-0000-0000-000000000014', '00000000-0000-0000-0000-000000000101'),
    ('@P1@', '00000000-0000-0000-0000-000000000016', '00000000-0000-0000-0000-000000000102'),
    ('@P1@', '00000000-0000-0000-0000-000000000017', '00000000-0000-0000-0000-000000000104'),
    ('@P1@', '00000000-0000-0000-0000-000000000018', '00000000-0000-0000-0000-000000000105'),
    ('@P1@', '00000000-0000-0000-0000-000000000020', '00000000-0000-0000-0000-000000000102'),
    ('@P2@', '00000000-0000-0000-0000-000000000012', '00000000-0000-0000-0000-000000000201'),
    ('@P2@', '00000000-0000-0000-0000-000000000020', '00000000-0000-0000-0000-000000000202'),
    ('@P3@', '00000000-0000-0000-0000-000000000011', '00000000-0000-0000-0000-000000000301');

CREATE SCHEMA @S1@;
CREATE SCHEMA @S2@;
CREATE SCHEMA @S3@;
CREATE TABLE @S1@.index_types_canary (value TEXT NOT NULL);
CREATE TABLE @S2@.index_types_canary (value TEXT NOT NULL);
CREATE TABLE @S3@.index_types_canary (value TEXT NOT NULL);
INSERT INTO @S1@.index_types_canary VALUES ('tenant-one-canary');
INSERT INTO @S2@.index_types_canary VALUES ('tenant-two-canary');
INSERT INTO @S3@.index_types_canary VALUES ('suspended-project-canary');
`)); err != nil {
		t.Fatalf("prepare current index-types PostgreSQL fixture: %v", err)
	}
}

// currentIndexTypesSQL puts the project GUIDs and the schema names of the
// three test projects into the fixture.
func currentIndexTypesSQL(t *testing.T, text string) string {
	t.Helper()
	pairs := make([]string, 0, 12)
	for number := uint64(1); number <= 3; number++ {
		project := objectids.ProjectIDFromTestNumber(number)
		schema, err := tenantschema.Name(project.String())
		if err != nil {
			t.Fatal(err)
		}
		pairs = append(pairs, fmt.Sprintf("@P%d@", number), project.String(), fmt.Sprintf("@S%d@", number), schema)
	}
	return strings.NewReplacer(pairs...).Replace(text)
}
