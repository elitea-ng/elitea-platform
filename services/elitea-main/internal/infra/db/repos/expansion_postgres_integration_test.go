package repos

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// TestCurrentExpansionAdaptersPostgresParity crosses the SQLC finder and scope
// adapters against a real PostgreSQL 16-18 database. It is an opt-in service
// integration test, not route, transport, or system E2E evidence.
func TestCurrentExpansionAdaptersPostgresParity(t *testing.T) {
	pool := newPostgresIntegrationPool(t)
	prepareCurrentExpansionPostgres(t, pool)

	finder, err := NewCurrentConfigurationsRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := NewCurrentExpansionScopeRepository(pool, objectids.ProjectIDFromTestNumber(41))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	publicProjectID, err := scope.PublicProjectID(ctx)
	if err != nil || publicProjectID != objectids.ProjectIDFromTestNumber(41) {
		t.Fatalf("injected public project=%s err=%v", publicProjectID, err)
	}

	team, found, err := finder.FindByEliteaTitle(ctx, objectids.ProjectIDFromTestNumber(7), "github_exact", false)
	if err != nil || !found || team.ProjectID != objectids.ProjectIDFromTestNumber(7) || team.Type != "github" ||
		team.Data["large"] != json.Number("9007199254740993") {
		t.Fatalf("team configuration=%#v found=%t err=%v", team, found, err)
	}
	for _, nonExact := range []string{"github", "GitHub_exact", "github_exact "} {
		configuration, found, err := finder.FindByEliteaTitle(ctx, objectids.ProjectIDFromTestNumber(7), nonExact, false)
		if err != nil || found || !configuration.ProjectID.IsZero() {
			t.Fatalf("non-exact title %q returned configuration=%#v found=%t err=%v", nonExact, configuration, found, err)
		}
	}

	shared, found, err := finder.FindByEliteaTitle(ctx, objectids.ProjectIDFromTestNumber(41), "public_shared", true)
	if err != nil || !found || shared.ProjectID != objectids.ProjectIDFromTestNumber(41) || shared.Type != "openapi" {
		t.Fatalf("public shared configuration=%#v found=%t err=%v", shared, found, err)
	}
	privatePublic, found, err := finder.FindByEliteaTitle(ctx, objectids.ProjectIDFromTestNumber(41), "public_private", true)
	if err != nil || found || !privatePublic.ProjectID.IsZero() {
		t.Fatalf("non-shared public row escaped filter: configuration=%#v found=%t err=%v", privatePublic, found, err)
	}

	assertCurrentPersonalProject(t, ctx, scope, objectids.UserIDFromTestNumber(100), objectids.ProjectIDFromTestNumber(73))
	assertCurrentPersonalProject(t, ctx, scope, objectids.UserIDFromTestNumber(103), objectids.ProjectIDFromTestNumber(41))
	// Current auth_get_user does not filter suspended users; preserve that
	// behavior for the canonical system-user fallback.
	assertCurrentPersonalProject(t, ctx, scope, objectids.UserIDFromTestNumber(104), objectids.ProjectIDFromTestNumber(73))
	for _, userID := range []objectids.UserID{objectids.UserIDFromTestNumber(101), objectids.UserIDFromTestNumber(102), objectids.UserIDFromTestNumber(105)} {
		projectID, err := scope.PersonalProjectID(ctx, userID)
		if !projectID.IsZero() || !errors.Is(err, ErrCurrentPersonalProjectNotFound) {
			t.Fatalf("user %s personal project=%s err=%v", userID, projectID, err)
		}
	}
}

func assertCurrentPersonalProject(
	t *testing.T,
	ctx context.Context,
	scope *CurrentExpansionScopeRepository,
	userID objectids.UserID,
	want objectids.ProjectID,
) {
	t.Helper()
	projectID, err := scope.PersonalProjectID(ctx, userID)
	if err != nil || projectID != want {
		t.Fatalf("user %s personal project=%s want=%s err=%v", userID, projectID, want, err)
	}
}

