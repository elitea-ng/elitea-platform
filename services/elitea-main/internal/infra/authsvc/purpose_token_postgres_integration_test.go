package authsvc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	dbschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/schema"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The runtime's tokens are minted NEW, in the v2 format, with a purpose and
// the 24-hour lifetime (issue 2961). The stored legacy rows of the actor and
// of the project system user are neither read nor signed: a mint leaves
// them as they are, and a project without any token row still gets one.
func TestPostgresPurposeTokensAreMintedNewInTheV2Format(t *testing.T) {
	pool := newProjectSystemPATTestDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__user (id, email, suspended)
VALUES
    (7, 'actor-active@example.test', false),
    (8, 'actor-expired@example.test', false),
    (9, 'actor-no-pat@example.test', false),
    (10, 'actor-suspended@example.test', true),
    (74, 'system_user_00000000-0000-0000-0000-000000000042@centry.user', false),
    (75, 'system_user_00000000-0000-0000-0000-000000000043@centry.user', false),
    (76, 'system_user_00000000-0000-0000-0000-000000000044@centry.user', false),
    (77, 'system_user_00000000-0000-0000-0000-000000000045@centry.user', true),
    (78, 'system_user_00000000-0000-0000-0000-000000000046@centry.user', false),
    (79, 'system_user_00000000-0000-0000-0000-000000000047@centry.user', false),
    (80, 'system_user_00000000-0000-0000-0000-000000000048@centry.user', false);

INSERT INTO centry.project (
    id, name, owner_id, secrets_json, plugins, keycloak_groups, create_success, suspended
) VALUES
    ('00000000-0000-0000-0000-000000000042', 'active', 7, '{}'::json, ARRAY[]::text[], '{}'::json, true, false),
    ('00000000-0000-0000-0000-000000000043', 'expired-token', 7, '{}'::json, ARRAY[]::text[], '{}'::json, true, false),
    ('00000000-0000-0000-0000-000000000044', 'no-token', 7, '{}'::json, ARRAY[]::text[], '{}'::json, true, false),
    ('00000000-0000-0000-0000-000000000045', 'suspended-system-user', 7, '{}'::json, ARRAY[]::text[], '{}'::json, true, false),
    ('00000000-0000-0000-0000-000000000046', 'suspended-project', 7, '{}'::json, ARRAY[]::text[], '{}'::json, true, true),
    ('00000000-0000-0000-0000-000000000047', 'active-cross-project', 7, '{}'::json, ARRAY[]::text[], '{}'::json, true, false),
    ('00000000-0000-0000-0000-000000000048', 'missing-system-role', 7, '{}'::json, ARRAY[]::text[], '{}'::json, true, false);

INSERT INTO public.auth_core__project_role (id, project_id, name)
VALUES
    (142, '00000000-0000-0000-0000-000000000042', 'system'),
    (143, '00000000-0000-0000-0000-000000000043', 'system'),
    (144, '00000000-0000-0000-0000-000000000044', 'system'),
    (145, '00000000-0000-0000-0000-000000000045', 'system'),
    (146, '00000000-0000-0000-0000-000000000046', 'system'),
    (147, '00000000-0000-0000-0000-000000000047', 'system'),
    (148, '00000000-0000-0000-0000-000000000048', 'system');

INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
VALUES
    ('00000000-0000-0000-0000-000000000042', 74, 142),
    ('00000000-0000-0000-0000-000000000043', 75, 143),
    ('00000000-0000-0000-0000-000000000044', 76, 144),
    ('00000000-0000-0000-0000-000000000045', 77, 145),
    ('00000000-0000-0000-0000-000000000046', 78, 146),
    ('00000000-0000-0000-0000-000000000047', 79, 147);

-- Legacy rows an earlier release wrote. The minter must not use them.
INSERT INTO public.auth_core__token (uuid, expires, user_id, name)
VALUES
    ('00000000-0000-0000-0000-000000000007', NULL, 7, 'Auto-issued at first sign-in (revocable)'),
    ('00000000-0000-0000-0000-000000000042', NULL, 74, 'api');`); err != nil {
		t.Fatal(err)
	}

	minter := NewPurposeTokenMinter(pool)
	validator := NewLocalValidator(pool, "unrelated-legacy-key")
	before := time.Now().UTC()

	actorToken, err := minter.MintActorToken(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(actorToken, PATv2Prefix) {
		t.Fatalf("actor token is not in the v2 format")
	}
	principal, err := validator.ValidateToken(ctx, actorToken)
	if err != nil {
		t.Fatalf("validate the actor token: %v", err)
	}
	if principal.UserID != "7" || principal.CredentialFormat != PATFormatV2 {
		t.Fatalf("actor principal = user %q format %q", principal.UserID, principal.CredentialFormat)
	}
	assertPurposeRow(ctx, t, pool, principal.TokenID, PurposeRun, before)

	// A second mint is a second row: nothing is cached or shared.
	again, err := minter.MintActorToken(ctx, 7)
	if err != nil || again == actorToken {
		t.Fatalf("second actor mint: same=%t err=%v", again == actorToken, err)
	}
	for _, userID := range []int64{9, 10} {
		if _, err := minter.MintActorToken(ctx, userID); userID == 10 && !errors.Is(err, ErrTokenRejected) {
			t.Fatalf("suspended actor error = %v, want ErrTokenRejected", err)
		} else if userID == 9 && err != nil {
			t.Fatalf("an active actor without any token row gets one: %v", err)
		}
	}

	if _, err := minter.MintProjectSystemToken(ctx, objectids.ProjectIDFromTestNumber(44)); err != nil {
		t.Fatalf("a project whose system identity holds no token row gets one: %v", err)
	}
	systemToken, err := minter.MintProjectSystemToken(ctx, objectids.ProjectIDFromTestNumber(42))
	if err != nil {
		t.Fatal(err)
	}
	if systemToken.ProjectID() != objectids.ProjectIDFromTestNumber(42) || systemToken.UserID() != 74 {
		t.Fatalf("project-system identity = project %d, user %d", systemToken.ProjectID(), systemToken.UserID())
	}
	systemPrincipal, err := validator.ValidateToken(ctx, systemToken.Token())
	if err != nil {
		t.Fatalf("validate the project system token: %v", err)
	}
	if systemPrincipal.UserID != "74" {
		t.Fatalf("validated system principal user = %q, want 74", systemPrincipal.UserID)
	}
	assertPurposeRow(ctx, t, pool, systemPrincipal.TokenID, PurposeProjectSystem, before)

	for _, projectID := range []objectids.ProjectID{objectids.ProjectIDFromTestNumber(45), objectids.ProjectIDFromTestNumber(46), objectids.ProjectIDFromTestNumber(48), objectids.ProjectIDFromTestNumber(49)} {
		if _, err := minter.MintProjectSystemToken(ctx, projectID); !errors.Is(err, ErrTokenRejected) {
			t.Fatalf("project %d error = %v, want ErrTokenRejected", projectID, err)
		}
	}
	if userID, err := minter.CheckProjectSystemIdentity(ctx, objectids.ProjectIDFromTestNumber(42)); err != nil || userID != 74 {
		t.Fatalf("CheckProjectSystemIdentity = %d, %v", userID, err)
	}

	// The legacy rows are unchanged and still the only legacy rows.
	var legacyRows int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FROM public.auth_core__token
WHERE secret_hash IS NULL AND purpose IS NULL`).Scan(&legacyRows); err != nil {
		t.Fatal(err)
	}
	if legacyRows != 2 {
		t.Fatalf("legacy rows = %d, want the 2 seeded ones", legacyRows)
	}

	// Revocation is a row delete: the deleted token stops validating.
	tokenID, _ := strconv.Atoi(principal.TokenID)
	if _, err := pool.Exec(ctx, `DELETE FROM public.auth_core__token WHERE id = $1`, tokenID); err != nil {
		t.Fatal(err)
	}
	if _, err := validator.ValidateToken(ctx, actorToken); !errors.Is(err, ErrTokenRejected) {
		t.Fatalf("a deleted purpose token validates: %v", err)
	}

	// The CHECK of shared 0375: a purpose row is a v2 row with an expiry.
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__token (uuid, expires, user_id, name, purpose)
VALUES ('00000000-0000-0000-0000-0000000000aa', NULL, 7, 'x', 'run')`); err == nil {
		t.Fatal("a legacy row with a purpose was accepted")
	}
}

func assertPurposeRow(ctx context.Context, t *testing.T, pool *pgxpool.Pool, tokenID, purpose string, before time.Time) {
	t.Helper()
	id, err := strconv.Atoi(tokenID)
	if err != nil {
		t.Fatal(err)
	}
	var (
		gotPurpose *string
		expires    *time.Time
		hashed     bool
	)
	if err := pool.QueryRow(ctx, `
