package legacyrbac

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

type deniedRow struct{}

func (deniedRow) Scan(...any) error { return pgx.ErrNoRows }

type countingPostgresStore struct {
	calls int
}

func (s *countingPostgresStore) Query(context.Context, string, ...any) (pgx.Rows, error) {
	s.calls++
	return nil, errors.New("unexpected query")
}

func (s *countingPostgresStore) QueryRow(context.Context, string, ...any) pgx.Row {
	s.calls++
	return deniedRow{}
}

func TestNormalizeModeKeepsLegacyPromptLibAlias(t *testing.T) {
	for _, test := range []struct {
		input string
		want  string
		ok    bool
	}{
		{input: "administration", want: auth.PermissionModeAdministration, ok: true},
		{input: "developer", want: auth.PermissionModeDeveloper, ok: true},
		{input: "default", want: auth.PermissionModeDefault, ok: true},
		{input: "prompt_lib", want: auth.PermissionModeDefault, ok: true},
		{input: "unknown", ok: false},
	} {
		got, err := normalizeMode(test.input)
		if (err == nil) != test.ok || got != test.want {
			t.Fatalf("normalizeMode(%q) = (%q, %v), want (%q, ok=%v)", test.input, got, err, test.want, test.ok)
		}
	}
}

func TestNewPostgresResolverWithNilPoolFailsClosed(t *testing.T) {
	resolver := NewPostgresResolver(nil)
	if _, err := resolver.ResolvePermissions(
		context.Background(),
		auth.User{ID: objectids.TokenIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), AuthType: "token"},
		auth.PermissionModeDefault,
		"00000000-0000-0000-0000-000000000007",
	); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("error = %v, want permission denied", err)
	}
}

func TestPostgresResolverRejectsIncompleteCachedTokenBeforeLookup(t *testing.T) {
	// A compatibility ID of 42 is deliberately ambiguous: both a user row and
	// a token row may have that number. Old or partially upgraded cache values
	// must be denied rather than selecting either row type.
	for _, test := range []struct {
		name      string
		principal auth.User
	}{
		{
			name:      "ID-only stale cache with numeric collision",
			principal: auth.User{ID: objectids.TokenIDFromTestNumber(42).String(), AuthType: "token"},
		},
		{
			name:      "owner ID without token ID",
			principal: auth.User{ID: objectids.TokenIDFromTestNumber(42).String(), UserID: objectids.UserIDFromTestNumber(42).String(), AuthType: "token"},
		},
		{
			name:      "token ID without owner ID",
			principal: auth.User{ID: objectids.TokenIDFromTestNumber(42).String(), TokenID: objectids.TokenIDFromTestNumber(42).String(), AuthType: "token"},
		},
		{
			name:      "typed token ID without auth type or owner ID",
			principal: auth.User{ID: objectids.TokenIDFromTestNumber(42).String(), TokenID: objectids.TokenIDFromTestNumber(42).String()},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &countingPostgresStore{}
			resolver := &PostgresResolver{store: store}

			_, err := resolver.resolveUserID(context.Background(), test.principal)
			if !errors.Is(err, ErrPermissionDenied) {
				t.Fatalf("error = %v, want ErrPermissionDenied", err)
			}
			if store.calls != 0 {
				t.Fatalf("database calls = %d, want 0 for incomplete token principal", store.calls)
			}
		})
	}
}

