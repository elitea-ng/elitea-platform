package scimclient

// The SCIM client store against a real PostgreSQL.
//
// The database has every migration and is converted to GUIDs, as after an
// upgrade, so this test cannot pass against a schema the migrations do not create.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

func TestABearerSecretAuthenticatesAndIsStoredOnlyAsAHash(t *testing.T) {
	pool := newClientPool(t)
	store := NewStore(pool, 0)
	ctx := context.Background()

	creator := objectids.UserIDFromTestNumber(7)
	issued, err := store.Create(ctx, "  Entra ID  ", MethodBearer, nil, &creator)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(issued.Secret, PrefixBearerSecret))
	require.Equal(t, "Entra ID", issued.Client.Name)
	require.Empty(t, issued.Client.ClientID)
	require.Equal(t, issued.Secret[len(issued.Secret)-4:], issued.Client.SecretHint)

	// The secret itself is nowhere in the row.
	var hash, hint string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT secret_hash, secret_hint FROM elitea_auth.scim_clients WHERE id = $1`, issued.Client.ID).Scan(&hash, &hint))
	require.Equal(t, HashSecret(issued.Secret), hash)
	require.NotContains(t, hash, issued.Secret)

	principal, err := store.Authenticate(ctx, issued.Secret)
	require.NoError(t, err)
	require.Equal(t, issued.Client.ID, principal.ID)
	require.Equal(t, "scim:Entra ID", principal.ActorLabel())

	// A wrong secret of the right shape is rejected.
	other, err := randomToken(PrefixBearerSecret, secretBytes)
	require.NoError(t, err)
	_, err = store.Authenticate(ctx, other)
	require.ErrorIs(t, err, ErrRejected)

	// The listing never carries the secret: the type has no field for it.
	clients, err := store.List(ctx)
	require.NoError(t, err)
	require.Len(t, clients, 1)
	require.Equal(t, creator, *clients[0].CreatedBy)

	// last_used_at is written once, then throttled.
	store.TouchLastUsed(ctx, principal.ID)
	listed, err := store.Get(ctx, principal.ID)
	require.NoError(t, err)
	require.NotNil(t, listed.LastUsedAt)
}

func TestRotateInvalidatesTheOldSecretImmediately(t *testing.T) {
	pool := newClientPool(t)
	store := NewStore(pool, 0)
	ctx := context.Background()

	issued, err := store.Create(ctx, "okta", MethodBearer, nil, nil)
	require.NoError(t, err)
	rotated, err := store.Rotate(ctx, issued.Client.ID)
	require.NoError(t, err)
	require.NotEqual(t, issued.Secret, rotated.Secret)
	require.NotNil(t, rotated.Client.RotatedAt)

	_, err = store.Authenticate(ctx, issued.Secret)
	require.ErrorIs(t, err, ErrRejected, "the old secret must stop working at once")
	_, err = store.Authenticate(ctx, rotated.Secret)
	require.NoError(t, err)
}

func TestClientCredentialsIssueAnAccessTokenThatAuthenticates(t *testing.T) {
	pool := newClientPool(t)
	store := NewStore(pool, 0)
	ctx := context.Background()

	issued, err := store.Create(ctx, "entra-oauth", MethodClientCredentials, nil, nil)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(issued.Client.ClientID, PrefixClientID))
	require.True(t, strings.HasPrefix(issued.Secret, PrefixClientSecret))

	// The client secret is not itself a SCIM bearer credential.
	_, err = store.Authenticate(ctx, issued.Secret)
	require.ErrorIs(t, err, ErrRejected)

	_, _, err = store.IssueAccessToken(ctx, issued.Client.ClientID, issued.Secret+"x")
	require.ErrorIs(t, err, ErrRejected)
	_, _, err = store.IssueAccessToken(ctx, "scimc_AAAAAAAAAAAAAAAAAAAAAA", issued.Secret)
	require.ErrorIs(t, err, ErrRejected)

	token, principal, err := store.IssueAccessToken(ctx, issued.Client.ClientID, issued.Secret)
	require.NoError(t, err)
	require.Equal(t, time.Hour, token.ExpiresIn)
	require.Equal(t, issued.Client.ID, principal.ID)
	require.True(t, strings.HasPrefix(token.Token, PrefixAccessToken))

	authenticated, err := store.Authenticate(ctx, token.Token)
	require.NoError(t, err)
	require.Equal(t, issued.Client.ID, authenticated.ID)

	// An expired access token is rejected.
	_, err = pool.Exec(ctx, `UPDATE elitea_auth.scim_access_tokens SET expires_at = now() - interval '1 second'`)
	require.NoError(t, err)
	_, err = store.Authenticate(ctx, token.Token)
	require.ErrorIs(t, err, ErrRejected)

	// Rotation revokes every outstanding access token.
	fresh, _, err := store.IssueAccessToken(ctx, issued.Client.ClientID, issued.Secret)
	require.NoError(t, err)
	rotated, err := store.Rotate(ctx, issued.Client.ID)
	require.NoError(t, err)
	_, err = store.Authenticate(ctx, fresh.Token)
	require.ErrorIs(t, err, ErrRejected)
	_, _, err = store.IssueAccessToken(ctx, issued.Client.ClientID, issued.Secret)
	require.ErrorIs(t, err, ErrRejected, "the old client secret must stop working at once")
	_, _, err = store.IssueAccessToken(ctx, issued.Client.ClientID, rotated.Secret)
	require.NoError(t, err)
}

func TestARevokedClientNoLongerAuthenticates(t *testing.T) {
	pool := newClientPool(t)
	store := NewStore(pool, 0)
	ctx := context.Background()

	bearer, err := store.Create(ctx, "bearer", MethodBearer, nil, nil)
	require.NoError(t, err)
	oauth, err := store.Create(ctx, "oauth", MethodClientCredentials, nil, nil)
	require.NoError(t, err)
	token, _, err := store.IssueAccessToken(ctx, oauth.Client.ClientID, oauth.Secret)
	require.NoError(t, err)

	for _, id := range []objectids.ScimClientID{bearer.Client.ID, oauth.Client.ID} {
		revoked, err := store.Revoke(ctx, id)
		require.NoError(t, err)
		require.NotNil(t, revoked.RevokedAt)
	}
	_, err = store.Authenticate(ctx, bearer.Secret)
	require.ErrorIs(t, err, ErrRejected)
	_, err = store.Authenticate(ctx, token.Token)
	require.ErrorIs(t, err, ErrRejected)
	_, _, err = store.IssueAccessToken(ctx, oauth.Client.ClientID, oauth.Secret)
	require.ErrorIs(t, err, ErrRejected)

	_, err = store.Rotate(ctx, bearer.Client.ID)
	require.ErrorIs(t, err, ErrRevoked)

	require.NoError(t, store.Delete(ctx, bearer.Client.ID))
	require.ErrorIs(t, store.Delete(ctx, bearer.Client.ID), ErrNotFound)
	_, err = store.Revoke(ctx, bearer.Client.ID)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestClientNamesAreUniqueAndMethodsAreChecked(t *testing.T) {
	pool := newClientPool(t)
	store := NewStore(pool, 0)
	ctx := context.Background()

	_, err := store.Create(ctx, "Entra", MethodBearer, nil, nil)
	require.NoError(t, err)
	_, err = store.Create(ctx, " entra ", MethodClientCredentials, nil, nil)
	require.ErrorIs(t, err, ErrDuplicateName)
	_, err = store.Create(ctx, "other", "password", nil, nil)
	require.ErrorIs(t, err, ErrInvalidMethod)
	_, err = store.Create(ctx, "", MethodBearer, nil, nil)
	require.ErrorIs(t, err, ErrInvalidName)
}

// A token minted with a secret that a rotation replaced must not authenticate,
// even when its row survives the rotation. The row below is what a concurrent
// issue leaves behind when its INSERT commits after Rotate deleted the others.
func TestATokenBoundToARotatedSecretIsRefused(t *testing.T) {
	pool := newClientPool(t)
	store := NewStore(pool, 0)
	ctx := context.Background()

	issued, err := store.Create(ctx, "race", MethodClientCredentials, nil, nil)
	require.NoError(t, err)
	token, _, err := store.IssueAccessToken(ctx, issued.Client.ClientID, issued.Secret)
	require.NoError(t, err)
	_, err = store.Authenticate(ctx, token.Token)
	require.NoError(t, err)

	_, err = store.Rotate(ctx, issued.Client.ID)
	require.NoError(t, err)
	// Re-insert the old token as the late-committing issue would have.
	_, err = pool.Exec(ctx, `
		INSERT INTO elitea_auth.scim_access_tokens (token_hash, client_id, client_secret_hash, expires_at)
		VALUES ($1, $2, $3, now() + interval '1 hour')`,
		HashSecret(token.Token), issued.Client.ID, HashSecret(issued.Secret))
	require.NoError(t, err)
	_, err = store.Authenticate(ctx, token.Token)
	require.ErrorIs(t, err, ErrRejected, "a token bound to the old secret must not outlive the rotation")
}

func TestLiveTokensPerClientAreCapped(t *testing.T) {
	pool := newClientPool(t)
	store := NewStore(pool, 0)
	ctx := context.Background()

	issued, err := store.Create(ctx, "chatty", MethodClientCredentials, nil, nil)
	require.NoError(t, err)
	var newest AccessToken
	for i := 0; i < maxLiveTokensPerClient+5; i++ {
		newest, _, err = store.IssueAccessToken(ctx, issued.Client.ClientID, issued.Secret)
		require.NoError(t, err)
	}
	var live int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM elitea_auth.scim_access_tokens WHERE client_id = $1`, issued.Client.ID).Scan(&live))
	require.Equal(t, maxLiveTokensPerClient, live)
	_, err = store.Authenticate(ctx, newest.Token)
	require.NoError(t, err, "the newest token must survive the cap")
}

func TestClientExpiryIsValidatedAndEnforced(t *testing.T) {
	pool := newClientPool(t)
	store := NewStore(pool, 0)
	ctx := context.Background()

	past := time.Now().Add(-time.Minute)
	_, err := store.Create(ctx, "past", MethodBearer, &past, nil)
	require.ErrorIs(t, err, ErrInvalidExpiry)
	far := time.Now().Add(MaxClientLifetime + time.Hour)
	_, err = store.Create(ctx, "far", MethodBearer, &far, nil)
	require.ErrorIs(t, err, ErrInvalidExpiry)

	soon := time.Now().Add(24 * time.Hour)
	issued, err := store.Create(ctx, "soon", MethodBearer, &soon, nil)
	require.NoError(t, err)
	require.NotNil(t, issued.Client.ExpiresAt)
	_, err = store.Authenticate(ctx, issued.Secret)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `UPDATE elitea_auth.scim_clients SET expires_at = now() - interval '1 second' WHERE id = $1`, issued.Client.ID)
	require.NoError(t, err)
	_, err = store.Authenticate(ctx, issued.Secret)
	require.ErrorIs(t, err, ErrRejected, "an expired client must stop authenticating")
}

func newClientPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return dbtest.New(t).Pool
}
