package applicationskills_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"

	platformapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/applicationskills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsvc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	pathProject1   = objectids.ProjectIDFromTestNumber(1).String()
	pathProject2   = objectids.ProjectIDFromTestNumber(2).String()
	pathVersion301 = objectids.ApplicationVersionIDFromTestNumber(301).String()
)

func TestCurrentApplicationSkillsRoutePostgresContractAndTenantIsolation(t *testing.T) {
	pool := newCurrentApplicationSkillsPostgresPool(t)
	prepareCurrentApplicationSkillsProjects(t, pool)
	assertCurrentApplicationSkillsSchema(t, pool)

	repository, err := handler.NewCurrentApplicationSkillsRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	route := newCurrentApplicationSkillsRoute(
		t,
		repository,
		currentApplicationSkillsPermissionResolverFunc(
			func(
				context.Context,
				auth.User,
				string,
				string,
			) (auth.PermissionResolution, error) {
				return auth.PermissionResolution{
					UserID:      objectids.UserIDFromTestNumber(11),
					Permissions: []string{handler.CurrentApplicationSkillsPermission},
				}, nil
			},
		),
	)

	projectOne := httptest.NewRecorder()
	route.ServeHTTP(projectOne, currentApplicationSkillsRequest(
		http.MethodGet,
		"/api/v2/elitea_core/application_skills/prompt_lib/"+pathProject1+"/"+pathVersion301,
		true,
		"10.0.0.8:43120",
	))
	if projectOne.Code != http.StatusOK {
		t.Fatalf("project one status=%d body=%s", projectOne.Code, projectOne.Body.String())
	}
	var projectOneBody struct {
		Items []struct {
			ID            string `json:"id"`
			ProjectID     string `json:"project_id"`
			Name          string `json:"name"`
			Type          string `json:"type"`
			CreatedAt     string `json:"created_at"`
			UserInvocable *bool  `json:"user_invocable"`
			ArgumentHint  string `json:"argument_hint"`
		} `json:"items"`
		Total      int                               `json:"total"`
		Page       int                               `json:"page"`
		PageSize   int                               `json:"page_size"`
		TotalPages int                               `json:"total_pages"`
		Skills     []handler.CurrentApplicationSkill `json:"skills"`
		MaxSkills  int                               `json:"max_skills"`
	}
	if err := json.NewDecoder(projectOne.Body).Decode(&projectOneBody); err != nil {
		t.Fatal(err)
	}
	if projectOneBody.MaxSkills != 50 || len(projectOneBody.Skills) != 2 {
		t.Fatalf("project one response=%+v", projectOneBody)
	}
	// The published SkillsList half (#395), read from the same rows. Without
	// it apps/elitea-web sees a body with no `items` key and renders an empty
	// skill list for an agent version that has two skills attached.
	if len(projectOneBody.Items) != 2 || projectOneBody.Total != 2 ||
		projectOneBody.Page != 1 || projectOneBody.PageSize != 2 ||
		projectOneBody.TotalPages != 1 {
		t.Fatalf("project one published half=%+v", projectOneBody)
	}
	for _, item := range projectOneBody.Items {
		if item.ProjectID != pathProject1 || item.Type != "skill" || item.ID == "" ||
			item.Name == "" || item.CreatedAt == "" ||
			strings.HasPrefix(item.CreatedAt, "0001-01-01") {
			t.Fatalf("published item=%+v", item)
		}
	}
	// Issue 3895: each item says what its ATTACHED version's frontmatter
	// says about invoking it from chat. NULL frontmatter reads as invocable
	// with no hint.
	for _, item := range projectOneBody.Items {
		switch item.ID {
		case "101":
			if item.UserInvocable == nil || *item.UserInvocable || item.ArgumentHint != "[environment]" {
				t.Fatalf("deploy invocation=%v hint=%q", item.UserInvocable, item.ArgumentHint)
			}
		case "102":
			if item.UserInvocable == nil || !*item.UserInvocable || item.ArgumentHint != "" {
				t.Fatalf("review invocation=%v hint=%q", item.UserInvocable, item.ArgumentHint)
			}
		}
	}
	byID := make(map[objectids.SkillID]handler.CurrentApplicationSkill, len(projectOneBody.Skills))
	for _, skill := range projectOneBody.Skills {
		byID[skill.SkillID] = skill
	}
	present := byID[objectids.SkillIDFromTestNumber(101)]
	if present.Name != "deploy" || present.Description != "Deploy safely" ||
		present.VersionID == nil || *present.VersionID != objectids.SkillVersionIDFromTestNumber(201) ||
		present.VersionName != "release" || present.VersionMissing {
		t.Fatalf("present version=%+v icon=%s", present, present.IconMeta)
	}
	var icon map[string]string
	if err := json.Unmarshal(present.IconMeta, &icon); err != nil ||
		icon["url"] != "/icons/deploy.svg" ||
		icon["type"] != "image/svg+xml" {
		t.Fatalf("present icon=%s err=%v", present.IconMeta, err)
	}
	review := byID[objectids.SkillIDFromTestNumber(102)]
	if review.Name != "review" || review.VersionID == nil ||
		*review.VersionID != objectids.SkillVersionIDFromTestNumber(202) ||
		review.VersionName != "base" || review.VersionMissing ||
		string(review.IconMeta) != "null" {
		t.Fatalf("review version=%+v icon=%s", review, review.IconMeta)
	}
	if _, found := byID[objectids.SkillIDFromTestNumber(103)]; found {
		t.Fatalf("non-agent mapping escaped filter: %+v", byID[objectids.SkillIDFromTestNumber(103)])
	}

	projectTwo := httptest.NewRecorder()
	route.ServeHTTP(projectTwo, currentApplicationSkillsRequest(
		http.MethodGet,
		"/api/v2/elitea_core/application_skills/prompt_lib/"+pathProject2+"/"+pathVersion301,
		true,
		"10.0.0.8:43120",
	))
	if projectTwo.Code != http.StatusOK {
		t.Fatalf("project two status=%d body=%s", projectTwo.Code, projectTwo.Body.String())
	}
	var projectTwoBody struct {
		Skills []handler.CurrentApplicationSkill `json:"skills"`
	}
	if err := json.NewDecoder(projectTwo.Body).Decode(&projectTwoBody); err != nil {
		t.Fatal(err)
	}
	if len(projectTwoBody.Skills) != 1 ||
		projectTwoBody.Skills[0].Name != "private-project-skill" ||
		projectTwoBody.Skills[0].SkillID != objectids.SkillIDFromTestNumber(101) {
		t.Fatalf("project two response=%+v", projectTwoBody)
	}
}

