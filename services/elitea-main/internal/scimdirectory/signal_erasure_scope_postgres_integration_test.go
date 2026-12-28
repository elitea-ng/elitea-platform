package scimdirectory

// SCIM DELETE /Users/{id} and PATCH active:false DEACTIVATE an account;
// they are not erasure (ADR-0058 E0.7d1, issue 2334): the person's security
// signal mapping row is left untouched. Only the admin bulk delete erases
// (internal/api/v2/admin, internal/securitysignal erasure tests).

import (
	"context"
	"io/fs"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

func TestSCIMDeactivationLeavesTheSignalMappingUntouched(t *testing.T) {
	pool := newDirectoryPool(t)
	store := NewStore(pool)
	ctx := context.Background()
	body, err := fs.ReadFile(platformmigrations.Files, "shared/0295_security_signal_subjects.sql")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, string(body))
	require.NoError(t, err)

	require.NoError(t, dbtest.RetypeIdentityColumns(ctx, pool))

	const surrogate = "0b6a1f3e-58c2-4d71-9e4a-2f7c3d8b1a60"
	user, err := store.Create(ctx, User{UserName: "mapped@corp.com", Active: true, ActiveStated: true})
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO elitea_runtime.security_signal_subjects (user_id, surrogate) VALUES ($1, $2)`,
		user.ID, surrogate)
	require.NoError(t, err)

	_, err = store.SetActive(ctx, user.ID, false)
	require.NoError(t, err)
	require.NoError(t, store.Deactivate(ctx, user.ID))

	var got string
	var pending bool
	require.NoError(t, pool.QueryRow(ctx, `
SELECT surrogate::text, erasure_pending FROM elitea_runtime.security_signal_subjects WHERE user_id = $1`, user.ID).
		Scan(&got, &pending))
	require.Equal(t, surrogate, got, "a SCIM deactivation changed the signal mapping")
	require.False(t, pending, "a SCIM deactivation marked the mapping erasure-pending")
}