SELECT purpose, expires, secret_hash IS NOT NULL FROM public.auth_core__token WHERE id = $1`, id).
		Scan(&gotPurpose, &expires, &hashed); err != nil {
		t.Fatal(err)
	}
	if gotPurpose == nil || *gotPurpose != purpose || !hashed || expires == nil {
		t.Fatalf("row %d purpose=%v hashed=%t expires=%v", id, gotPurpose, hashed, expires)
	}
	lifetime := expires.Sub(before)
	if lifetime < PurposeTokenLifetime-time.Minute || lifetime > PurposeTokenLifetime+time.Minute {
		t.Fatalf("row %d lifetime = %s, want about %s", id, lifetime, PurposeTokenLifetime)
	}
}

func newProjectSystemPATTestDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	adminURL := testpg.DSN(os.Getenv("ELITEA_AUTH_TEST_DATABASE_URL"))
	if adminURL == "" {
		t.Skip("set ELITEA_AUTH_TEST_DATABASE_URL to an isolated PostgreSQL admin database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	adminConfig, err := pgxpool.ParseConfig(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	adminPool, err := pgxpool.NewWithConfig(ctx, adminConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adminPool.Close)

	databaseName := fmt.Sprintf("elitea_index_identity_test_%d", time.Now().UnixNano())
	identifier := pgx.Identifier{databaseName}.Sanitize()
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+identifier); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, _ = adminPool.Exec(cleanupCtx,
			`SELECT pg_terminate_backend(pid)
			 FROM pg_stat_activity
			 WHERE datname = $1 AND pid <> pg_backend_pid()`,
			databaseName,
		)
		_, _ = adminPool.Exec(cleanupCtx, "DROP DATABASE IF EXISTS "+identifier)
	})

	testConfig := adminConfig.Copy()
	testConfig.ConnConfig.Database = databaseName
	pool, err := pgxpool.NewWithConfig(ctx, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, dbschema.AuthCoreBaselineSQLCProjection); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, dbschema.CentryProjectsBaselineSQLCProjection); err != nil {
		t.Fatal(err)
	}
	// GetActivePATPrincipalByUUID LEFT JOINs elitea_identity.token_project_binding
	// on every credential validation (ADR-0018). A database without that table
	// answers every token with 42P01, so the harness applies the REAL migration
	// rather than a hand-copied projection.
	bindingMigration, err := platformmigrations.Files.ReadFile("shared/0071_token_project_binding.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(bindingMigration)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"shared/0369_pat_secret_hash.sql", "shared/0375_pat_purpose.sql"} {
		body, err := platformmigrations.Files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	return pool
}