func assertCurrentApplicationSkillsSchema(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	for _, schema := range []string{"p_00000000000000000000000000000001", "p_00000000000000000000000000000002"} {
		var nonNullable bool
		if err := pool.QueryRow(ctx, `
SELECT is_nullable = 'NO'
FROM information_schema.columns
WHERE table_schema = $1
  AND table_name = 'entity_skill_mapping'
  AND column_name = 'skill_version_id'`,
			schema,
		).Scan(&nonNullable); err != nil || !nonNullable {
			t.Fatalf(
				"%s skill_version_id NOT NULL=%t error=%v",
				schema,
				nonNullable,
				err,
			)
		}

		var mappingForeignKeys, versionForeignKeys int
		if err := pool.QueryRow(
			ctx,
			`SELECT count(*) FROM pg_constraint
WHERE conrelid = to_regclass($1)
  AND contype = 'f'`,
			schema+".entity_skill_mapping",
		).Scan(&mappingForeignKeys); err != nil {
			t.Fatalf("%s mapping foreign keys: %v", schema, err)
		}
		if err := pool.QueryRow(
			ctx,
			`SELECT count(*) FROM pg_constraint
WHERE conrelid = to_regclass($1)
  AND contype = 'f'`,
			schema+".skill_versions",
		).Scan(&versionForeignKeys); err != nil {
			t.Fatalf("%s version foreign keys: %v", schema, err)
		}
		if mappingForeignKeys != 2 || versionForeignKeys != 1 {
			t.Fatalf(
				"%s foreign keys mapping=%d version=%d",
				schema,
				mappingForeignKeys,
				versionForeignKeys,
			)
		}
	}
}