func prepareCurrentExpansionPostgres(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `
CREATE SCHEMA centry;
CREATE TABLE centry.project (
    id UUID PRIMARY KEY,
    name VARCHAR(256) NOT NULL,
    owner_id INTEGER NOT NULL,
    secrets_json JSON,
    plugins TEXT[],
    keycloak_groups JSON NOT NULL,
    create_success BOOLEAN NOT NULL,
    suspended BOOLEAN NOT NULL DEFAULT false
);
CREATE TABLE public.auth_core__user (
    id INTEGER PRIMARY KEY,
    email TEXT,
    name TEXT,
    last_login TIMESTAMP,
    suspended BOOLEAN NOT NULL DEFAULT false
);
CREATE UNIQUE INDEX ix_auth_core__user_email
    ON public.auth_core__user (email);
CREATE TABLE public.auth_core__project_user_role (
    id INTEGER PRIMARY KEY,
    project_id UUID NOT NULL,
    user_id INTEGER,
    role_id INTEGER
);

INSERT INTO centry.project (
    id, name, owner_id, secrets_json, plugins, keycloak_groups,
    create_success, suspended
) VALUES
    ('00000000-0000-0000-0000-000000000007', 'team-seven', '00000000-0000-0000-0000-000000000100', '{}', ARRAY['configuration'], '{}', true, false),
    ('00000000-0000-0000-0000-000000000041', 'configured-public', '00000000-0000-0000-0000-000000000001', '{}', ARRAY['configuration'], '{}', true, false),
    ('00000000-0000-0000-0000-000000000073', 'project_user_00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000100', '00000000-0000-0000-0000-000000000100', '{}', ARRAY['configuration'], '{}', true, false),
    ('00000000-0000-0000-0000-000000000074', 'project_user_00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000101', '00000000-0000-0000-0000-000000000101', '{}', ARRAY['configuration'], '{}', true, false);

INSERT INTO public.auth_core__user (id, email, name, suspended) VALUES
    ('00000000-0000-0000-0000-000000000100', 'member@example.invalid', 'member', false),
    ('00000000-0000-0000-0000-000000000101', 'system_user_00000000-0000-0000-0000-000000000007@centry.user', ':system:project:7:', false),
    ('00000000-0000-0000-0000-000000000102', 'ordinary@example.invalid', 'ordinary', false),
	('00000000-0000-0000-0000-000000000103', 'system_user_00000000-0000-0000-0000-000000000041@centry.user', ':system:project:41:', false),
	('00000000-0000-0000-0000-000000000104', 'system_user_00000000-0000-0000-0000-000000000073@centry.user', ':system:project:73:', true),
    ('00000000-0000-0000-0000-000000000105', 'system_user_00000000-0000-0000-0000-000000000007@centryXuser', ':system:project:malformed:', false);

INSERT INTO public.auth_core__project_user_role (id, project_id, user_id, role_id) VALUES
    (1, '00000000-0000-0000-0000-000000000073', '00000000-0000-0000-0000-000000000100', '00000000-0000-0000-0000-000000000010'),
	(2, '00000000-0000-0000-0000-000000000041', '00000000-0000-0000-0000-000000000103', '00000000-0000-0000-0000-000000000010'),
	(3, '00000000-0000-0000-0000-000000000073', '00000000-0000-0000-0000-000000000104', '00000000-0000-0000-0000-000000000010');

CREATE SCHEMA p_00000000000000000000000000000007;
CREATE TABLE p_00000000000000000000000000000007.configuration (
    id SERIAL PRIMARY KEY,
    uuid UUID NOT NULL UNIQUE,
    project_id UUID NOT NULL,
    label VARCHAR,
    elitea_title VARCHAR NOT NULL UNIQUE,
    type VARCHAR NOT NULL,
    section VARCHAR NOT NULL,
    data JSONB NOT NULL,
    meta JSONB NOT NULL,
    shared BOOLEAN NOT NULL,
    status_ok BOOLEAN NOT NULL,
    status_logs TEXT,
    source VARCHAR NOT NULL,
    author_id INTEGER,
    created_at TIMESTAMP NOT NULL DEFAULT now(),
    updated_at TIMESTAMP
);
INSERT INTO p_00000000000000000000000000000007.configuration (
    uuid, project_id, elitea_title, type, section, data, meta, shared,
    status_ok, source
, created_at) VALUES (
    '00000000-0000-0000-0000-000000000701', '00000000-0000-0000-0000-000000000007', 'github_exact',
    'github', 'credentials', '{"large":9007199254740993}'::jsonb,
    '{}'::jsonb, false, true, 'test'
, now() AT TIME ZONE 'UTC');

CREATE SCHEMA p_00000000000000000000000000000041;
CREATE TABLE p_00000000000000000000000000000041.configuration (LIKE p_00000000000000000000000000000007.configuration INCLUDING ALL);
INSERT INTO p_00000000000000000000000000000041.configuration (
    uuid, project_id, elitea_title, type, section, data, meta, shared,
    status_ok, source
, created_at) VALUES
    ('00000000-0000-0000-0000-000000004101', '00000000-0000-0000-0000-000000000041', 'public_shared',
     'openapi', 'credentials', '{"spec":"https://api.invalid"}'::jsonb,
     '{}'::jsonb, true, true, 'test', now() AT TIME ZONE 'UTC'),
    ('00000000-0000-0000-0000-000000004102', '00000000-0000-0000-0000-000000000041', 'public_private',
     'company_custom', 'credentials', '{}'::jsonb, '{}'::jsonb,
     false, true, 'test', now() AT TIME ZONE 'UTC');
`); err != nil {
		t.Fatalf("prepare current expansion PostgreSQL baseline: %v", err)
	}
}
