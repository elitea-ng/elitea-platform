package auth

// CI-only: skipped without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identityrepo"
)

// The account a fresh sign-in names is read from the tables, and only an
// account that is active, is not the reserved emergency account, and has a
// link bound to THIS provider and issuer is one.
func TestLookupLinkedUserNamesOnlyAnActiveAccountBoundToThisProvider(t *testing.T) {
	pool := dbtest.New(t).Pool
	ctx := context.Background()
	binding := identityrepo.ProviderBinding{Key: "entra", Issuer: "https://login.example.test/tenant-1/v2.0"}

	add := func(email string, suspended bool, ref string) objectids.UserID {
		var id objectids.UserID
		require.NoError(t, pool.QueryRow(ctx,
			`INSERT INTO public.auth_core__user (email, name, suspended) VALUES ($1, $1, $2) RETURNING id`,
			email, suspended).Scan(&id))
		_, err := pool.Exec(ctx, `INSERT INTO public.auth_core__user_provider (user_id, provider_ref) VALUES ($1, $2)`, id, ref)
		require.NoError(t, err)
		return id
	}
	bind := func(id objectids.UserID, ref string, b identityrepo.ProviderBinding) {
		_, err := pool.Exec(ctx, `INSERT INTO elitea_auth.identity_bindings (provider_ref, provider_key, issuer, user_id)
			VALUES ($1, $2, $3, $4)`, ref, b.Key, b.Issuer, id)
		require.NoError(t, err)
	}

	alice := add("alice@example.test", false, "oidc:alice")
	bind(alice, "oidc:alice", binding)
	suspended := add("gone@example.test", true, "oidc:gone")
	bind(suspended, "oidc:gone", binding)
	reserved := add(adminaccess.ReservedBreakGlassEmail, false, "oidc:reserved")
	bind(reserved, "oidc:reserved", binding)
	otherKey := add("key@example.test", false, "oidc:other-key")
	bind(otherKey, "oidc:other-key", identityrepo.ProviderBinding{Key: "okta", Issuer: binding.Issuer})
	otherIssuer := add("issuer@example.test", false, "oidc:other-issuer")
	bind(otherIssuer, "oidc:other-issuer", identityrepo.ProviderBinding{Key: binding.Key, Issuer: "https://login.example.test/tenant-2/v2.0"})
	add("unbound@example.test", false, "oidc:unbound") // a link that no sign-in has bound yet

	got, err := lookupLinkedUser(ctx, pool, binding, "oidc:alice")
	require.NoError(t, err)
	require.Equal(t, alice, got)

	for name, ref := range map[string]string{
		"a suspended account":                    "oidc:gone",
		"the reserved emergency account":         "oidc:reserved",
		"a link bound to another provider key":   "oidc:other-key",
		"a link bound to another issuer":         "oidc:other-issuer",
		"a link with no identity binding":        "oidc:unbound",
		"a subject that is linked to no account": "oidc:nobody",
	} {
		_, err := lookupLinkedUser(ctx, pool, binding, ref)
		require.ErrorIs(t, err, errNoLinkedAccount, name)
	}
	for name, incomplete := range map[string]identityrepo.ProviderBinding{
		"no key": {Issuer: binding.Issuer}, "no issuer": {Key: binding.Key}, "neither": {},
	} {
		_, err := lookupLinkedUser(ctx, pool, incomplete, "oidc:alice")
		require.ErrorIs(t, err, errNoLinkedAccount, name)
	}
	_, err = lookupLinkedUser(ctx, nil, binding, "oidc:alice")
	require.ErrorIs(t, err, errNoLinkedAccount, "no database is no answer")

	// The lookups wrote nothing: the unbound link is still unbound.
	var bindings int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM elitea_auth.identity_bindings`).Scan(&bindings))
	require.Equal(t, 5, bindings)
}