// TestPostgresResolverLegacyCompatibility crosses the real PostgreSQL protocol
// in an isolated opt-in database. It rolls all legacy-schema fixtures back.
func TestPostgresResolverLegacyCompatibility(t *testing.T) {
	const requireEnvironment = "ELITEA_REQUIRE_LEGACY_RBAC_POSTGRES_TEST"
	required := os.Getenv(requireEnvironment) == "true"
	databaseURL := testpg.DSN(os.Getenv("ELITEA_LEGACY_RBAC_TEST_DATABASE_URL"))
	if databaseURL == "" {
		if required {
			t.Fatal("ELITEA_REQUIRE_LEGACY_RBAC_POSTGRES_TEST requires ELITEA_LEGACY_RBAC_TEST_DATABASE_URL")
		}
		t.Skip("set ELITEA_LEGACY_RBAC_TEST_DATABASE_URL to an isolated PostgreSQL database")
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

	var existing *string
	if err := tx.QueryRow(ctx, `SELECT to_regclass('public.auth_core__user')::text`).Scan(&existing); err != nil {
		t.Fatal(err)
	}
	if existing != nil {
		if required {
			t.Fatal("required RBAC integration database already contains legacy auth_core tables")
		}
		t.Skip("RBAC integration test requires a database without legacy auth_core tables")
	}
	var centrySchema *string
	if err := tx.QueryRow(ctx, `SELECT to_regnamespace('centry')::text`).Scan(&centrySchema); err != nil {
		t.Fatal(err)
	}
	if centrySchema != nil {
		if required {
			t.Fatal("required RBAC integration database already contains the centry schema")
		}
		t.Skip("RBAC integration test requires a database without the centry schema")
	}

	if _, err := tx.Exec(ctx, `
CREATE SCHEMA centry;
CREATE TABLE public.auth_core__user (id bigint PRIMARY KEY, suspended boolean NOT NULL, last_login timestamp without time zone);
CREATE TABLE public.auth_core__token (id bigint PRIMARY KEY, user_id bigint NOT NULL, expires timestamp without time zone);
CREATE TABLE public.auth_core__role (id bigint PRIMARY KEY, name text NOT NULL, mode text NOT NULL);
CREATE TABLE public.auth_core__role_permission (id bigint PRIMARY KEY, role_id bigint NOT NULL, permission text NOT NULL);
CREATE TABLE public.auth_core__user_role (id bigint PRIMARY KEY, user_id bigint NOT NULL, role_id bigint NOT NULL);
CREATE TABLE public.auth_core__project_role (id bigint PRIMARY KEY, project_id uuid NOT NULL, name text NOT NULL);
CREATE TABLE public.auth_core__project_role_permission (id bigint PRIMARY KEY, project_id uuid NOT NULL, role_id bigint NOT NULL, permission text NOT NULL);
CREATE TABLE public.auth_core__project_user_role (id bigint PRIMARY KEY, project_id uuid NOT NULL, user_id bigint NOT NULL, role_id bigint NOT NULL);
CREATE TABLE centry.project (id uuid PRIMARY KEY, suspended boolean NOT NULL);

INSERT INTO public.auth_core__user (id, suspended) VALUES ('00000000-0000-0000-0000-000000000001', false), ('00000000-0000-0000-0000-000000000002', true);
INSERT INTO public.auth_core__token (id, user_id, expires) VALUES
    ('00000000-0000-0000-0000-000000000100', '00000000-0000-0000-0000-000000000001', (clock_timestamp() AT TIME ZONE 'UTC') + interval '1 hour'),
    ('00000000-0000-0000-0000-000000000101', '00000000-0000-0000-0000-000000000001', (clock_timestamp() AT TIME ZONE 'UTC') - interval '1 hour'),
    ('00000000-0000-0000-0000-000000000102', '00000000-0000-0000-0000-000000000002', (clock_timestamp() AT TIME ZONE 'UTC') + interval '1 hour');
INSERT INTO public.auth_core__role (id, name, mode) VALUES
    ('00000000-0000-0000-0000-000000000010', 'editor', 'default'),
    ('00000000-0000-0000-0000-000000000011', 'admin', 'administration'),
    ('00000000-0000-0000-0000-000000000012', 'editor', 'developer');
INSERT INTO public.auth_core__role_permission (id, role_id, permission) VALUES
    (20, '00000000-0000-0000-0000-000000000010', 'fallback.details'),
    (21, '00000000-0000-0000-0000-000000000010', 'fallback.list'),
    (22, '00000000-0000-0000-0000-000000000011', 'central.administration'),
    (23, '00000000-0000-0000-0000-000000000012', 'central.developer');
INSERT INTO public.auth_core__user_role (id, user_id, role_id) VALUES
    (30, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000011'),
    (31, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000012');
INSERT INTO centry.project (id, suspended) VALUES ('00000000-0000-0000-0000-000000000007', false), ('00000000-0000-0000-0000-000000000008', true);
INSERT INTO public.auth_core__project_role (id, project_id, name) VALUES
    ('00000000-0000-0000-0000-000000000040', '00000000-0000-0000-0000-000000000007', 'editor'),
    ('00000000-0000-0000-0000-000000000041', '00000000-0000-0000-0000-000000000008', 'editor');
INSERT INTO public.auth_core__project_user_role (id, project_id, user_id, role_id) VALUES
    (50, '00000000-0000-0000-0000-000000000007', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000040'),
    (51, '00000000-0000-0000-0000-000000000008', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000041');
INSERT INTO public.auth_core__project_role_permission (id, project_id, role_id, permission) VALUES
    (60, '00000000-0000-0000-0000-000000000007', '00000000-0000-0000-0000-000000000040', 'project.override');`); err != nil {
		t.Fatal(err)
	}
	if err := dbtest.ApplyPATSecretHash(ctx, tx); err != nil {
		t.Fatal(err)
	}

	resolver := &PostgresResolver{store: tx}
	assertResolution(t, resolver, auth.User{ID: objectids.UserIDFromTestNumber(1).String(), AuthType: "user"}, auth.PermissionModeDefault, "00000000-0000-0000-0000-000000000007", objectids.UserIDFromTestNumber(1), []string{"project.override"})

	if _, err := tx.Exec(ctx, `DELETE FROM public.auth_core__project_role_permission WHERE project_id = '00000000-0000-0000-0000-000000000007'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SET LOCAL TIME ZONE 'Pacific/Honolulu'`); err != nil {
		t.Fatal(err)
	}
	assertResolution(t, resolver, auth.User{ID: objectids.UserIDFromTestNumber(1).String(), AuthType: "user"}, "prompt_lib", "00000000-0000-0000-0000-000000000007", objectids.UserIDFromTestNumber(1), []string{"fallback.details", "fallback.list"})
	assertResolution(t, resolver, auth.User{ID: objectids.TokenIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), TokenID: objectids.TokenIDFromTestNumber(100).String(), AuthType: "token"}, auth.PermissionModeDefault, "00000000-0000-0000-0000-000000000007", objectids.UserIDFromTestNumber(1), []string{"fallback.details", "fallback.list"})
	var lastLogin *time.Time
	if err := tx.QueryRow(ctx, `SELECT last_login FROM public.auth_core__user WHERE id = '00000000-0000-0000-0000-000000000001'`).Scan(&lastLogin); err != nil {
		t.Fatal(err)
	}
	if lastLogin == nil || lastLogin.UTC().Format("2006-01-02") != time.Now().UTC().Format("2006-01-02") {
		t.Fatalf("token permission lookup last_login = %v, want current UTC day", lastLogin)
	}
	assertResolution(t, resolver, auth.User{ID: objectids.UserIDFromTestNumber(1).String(), AuthType: "user", CredentialKind: auth.CredentialKindSession}, auth.PermissionModeAdministration, "", objectids.UserIDFromTestNumber(1), []string{"central.administration"})
	assertResolution(t, resolver, auth.User{ID: objectids.UserIDFromTestNumber(1).String(), AuthType: "user"}, auth.PermissionModeDeveloper, "", objectids.UserIDFromTestNumber(1), []string{"central.developer"})

	for _, test := range []struct {
		principal auth.User
		projectID string
	}{
		{principal: auth.User{ID: objectids.TokenIDFromTestNumber(100).String(), AuthType: "token"}, projectID: "00000000-0000-0000-0000-000000000007"},
		{principal: auth.User{ID: objectids.TokenIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), AuthType: "token"}, projectID: "00000000-0000-0000-0000-000000000007"},
		{principal: auth.User{ID: objectids.TokenIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), TokenID: objectids.TokenIDFromTestNumber(101).String(), AuthType: "token"}, projectID: "00000000-0000-0000-0000-000000000007"},
		{principal: auth.User{ID: objectids.TokenIDFromTestNumber(2).String(), UserID: objectids.UserIDFromTestNumber(2).String(), TokenID: objectids.TokenIDFromTestNumber(102).String(), AuthType: "token"}, projectID: "00000000-0000-0000-0000-000000000007"},
		{principal: auth.User{ID: objectids.UserIDFromTestNumber(2).String(), AuthType: "user"}, projectID: "00000000-0000-0000-0000-000000000007"},
		{principal: auth.User{ID: objectids.TokenIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(999).String(), TokenID: objectids.TokenIDFromTestNumber(100).String(), AuthType: "token"}, projectID: "00000000-0000-0000-0000-000000000007"},
		{principal: auth.User{ID: objectids.UserIDFromTestNumber(999).String(), AuthType: "user"}, projectID: "00000000-0000-0000-0000-000000000007"},
		{principal: auth.User{ID: objectids.UserIDFromTestNumber(1).String(), AuthType: "user"}, projectID: "00000000-0000-0000-0000-000000000008"},
		{principal: auth.User{ID: objectids.UserIDFromTestNumber(1).String(), AuthType: "user"}, projectID: "999"},
	} {
		if _, err := resolver.ResolvePermissions(ctx, test.principal, auth.PermissionModeDefault, test.projectID); !errors.Is(err, ErrPermissionDenied) {
			t.Fatalf("principal=%+v project=%q error=%v, want permission denied", test.principal, test.projectID, err)
		}
	}
}

func assertResolution(
	t *testing.T,
	resolver *PostgresResolver,
	principal auth.User,
	mode string,
	projectID string,
	wantUserID objectids.UserID,
	wantPermissions []string,
) {
	t.Helper()
	resolution, err := resolver.ResolvePermissions(context.Background(), principal, mode, projectID)
	if err != nil {
		t.Fatal(err)
	}
	if resolution.UserID != wantUserID || !reflect.DeepEqual(resolution.Permissions, wantPermissions) {
		t.Fatalf("resolution = %+v, want user=%s permissions=%v", resolution, wantUserID, wantPermissions)
	}
}