func TestCurrentApplicationSkillsHTTPPostgresRBACAndTenantMatrix(t *testing.T) {
	pool := newCurrentApplicationSkillsPostgresPool(t)
	prepareCurrentApplicationSkillsProjects(t, pool)

	repository, err := handler.NewCurrentApplicationSkillsRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	route, err := handler.NewCurrentApplicationSkillsRoute(
		repository,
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
		CurrentApplicationSkills: route,
	}))
	defer server.Close()

	tests := []struct {
		name       string
		projectID  string
		appVersion string
		userID     string
		wantStatus int
		wantBody   string
		forbidBody string
		exactBody  string
	}{
		{
			name:       "project viewer",
			projectID:  "00000000-0000-0000-0000-000000000001",
			appVersion: "00000000-0000-0000-0000-000000000301",
			userID:     "00000000-0000-0000-0000-000000000011",
			wantStatus: http.StatusOK,
			wantBody:   `"name":"deploy"`,
			forbidBody: `"name":"private-project-skill"`,
		},
		{
			name:       "project editor",
			projectID:  "00000000-0000-0000-0000-000000000001",
			appVersion: "00000000-0000-0000-0000-000000000301",
			userID:     "00000000-0000-0000-0000-000000000016",
			wantStatus: http.StatusOK,
			wantBody:   `"name":"review"`,
			forbidBody: `"name":"private-project-skill"`,
		},
		{
			name:       "other project viewer",
			projectID:  "00000000-0000-0000-0000-000000000002",
			appVersion: "00000000-0000-0000-0000-000000000301",
			userID:     "00000000-0000-0000-0000-000000000012",
			wantStatus: http.StatusOK,
			wantBody:   `"name":"private-project-skill"`,
			forbidBody: `"name":"deploy"`,
		},
		{
			name:       "missing positive version remains empty",
			projectID:  "00000000-0000-0000-0000-000000000001",
			appVersion: "00000000-0000-0000-0000-000000999999",
			userID:     "00000000-0000-0000-0000-000000000011",
			wantStatus: http.StatusOK,
			exactBody:  "{\"items\":[],\"total\":0,\"page\":1,\"page_size\":0,\"total_pages\":0,\"skills\":[],\"max_skills\":50}\n",
		},
		{
			name:       "zero version remains empty",
			projectID:  "00000000-0000-0000-0000-000000000001",
			appVersion: "0",
			userID:     "00000000-0000-0000-0000-000000000011",
			wantStatus: http.StatusOK,
			exactBody:  "{\"items\":[],\"total\":0,\"page\":1,\"page_size\":0,\"total_pages\":0,\"skills\":[],\"max_skills\":50}\n",
		},
		{
			name:       "version beyond PostgreSQL integer remains empty",
			projectID:  "00000000-0000-0000-0000-000000000001",
			appVersion: "9999999999999999999999999999999999999999",
			userID:     "00000000-0000-0000-0000-000000000011",
			wantStatus: http.StatusOK,
			exactBody:  "{\"items\":[],\"total\":0,\"page\":1,\"page_size\":0,\"total_pages\":0,\"skills\":[],\"max_skills\":50}\n",
		},
		{
			name:       "a version that is not a GUID reads as an unknown version",
			projectID:  "00000000-0000-0000-0000-000000000001",
			appVersion: "not-an-id",
			userID:     "00000000-0000-0000-0000-000000000011",
			wantStatus: http.StatusOK,
			exactBody:  "{\"items\":[],\"total\":0,\"page\":1,\"page_size\":0,\"total_pages\":0,\"skills\":[],\"max_skills\":50}\n",
		},
		{
			name:       "cross-project membership",
			projectID:  "00000000-0000-0000-0000-000000000002",
			appVersion: "00000000-0000-0000-0000-000000000301",
			userID:     "00000000-0000-0000-0000-000000000011",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "zero project fails current RBAC closed",
			projectID:  "00000000-0000-0000-0000-000000000000",
			appVersion: "00000000-0000-0000-0000-000000000301",
			userID:     "00000000-0000-0000-0000-000000000011",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "project beyond PostgreSQL integer fails current RBAC closed",
			projectID:  "9999999999999999999999999999999999999999",
			appVersion: "00000000-0000-0000-0000-000000000301",
			userID:     "00000000-0000-0000-0000-000000000011",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "project role without permission",
			projectID:  "00000000-0000-0000-0000-000000000001",
			appVersion: "00000000-0000-0000-0000-000000000301",
			userID:     "00000000-0000-0000-0000-000000000013",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "suspended principal",
			projectID:  "00000000-0000-0000-0000-000000000001",
			appVersion: "00000000-0000-0000-0000-000000000301",
			userID:     "00000000-0000-0000-0000-000000000014",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "platform admin does not inherit project access",
			projectID:  "00000000-0000-0000-0000-000000000001",
			appVersion: "00000000-0000-0000-0000-000000000301",
			userID:     "00000000-0000-0000-0000-000000000015",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "suspended project",
			projectID:  "00000000-0000-0000-0000-000000000003",
			appVersion: "00000000-0000-0000-0000-000000000301",
			userID:     "00000000-0000-0000-0000-000000000011",
			wantStatus: http.StatusForbidden,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequest(
				http.MethodGet,
				server.URL+
					"/api/v2/elitea_core/application_skills/prompt_lib/"+
					test.projectID+"/"+test.appVersion,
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
			if test.exactBody != "" && string(body) != test.exactBody {
				t.Fatalf("body=%q want=%q", body, test.exactBody)
			}
			if test.wantBody != "" && !strings.Contains(string(body), test.wantBody) {
				t.Fatalf("body=%s missing=%s", body, test.wantBody)
			}
			if test.forbidBody != "" && strings.Contains(string(body), test.forbidBody) {
				t.Fatalf("tenant data leaked: %s", body)
			}
		})
	}
}

