package identityrepo

// What the FORM provisioning plane leaves behind, against a real PostgreSQL.
//
// Before issue 2961 a first sign-in wrote a no-expiry legacy-format token
// row (ActorPATName) that the runtime then signed again for every run. A
// read of auth_core__token together with the signing key gave a working
// credential for every person. The runtime now mints a short-lived v2 token
// for each run, so a sign-in writes NO credential. These tests read the
// token table back after real provisioning: the absence of a row is the
// property, and only a database shows it.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/identity"
)

func TestFormProvisioningIssuesNoToken(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool := newActorPATTestDatabase(t, ctx)
	service := newProvisionService(t, pool, identity.ProvisioningPolicy{})

	t.Run("a first form login writes no token", func(t *testing.T) {
		result := provisionForm(t, ctx, service, "first-login")
		if tokens := actorPATRows(t, ctx, pool, result.UserID); len(tokens) != 0 {
			t.Fatalf("tokens = %+v, want none: a sign-in must not store a credential", tokens)
		}
	})

	t.Run("repeated logins write no token", func(t *testing.T) {
		first := provisionForm(t, ctx, service, "repeat-login")
		second := provisionForm(t, ctx, service, "repeat-login")
		if second.UserID != first.UserID {
			t.Fatalf("user ids = %s, %s", first.UserID, second.UserID)
		}
		if tokens := actorPATRows(t, ctx, pool, first.UserID); len(tokens) != 0 {
			t.Fatalf("tokens = %+v, want none", tokens)
		}
	})

	// A token an earlier release wrote, and a person's own key, are left
	// exactly as they are: a sign-in neither deletes nor changes them.
	t.Run("existing keys are left alone", func(t *testing.T) {
		var userID objectids.UserID
		if err := pool.QueryRow(ctx, `
INSERT INTO public.auth_core__user (email, name) VALUES ('own-key@example.test', 'Own Key')
RETURNING id`).Scan(&userID); err != nil {
			t.Fatal(err)
		}
		mustExec(t, ctx, pool, `
INSERT INTO public.auth_core__token (uuid, user_id, name)
VALUES ('own-key-uuid', $1, 'my laptop'), ('earlier-release-uuid', $1, $2)`,
			userID, ActorPATName)

		result := provisionForm(t, ctx, service, "own-key")
		if result.UserID != userID {
			t.Fatalf("user id = %s, want %s", result.UserID, userID)
		}
		tokens := actorPATRows(t, ctx, pool, result.UserID)
		if len(tokens) != 2 || tokens[0].name != "my laptop" || tokens[1].name != ActorPATName {
			t.Fatalf("tokens = %+v, want the two existing keys unchanged", tokens)
		}
	})

	t.Run("a suspended account is provisioned nothing", func(t *testing.T) {
		mustExec(t, ctx, pool, `
INSERT INTO public.auth_core__user (email, name, suspended)
VALUES ('suspended@example.test', 'Suspended', true)`)

		_, err := service.Provision(ctx, identity.ProvisionRequest{Assertion: identity.VerifiedAssertion{
			Provider:          "form",
			ProviderReference: "suspended",
			Email:             "suspended@example.test",
		}})
		if !errors.Is(err, identity.ErrIdentitySuspended) {
			t.Fatalf("error = %v, want %v", err, identity.ErrIdentitySuspended)
		}
		assertCount(t, ctx, pool, 0, `
SELECT count(*) FROM public.auth_core__token AS t
JOIN public.auth_core__user AS u ON u.id = t.user_id
WHERE u.email = 'suspended@example.test'`)
	})
}

func provisionForm(
	t *testing.T,
	ctx context.Context,
	service *identity.ProvisionService,
	reference string,
) identity.ProvisionResult {
	t.Helper()
	result, err := service.Provision(ctx, identity.ProvisionRequest{Assertion: identity.VerifiedAssertion{
		Provider:          "form",
		ProviderReference: reference,
		Email:             reference + "@example.test",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.UserID.Valid() {
		t.Fatalf("result = %+v", result)
	}
	return result
}

type actorPATRow struct {
	name    string
	uuid    string
	expires bool
}

func actorPATRows(t *testing.T, ctx context.Context, pool *pgxpool.Pool, userID objectids.UserID) []actorPATRow {
	t.Helper()
	rows, err := pool.Query(ctx, `
SELECT COALESCE(name, ''), COALESCE(uuid, ''), expires IS NOT NULL
FROM public.auth_core__token WHERE user_id = $1 ORDER BY lookup_no`, userID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	var tokens []actorPATRow
	for rows.Next() {
		var token actorPATRow
		if err := rows.Scan(&token.name, &token.uuid, &token.expires); err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return tokens
}

// newActorPATTestDatabase is the provisioning fixture. No role rows: this file
// is about the credential, and the grant has its own coverage in the
// HTTP-level test.
func newActorPATTestDatabase(t *testing.T, ctx context.Context) *pgxpool.Pool {
	t.Helper()
	return newIdentityTestDatabase(t, ctx)
}
