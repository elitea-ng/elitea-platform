package identityrepo

// CI-only: skipped without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// FormLoginOf and PersonCanSignIn read a person and write nothing.
func TestFormLoginOfAndPersonCanSignInReadOnlyAUsablePerson(t *testing.T) {
	pool := dbtest.New(t).Pool
	ctx := context.Background()
	add := func(email string, suspended bool, refs ...string) objectids.UserID {
		var id objectids.UserID
		require.NoError(t, pool.QueryRow(ctx,
			`INSERT INTO public.auth_core__user (email, name, suspended) VALUES ($1, $1, $2) RETURNING id`,
			email, suspended).Scan(&id))
		for _, ref := range refs {
			_, err := pool.Exec(ctx, `INSERT INTO public.auth_core__user_provider (user_id, provider_ref) VALUES ($1, $2)`, id, ref)
			require.NoError(t, err)
		}
		return id
	}
	alice := add("alice@example.test", false, "alice", "oidc:subject-of-alice")
	suspended := add("gone@example.test", true, "gone")
	reserved := add(adminaccess.ReservedBreakGlassEmail, false, "reserved")
	federated := add("fed@example.test", false, "oidc:subject")
	two := add("two@example.test", false, "two-a", "two-b")

	login, err := FormLoginOf(ctx, pool, alice)
	require.NoError(t, err)
	require.Equal(t, "alice", login, "the federated link is not a login")
	for _, id := range []objectids.UserID{suspended, reserved, federated, two, objectids.UserIDFromTestNumber(999)} {
		_, err := FormLoginOf(ctx, pool, id)
		require.ErrorIs(t, err, ErrNoLinkedAccount, id.String())
	}

	for id, want := range map[objectids.UserID]bool{
		alice: true, federated: true, two: true, suspended: false, reserved: false, objectids.UserIDFromTestNumber(999): false,
	} {
		got, err := PersonCanSignIn(ctx, pool, id)
		require.NoError(t, err)
		require.Equal(t, want, got, id.String())
	}
	var links int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM public.auth_core__user_provider`).Scan(&links))
	require.Equal(t, 7, links, "nothing was created or linked")
}