func newCurrentApplicationSkillsPostgresPool(t *testing.T) *pgxpool.Pool {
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

	databaseName := fmt.Sprintf("elitea_application_skills_it_%d_%d", os.Getpid(), time.Now().UnixNano())
	quotedDatabase := pgx.Identifier{databaseName}.Sanitize()
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+quotedDatabase); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated PostgreSQL integration database: %v", err)
	}

	testConfig := adminConfig.Copy()
	testConfig.ConnConfig.Database = databaseName
	testConfig.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, testConfig)
	if err != nil {
		_, _ = adminPool.Exec(context.Background(), "DROP DATABASE "+quotedDatabase+" WITH (FORCE)")
		adminPool.Close()
		t.Fatalf("open isolated PostgreSQL integration database: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		_, _ = adminPool.Exec(context.Background(), "DROP DATABASE "+quotedDatabase+" WITH (FORCE)")
		adminPool.Close()
		t.Fatalf("ping isolated PostgreSQL integration database: %v", err)
	}

	t.Cleanup(func() {
		pool.Close()
		// 120 s, not the old 20 s to 30 s. This DROP queues behind the
		// CREATE DATABASE calls of every package that `go test ./...` runs at
		// the same time, so the wait is server load and not a hang. Two full
		// runs failed here with "drop isolated ... database: timeout" (#409).
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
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

func prepareCurrentApplicationSkillsProjects(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := pool.Exec(ctx, `
CREATE SCHEMA centry;
CREATE TABLE centry.project (
    id UUID PRIMARY KEY,
    suspended BOOLEAN NOT NULL DEFAULT FALSE
);
INSERT INTO centry.project (id, suspended) VALUES
    ('00000000-0000-0000-0000-000000000001', FALSE),
    ('00000000-0000-0000-0000-000000000002', FALSE),
    ('00000000-0000-0000-0000-000000000003', TRUE);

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
    ('00000000-0000-0000-0000-000000000016', 'editor-one@example.test', FALSE);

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
    ('00000000-0000-0000-0000-000000000001', 'models.applications.applications.details');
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
    ('00000000-0000-0000-0000-000000000101', '00000000-0000-0000-0000-000000000001', 'viewer'),
    ('00000000-0000-0000-0000-000000000102', '00000000-0000-0000-0000-000000000001', 'editor'),
    ('00000000-0000-0000-0000-000000000103', '00000000-0000-0000-0000-000000000001', 'restricted'),
    ('00000000-0000-0000-0000-000000000201', '00000000-0000-0000-0000-000000000002', 'viewer'),
    ('00000000-0000-0000-0000-000000000301', '00000000-0000-0000-0000-000000000003', 'viewer');
INSERT INTO public.auth_core__project_role_permission (
    project_id, role_id, permission
) VALUES
    ('00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000101', 'models.applications.applications.details'),
    ('00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000102', 'models.applications.applications.details'),
    ('00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000103', 'models.applications.skills.list'),
    ('00000000-0000-0000-0000-000000000002', '00000000-0000-0000-0000-000000000201', 'models.applications.applications.details'),
    ('00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000301', 'models.applications.applications.details');
INSERT INTO public.auth_core__project_user_role (
    project_id, user_id, role_id
) VALUES
    ('00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000011', '00000000-0000-0000-0000-000000000101'),
    ('00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000013', '00000000-0000-0000-0000-000000000103'),
    ('00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000014', '00000000-0000-0000-0000-000000000101'),
    ('00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000016', '00000000-0000-0000-0000-000000000102'),
    ('00000000-0000-0000-0000-000000000002', '00000000-0000-0000-0000-000000000012', '00000000-0000-0000-0000-000000000201'),
    ('00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000011', '00000000-0000-0000-0000-000000000301');

CREATE SCHEMA p_00000000000000000000000000000001;
CREATE SCHEMA p_00000000000000000000000000000002;

CREATE TABLE p_00000000000000000000000000000001.skills (
    id UUID PRIMARY KEY,
    name VARCHAR(128) NOT NULL,
    description VARCHAR(2304) NOT NULL,
    created_at TIMESTAMP NOT NULL DEFAULT now()
);
CREATE TABLE p_00000000000000000000000000000001.skill_versions (
    id UUID PRIMARY KEY,
    skill_id UUID NOT NULL REFERENCES p_00000000000000000000000000000001.skills(id) ON DELETE CASCADE,
    name VARCHAR(128) NOT NULL,
    instructions TEXT NOT NULL DEFAULT '',
    meta JSONB DEFAULT '{}'::jsonb,
    frontmatter_json JSONB
);
CREATE TABLE p_00000000000000000000000000000001.entity_skill_mapping (
    id INTEGER PRIMARY KEY,
    entity_version_id UUID NOT NULL,
    entity_type VARCHAR(50) NOT NULL,
    skill_id UUID NOT NULL REFERENCES p_00000000000000000000000000000001.skills(id) ON DELETE CASCADE,
    skill_version_id UUID NOT NULL REFERENCES p_00000000000000000000000000000001.skill_versions(id),
    UNIQUE (entity_version_id, skill_id, entity_type)
);
INSERT INTO p_00000000000000000000000000000001.skills (id, name, description, created_at) VALUES
    ('00000000-0000-0000-0000-000000000101', 'deploy', 'Deploy safely', now() AT TIME ZONE 'UTC'),
    ('00000000-0000-0000-0000-000000000102', 'review', 'Review changes', now() AT TIME ZONE 'UTC'),
    ('00000000-0000-0000-0000-000000000103', 'pipeline-only', 'Not an agent skill', now() AT TIME ZONE 'UTC');
INSERT INTO p_00000000000000000000000000000001.skill_versions (id, skill_id, name, meta, frontmatter_json) VALUES
    ('00000000-0000-0000-0000-000000000201', '00000000-0000-0000-0000-000000000101', 'release', '{"icon_meta":{"url":"/icons/deploy.svg","type":"image/svg+xml"}}',
     '{"user-invocable": false, "argument-hint": "  [environment]\n"}'),
    ('00000000-0000-0000-0000-000000000202', '00000000-0000-0000-0000-000000000102', 'base', '{}', NULL),
    ('00000000-0000-0000-0000-000000000203', '00000000-0000-0000-0000-000000000103', 'base', '{}', NULL);
INSERT INTO p_00000000000000000000000000000001.entity_skill_mapping (
    id, entity_version_id, entity_type, skill_id, skill_version_id
) VALUES
    (1, '00000000-0000-0000-0000-000000000301', 'agent', '00000000-0000-0000-0000-000000000101', '00000000-0000-0000-0000-000000000201'),
    (2, '00000000-0000-0000-0000-000000000301', 'agent', '00000000-0000-0000-0000-000000000102', '00000000-0000-0000-0000-000000000202'),
    (3, '00000000-0000-0000-0000-000000000301', 'pipeline', '00000000-0000-0000-0000-000000000103', '00000000-0000-0000-0000-000000000203'),
    (4, '00000000-0000-0000-0000-000000000302', 'agent', '00000000-0000-0000-0000-000000000103', '00000000-0000-0000-0000-000000000203');

CREATE TABLE p_00000000000000000000000000000002.skills (
    id UUID PRIMARY KEY,
    name VARCHAR(128) NOT NULL,
    description VARCHAR(2304) NOT NULL,
    created_at TIMESTAMP NOT NULL DEFAULT now()
);
CREATE TABLE p_00000000000000000000000000000002.skill_versions (
    id UUID PRIMARY KEY,
    skill_id UUID NOT NULL REFERENCES p_00000000000000000000000000000002.skills(id) ON DELETE CASCADE,
    name VARCHAR(128) NOT NULL,
    instructions TEXT NOT NULL DEFAULT '',
    meta JSONB DEFAULT '{}'::jsonb,
    frontmatter_json JSONB
);
CREATE TABLE p_00000000000000000000000000000002.entity_skill_mapping (
    id INTEGER PRIMARY KEY,
    entity_version_id UUID NOT NULL,
    entity_type VARCHAR(50) NOT NULL,
    skill_id UUID NOT NULL REFERENCES p_00000000000000000000000000000002.skills(id) ON DELETE CASCADE,
    skill_version_id UUID NOT NULL REFERENCES p_00000000000000000000000000000002.skill_versions(id),
    UNIQUE (entity_version_id, skill_id, entity_type)
);
INSERT INTO p_00000000000000000000000000000002.skills (id, name, description, created_at)
VALUES ('00000000-0000-0000-0000-000000000101', 'private-project-skill', 'Tenant two only', now() AT TIME ZONE 'UTC');
INSERT INTO p_00000000000000000000000000000002.skill_versions (id, skill_id, name, meta)
VALUES ('00000000-0000-0000-0000-000000000201', '00000000-0000-0000-0000-000000000101', 'base', '{}');
INSERT INTO p_00000000000000000000000000000002.entity_skill_mapping (
    id, entity_version_id, entity_type, skill_id, skill_version_id
) VALUES (1, '00000000-0000-0000-0000-000000000301', 'agent', '00000000-0000-0000-0000-000000000101', '00000000-0000-0000-0000-000000000201');`); err != nil {
		t.Fatalf("prepare current application-skills projects: %v", err)
	}
}
