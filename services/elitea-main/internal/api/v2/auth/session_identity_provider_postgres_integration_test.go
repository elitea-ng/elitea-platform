package auth

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
)

// ADR-0058 E10.3 (issue 2475), through the real OIDC callback: a sign-in
// through a stored identity provider records that provider's key on the
// session, and the session's audit row names it; a sign-in through the
// environment provider records none.
func TestAnOIDCSignInNamesItsIdentityProviderOnTheSessionAuditRow(t *testing.T) {
	pool := newSignInProvisioningPool(t)
	ctx := context.Background()
	manager := postgresSessionManager(t, pool)

	stored := newFakeIdentityProvider(t)
	source := &switchableProviderSource{}
	source.point(stored)
	code, _, issued := stored.signInWithTarget(storedProviderHandler(t, pool, source).WithSessionManager(manager),
		"stored-sub", "stored@corp.example", "/")
	require.Equal(t, http.StatusFound, code)
	require.True(t, issued)

	environment := newFakeIdentityProvider(t)
	code, _, issued = environment.signInWithTarget(environment.handler(t, pool).WithSessionManager(manager),
		"env-sub", "env@corp.example", "/")
	require.Equal(t, http.StatusFound, code)
	require.True(t, issued)

	lifecycle, err := browsersession.NewLifecycle(pool, nil)
	require.NoError(t, err)
	_, err = lifecycle.Pass(ctx)
	require.NoError(t, err)

	names := map[string]string{}
	rows, err := pool.Query(ctx, `
SELECT u.email, e.entity_name
FROM centry.audit_events AS e JOIN public.auth_core__user AS u ON u.id = e.user_guid
WHERE e.event_type = 'session' AND e.action = 'session.start'`)
	require.NoError(t, err)
	for rows.Next() {
		var email, name string
		require.NoError(t, rows.Scan(&email, &name))
		names[email] = name
	}
	rows.Close()
	require.NoError(t, rows.Err())
	require.Equal(t, map[string]string{
		"stored@corp.example": "provider=oidc idp=corporate",
		"env@corp.example":    "provider=oidc",
	}, names)
}

func postgresSessionManager(t *testing.T, pool *pgxpool.Pool) *browsersession.Manager {
	t.Helper()
	store, err := browsersession.NewPostgresStore(pool)
	require.NoError(t, err)
	manager, err := browsersession.NewManager(store, browsersession.Policy{
		IdleTimeout: time.Hour, AbsoluteLifetime: 24 * time.Hour,
	})
	require.NoError(t, err)
	return manager
}
