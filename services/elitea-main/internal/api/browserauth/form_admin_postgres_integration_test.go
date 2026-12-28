package browserauth

// A Form sign-in by an administrator beside single sign-on (ADR-0059 R2.15,
// issue 2529), over real HTTP, the production Form session store and the
// migrated tables: in a mixed deployment the sign-in of a holder of an
// administration role writes one admin.elevation event with the action
// local_admin_signin, in the transaction that creates the session; a
// Form-only deployment, and a person with no administration role, write
// none.
// CI-only: skipped without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess/formsignin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// setSignInPlanes sets the sign-in planes for one test and restores them.
func setSignInPlanes(t *testing.T, planes adminaccess.SignInPlanes) {
	t.Helper()
	previous := adminaccess.CurrentSignInPlanes()
	adminaccess.SetSignInPlanes(planes)
	t.Cleanup(func() { adminaccess.SetSignInPlanes(previous) })
}

// formAdminLogin composes the Form plane over the production session store
// with the sign-in record the Form graph wires.
func formAdminLogin(t *testing.T, db sealedDB, initialGlobalAdmins []string) (*Handler, *authsession.PostgresStore) {
	t.Helper()
	sessions, err := authsession.NewPostgresStore(db.pool, authsession.Config{
		TTL: 24 * time.Hour, PreLoginTTL: 5 * time.Minute,
		OnSignIn: formsignin.Recorder(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return newFormLoginHandlerWith(t, db.pool, initialGlobalAdmins, sessions), sessions
}

// localSignIns counts the local_admin_signin events about userID.
func localSignIns(t *testing.T, db sealedDB, userID objectids.UserID) int {
	t.Helper()
	return db.count(t, `
SELECT count(*) FROM elitea_runtime.security_audit_outbox
WHERE event_type = $1
  AND event -> 'data' -> 'elevation' ->> 'action' = $2
  AND (event -> 'data' -> 'elevation' ->> 'user_id')::uuid = $3`,
		string(securityaudit.TypeAdminElevation), string(securityaudit.ElevationLocalAdminSignin), userID)
}

func enableStoredIdentityProvider(t *testing.T, db sealedDB) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `
INSERT INTO elitea_auth.identity_providers (provider_key, kind, display_name, enabled)
VALUES ('corporate', 'oidc', 'Corporate', true)`); err != nil {
		t.Fatal(err)
	}
}

// Mixed, the reachable state: Main booted Form-only (the single sign-on
// plane not mounted) and an identity provider is enabled in the database.
// Each Form sign-in of an administrator writes one event, naming the session
// it created.
func TestAFormSignInOfAnAdministratorBesideSingleSignOnIsRecorded(t *testing.T) {
	db := newSealedDB(t)
	setSignInPlanes(t, adminaccess.SignInPlanes{FormSignIn: true})
	enableStoredIdentityProvider(t, db)
	handler, sessions := formAdminLogin(t, db, []string{"admin"})

	userID := completeFormLogin(t, handler, sessions, "admin", "highly-sensitive-password")
	if n := localSignIns(t, db, userID); n != 1 {
		t.Fatalf("local_admin_signin events after one sign-in = %d, want 1", n)
	}
	// The event names the session the sign-in created, by its reference.
	var ref, want string
	if err := db.pool.QueryRow(context.Background(), `
SELECT COALESCE(event -> 'data' ->> 'authentication_ref', '')
FROM elitea_runtime.security_audit_outbox WHERE event -> 'data' -> 'elevation' ->> 'action' = $1`,
		string(securityaudit.ElevationLocalAdminSignin)).Scan(&ref); err != nil {
		t.Fatal(err)
	}
	if err := db.pool.QueryRow(context.Background(), `
SELECT 'browser_session:' || ref FROM elitea_auth.form_sessions WHERE (convert_from(record, 'UTF8')::jsonb ->> 'user_id')::uuid = $1`,
		userID).Scan(&want); err != nil {
		t.Fatal(err)
	}
	if ref != want {
		t.Fatalf("the event names %q, want the session %q", ref, want)
	}
	// Every sign-in keeps its event; the once-a-day rule is the signal's.
	completeFormLogin(t, handler, sessions, "admin", "highly-sensitive-password")
	if n := localSignIns(t, db, userID); n != 2 {
		t.Fatalf("local_admin_signin events after two sign-ins = %d, want 2", n)
	}
}

// OIDC configured from the environment is an enabled identity provider too.
func TestAFormSignInBesideOIDCFromTheEnvironmentIsRecorded(t *testing.T) {
	db := newSealedDB(t)
	setSignInPlanes(t, adminaccess.SignInPlanes{SingleSignOnFromEnvironment: true, FormSignIn: true})
	handler, sessions := formAdminLogin(t, db, []string{"admin"})

	userID := completeFormLogin(t, handler, sessions, "admin", "highly-sensitive-password")
	if n := localSignIns(t, db, userID); n != 1 {
		t.Fatalf("local_admin_signin events = %d, want 1", n)
	}
}

// Form-only: no identity provider anywhere. Form is the sign-in plane and
// nothing is recorded.
func TestAFormSignInOfAnAdministratorInAFormOnlyDeploymentIsNotRecorded(t *testing.T) {
	db := newSealedDB(t)
	setSignInPlanes(t, adminaccess.SignInPlanes{FormSignIn: true})
	handler, sessions := formAdminLogin(t, db, []string{"admin"})

	userID := completeFormLogin(t, handler, sessions, "admin", "highly-sensitive-password")
	if roles := administrationRoleNames(t, context.Background(), db.pool, userID); len(roles) == 0 {
		t.Fatal("the fixture did not make the person an administrator")
	}
	if n := localSignIns(t, db, userID); n != 0 {
		t.Fatalf("local_admin_signin events in a Form-only deployment = %d, want 0", n)
	}
}

// A person with no administration role is no local administrator door.
func TestAFormSignInWithoutAnAdministrationRoleIsNotRecorded(t *testing.T) {
	db := newSealedDB(t)
	setSignInPlanes(t, adminaccess.SignInPlanes{SingleSignOnFromEnvironment: true, FormSignIn: true})
	enableStoredIdentityProvider(t, db)
	handler, sessions := formAdminLogin(t, db, []string{"somebody-else"})

	userID := completeFormLogin(t, handler, sessions, "admin", "highly-sensitive-password")
	if roles := administrationRoleNames(t, context.Background(), db.pool, userID); len(roles) != 0 {
		t.Fatalf("the person holds %v, want no administration role", roles)
	}
	if n := localSignIns(t, db, userID); n != 0 {
		t.Fatalf("local_admin_signin events = %d, want 0", n)
	}
}

// A database without the identity provider table: the probe answers "no
// provider" and the sign-in transaction is not aborted.
func TestAFormSignInWithoutTheIdentityProviderTableSucceeds(t *testing.T) {
	db := newSealedDB(t)
	setSignInPlanes(t, adminaccess.SignInPlanes{FormSignIn: true})
	if _, err := db.pool.Exec(context.Background(), `DROP TABLE elitea_auth.identity_providers CASCADE`); err != nil {
		t.Fatal(err)
	}
	handler, sessions := formAdminLogin(t, db, []string{"admin"})

	userID := completeFormLogin(t, handler, sessions, "admin", "highly-sensitive-password")
	if n := localSignIns(t, db, userID); n != 0 {
		t.Fatalf("local_admin_signin events without the table = %d, want 0", n)
	}
}
