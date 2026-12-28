package auth

// The first administrator of a FRESH install, made through single sign-on.
//
// Form (username/password) sign-in is off by default (ELITEA_FORM_LOGIN_ENABLED),
// so on a new deployment the ONLY way to obtain an administrator is an OIDC or
// SAML login named by `initial_global_admins` / ELITEA_INITIAL_GLOBAL_ADMINS.
// A fixture that hand-builds the handful of tables the grants write is exactly
// the kind that let a write to a legacy-only table (auth_core__user_group) roll
// back every first login on a real fresh install while the suite stayed green.
// These tests build the schema the way a fresh install does (cmd/elitea-migrate
// on an empty database, then the conversion) and assert the administration role
// and the actor PAT ROWS.

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/identity"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

func TestAFreshInstallMakesItsFirstAdministratorThroughOIDCFromTheEnvironment(t *testing.T) {
	pool := newFreshInstallFirstLoginPool(t)
	// The SSO-only shape: no authentication document, so the list comes from
	// the environment (cmd/elitea-main singleSignOnFirstLoginPolicy).
	t.Setenv("ELITEA_INITIAL_GLOBAL_ADMINS", "email:founder@corp.com")
	handler := (&OIDCHandler{pool: pool}).WithFirstLoginPolicy(
		FirstLoginPolicy{InitialGlobalAdmins: InitialGlobalAdminsFromEnv()})

	userID := signInWithVerifiedOIDC(t, handler, "founder-sub", "founder@corp.com", true)

	require.Equal(t, []string{identity.InitialAdministrationRole},
		administrationRoles(t, pool, userID),
		"a fresh install's first OIDC login named by ELITEA_INITIAL_GLOBAL_ADMINS got no administration role")
	// A sign-in stores no credential (issue 2961).
	require.Empty(t, ownedTokens(t, pool, userID), "the first sign-in stored a token")

	// Somebody else signing in afterwards is an ordinary user.
	otherID := signInWithVerifiedOIDC(t, handler, "someone-sub", "someone@corp.com", true)
	require.Empty(t, administrationRoles(t, pool, otherID))
}

func TestAFreshInstallMakesItsFirstAdministratorThroughSAML(t *testing.T) {
	pool := newFreshInstallFirstLoginPool(t)
	handler := (&SAMLHandler{pool: pool}).WithFirstLoginPolicy(
		FirstLoginPolicy{InitialGlobalAdmins: []string{SAMLProviderRefPrefix + "founder-nameid"}})

	userID := signInWithSAML(t, handler, "founder-nameid", "founder@corp.com")

	require.Equal(t, []string{identity.InitialAdministrationRole},
		administrationRoles(t, pool, userID),
		"a fresh install's first SAML login named by initial_global_admins got no administration role")
	require.Empty(t, ownedTokens(t, pool, userID), "the first sign-in stored a token")
}

// newFreshInstallFirstLoginPool is a private converted (GUID) database: a copy of
// the template that dbtest builds the way a first install is built, with the
// two calls cmd/elitea-migrate makes (Bootstrap and ApplyShared) and the
// conversion that follows them.
func newFreshInstallFirstLoginPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return dbtest.New(t).Pool
}
