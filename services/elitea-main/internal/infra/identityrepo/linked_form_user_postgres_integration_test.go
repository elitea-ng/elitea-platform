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

// LinkedFormUser reads the account of a Form login and writes nothing.
func TestLinkedFormUserReadsOnlyAnExistingUsableLink(t *testing.T) {
	pool := dbtest.New(t).Pool
	ctx := context.Background()
	add := func(email, ref string, suspended bool) objectids.UserID {
		var id objectids.UserID
		require.NoError(t, pool.QueryRow(ctx,
			`INSERT INTO public.auth_core__user (email, name, suspended) VALUES ($1, $1, $2) RETURNING id`,
			email, suspended).Scan(&id))
		_, err := pool.Exec(ctx, `INSERT INTO public.auth_core__user_provider (user_id, provider_ref) VALUES ($1, $2)`, id, ref)
		require.NoError(t, err)
		return id
	}
	alice := add("alice@example.test", "alice", false)
	add("gone@example.test", "gone", true)
	add(adminaccess.ReservedBreakGlassEmail, "reserved", false)
	add("fed@example.test", "oidc:subject", false)

	got, err := LinkedFormUser(ctx, pool, "alice")
	require.NoError(t, err)
	require.Equal(t, alice, got)
	for _, login := range []string{"gone", "reserved", "oidc:subject", "nobody", ""} {
		_, err := LinkedFormUser(ctx, pool, login)
		require.ErrorIs(t, err, ErrNoLinkedAccount, login)
	}
	// Nothing was created or linked by the lookups.
	var links int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM public.auth_core__user_provider WHERE provider_ref IN ('alice','gone','reserved','oidc:subject','nobody','')`).Scan(&links))
	require.Equal(t, 4, links)
}
