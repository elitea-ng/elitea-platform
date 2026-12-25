package authsvc

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/jackc/pgx/v5/pgxpool"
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
    ('00000000-0000-0000-0000-000000000007', 'actor-active@example.test', false),
    ('00000000-0000-0000-0000-000000000008', 'actor-expired@example.test', false),
    ('00000000-0000-0000-0000-000000000009', 'actor-no-pat@example.test', false),
    ('00000000-0000-0000-0000-000000000010', 'actor-suspended@example.test', true),
    ('00000000-0000-0000-0000-000000000074', 'system_user_00000000-0000-0000-0000-000000000042@centry.user', false),
    ('00000000-0000-0000-0000-000000000075', 'system_user_00000000-0000-0000-0000-000000000043@centry.user', false),
    ('00000000-0000-0000-0000-000000000076', 'system_user_00000000-0000-0000-0000-000000000044@centry.user', false),
    ('00000000-0000-0000-0000-000000000077', 'system_user_00000000-0000-0000-0000-000000000045@centry.user', true),
    ('00000000-0000-0000-0000-000000000078', 'system_user_00000000-0000-0000-0000-000000000046@centry.user', false),
    ('00000000-0000-0000-0000-000000000079', 'system_user_00000000-0000-0000-0000-000000000047@centry.user', false),
    ('00000000-0000-0000-0000-000000000080', 'system_user_00000000-0000-0000-0000-000000000048@centry.user', false);

INSERT INTO centry.project (
    id, name, owner_id, secrets_json, plugins, keycloak_groups, create_success, suspended
) VALUES
    ('00000000-0000-0000-0000-000000000042', 'active', '00000000-0000-0000-0000-000000000007', '{}'::json, ARRAY[]::text[], '{}'::json, true, false),
    ('00000000-0000-0000-0000-000000000043', 'expired-token', '00000000-0000-0000-0000-000000000007', '{}'::json, ARRAY[]::text[], '{}'::json, true, false),
    ('00000000-0000-0000-0000-000000000044', 'no-token', '00000000-0000-0000-0000-000000000007', '{}'::json, ARRAY[]::text[], '{}'::json, true, false),
    ('00000000-0000-0000-0000-000000000045', 'suspended-system-user', '00000000-0000-0000-0000-000000000007', '{}'::json, ARRAY[]::text[], '{}'::json, true, false),
    ('00000000-0000-0000-0000-000000000046', 'suspended-project', '00000000-0000-0000-0000-000000000007', '{}'::json, ARRAY[]::text[], '{}'::json, true, true),
    ('00000000-0000-0000-0000-000000000047', 'active-cross-project', '00000000-0000-0000-0000-000000000007', '{}'::json, ARRAY[]::text[], '{}'::json, true, false),
    ('00000000-0000-0000-0000-000000000048', 'missing-system-role', '00000000-0000-0000-0000-000000000007', '{}'::json, ARRAY[]::text[], '{}'::json, true, false);

INSERT INTO public.auth_core__project_role (id, project_id, name)
VALUES
    ('00000000-0000-0000-0000-000000000142', '00000000-0000-0000-0000-000000000042', 'system'),
    ('00000000-0000-0000-0000-000000000143', '00000000-0000-0000-0000-000000000043', 'system'),
    ('00000000-0000-0000-0000-000000000144', '00000000-0000-0000-0000-000000000044', 'system'),
    ('00000000-0000-0000-0000-000000000145', '00000000-0000-0000-0000-000000000045', 'system'),
    ('00000000-0000-0000-0000-000000000146', '00000000-0000-0000-0000-000000000046', 'system'),
    ('00000000-0000-0000-0000-000000000147', '00000000-0000-0000-0000-000000000047', 'system'),
    ('00000000-0000-0000-0000-000000000148', '00000000-0000-0000-0000-000000000048', 'system');

INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
VALUES
    ('00000000-0000-0000-0000-000000000042', '00000000-0000-0000-0000-000000000074', '00000000-0000-0000-0000-000000000142'),
    ('00000000-0000-0000-0000-000000000043', '00000000-0000-0000-0000-000000000075', '00000000-0000-0000-0000-000000000143'),
    ('00000000-0000-0000-0000-000000000044', '00000000-0000-0000-0000-000000000076', '00000000-0000-0000-0000-000000000144'),
    ('00000000-0000-0000-0000-000000000045', '00000000-0000-0000-0000-000000000077', '00000000-0000-0000-0000-000000000145'),
    ('00000000-0000-0000-0000-000000000046', '00000000-0000-0000-0000-000000000078', '00000000-0000-0000-0000-000000000146'),
    ('00000000-0000-0000-0000-000000000047', '00000000-0000-0000-0000-000000000079', '00000000-0000-0000-0000-000000000147');

-- Legacy rows an earlier release wrote. The minter must not use them.
INSERT INTO public.auth_core__token (uuid, expires, user_id, name)
VALUES
    ('00000000-0000-0000-0000-000000000007', NULL, '00000000-0000-0000-0000-000000000007', 'Auto-issued at first sign-in (revocable)'),
    ('00000000-0000-0000-0000-000000000042', NULL, '00000000-0000-0000-0000-000000000074', 'api');`); err != nil {
		t.Fatal(err)
	}

	minter := NewPurposeTokenMinter(pool)
	validator := NewLocalValidator(pool, "unrelated-legacy-key")
	before := time.Now().UTC()

	actorToken, err := minter.MintActorToken(ctx, objectids.UserIDFromTestNumber(7))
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
	if principal.UserID != objectids.UserIDFromTestNumber(7).String() || principal.CredentialFormat != PATFormatV2 {
		t.Fatalf("actor principal = user %q format %q", principal.UserID, principal.CredentialFormat)
	}
	assertPurposeRow(ctx, t, pool, principal.TokenID, PurposeRun, before)

	// A second mint is a second row: nothing is cached or shared.
	again, err := minter.MintActorToken(ctx, objectids.UserIDFromTestNumber(7))
	if err != nil || again == actorToken {
		t.Fatalf("second actor mint: same=%t err=%v", again == actorToken, err)
	}
	for _, userID := range []objectids.UserID{objectids.UserIDFromTestNumber(9), objectids.UserIDFromTestNumber(10)} {
		if _, err := minter.MintActorToken(ctx, userID); userID == objectids.UserIDFromTestNumber(10) && !errors.Is(err, ErrTokenRejected) {
			t.Fatalf("suspended actor error = %v, want ErrTokenRejected", err)
		} else if userID == objectids.UserIDFromTestNumber(9) && err != nil {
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
	if systemToken.ProjectID() != objectids.ProjectIDFromTestNumber(42) || systemToken.UserID() != objectids.UserIDFromTestNumber(74) {
		t.Fatalf("project-system identity = project %d, user %s", systemToken.ProjectID(), systemToken.UserID())
	}
	systemPrincipal, err := validator.ValidateToken(ctx, systemToken.Token())
	if err != nil {
		t.Fatalf("validate the project system token: %v", err)
	}
	if systemPrincipal.UserID != objectids.UserIDFromTestNumber(74).String() {
		t.Fatalf("validated system principal user = %q, want 74", systemPrincipal.UserID)
	}
	assertPurposeRow(ctx, t, pool, systemPrincipal.TokenID, PurposeProjectSystem, before)

	for _, projectID := range []objectids.ProjectID{objectids.ProjectIDFromTestNumber(45), objectids.ProjectIDFromTestNumber(46), objectids.ProjectIDFromTestNumber(48), objectids.ProjectIDFromTestNumber(49)} {
		if _, err := minter.MintProjectSystemToken(ctx, projectID); !errors.Is(err, ErrTokenRejected) {
			t.Fatalf("project %d error = %v, want ErrTokenRejected", projectID, err)
		}
	}
	if userID, err := minter.CheckProjectSystemIdentity(ctx, objectids.ProjectIDFromTestNumber(42)); err != nil || userID != objectids.UserIDFromTestNumber(74) {
		t.Fatalf("CheckProjectSystemIdentity = %s, %v", userID, err)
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
VALUES ('00000000-0000-0000-0000-0000000000aa', NULL, '00000000-0000-0000-0000-000000000007', 'x', 'run')`); err == nil {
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
	return dbtest.New(t).Pool
}
