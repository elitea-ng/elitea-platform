package api

// break_glass.refuse_form_admin through the production router and the real
// resolver (ADR-0059 R2.15, issue 2529). With the key on and single sign-on
// serving (the plane mounted at boot and a provider configured), the Form
// session of an `admin` resolves the empty administration set and gets 403
// on an administration route, while a single sign-on session of the same
// person gets 200. In each other combination of "mounted" and "configured",
// and with the key off, the Form session keeps its administration set.
//
// Skipped without ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

const formAdminRoute = "/api/v2/admin/auth_users/administration"

type formAdminDeployment struct {
	pool   *pgxpool.Pool
	router http.Handler
	person auth.User
}

// newFormAdminDeployment seeds an `admin` (user 3 of the journey pool) and
// composes the router with the Form cookie reader and the signed console
// session, both of that person.
func newFormAdminDeployment(t *testing.T) formAdminDeployment {
	t.Helper()
	pool := newBrowserSessionJourneyPool(t)
	if _, err := pool.Exec(context.Background(), `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT '00000000-0000-0000-0000-000000000003', id FROM public.auth_core__role WHERE name = $1 AND mode = $2`,
		adminaccess.RoleAdmin, adminaccess.ModeAdministration); err != nil {
		t.Fatalf("make the person an admin: %v", err)
	}
	person := auth.User{ID: "00000000-0000-0000-0000-000000000003", UserID: "00000000-0000-0000-0000-000000000003", Email: "admin@centry.user", AuthType: "session"}
	router := NewRouter(RouterConfig{
		Pool:               pool,
		SessionSecret:      consoleTestSessionSecret,
		PrincipalValidator: testPrincipalValidator{},
		Auth:               AuthDeps{SessionStore: consoleTestSessions, FormSessions: roleUseFormSessions{user: person}},
	})
	// The single sign-on plane mounted at boot, no OIDC from the environment:
	// the database decides whether a provider is configured.
	previous := adminaccess.CurrentSignInPlanes()
	adminaccess.SetSignInPlanes(adminaccess.SignInPlanes{FormSignIn: true, SingleSignOnMounted: true})
	t.Cleanup(func() { adminaccess.SetSignInPlanes(previous) })
	return formAdminDeployment{pool: pool, router: router, person: person}
}

func (d formAdminDeployment) exec(t *testing.T, statement string) {
	t.Helper()
	if _, err := d.pool.Exec(context.Background(), statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func (d formAdminDeployment) refuseFormAdmin(t *testing.T, on bool) {
	t.Helper()
	value := "false"
	if on {
		value = "true"
	}
	d.exec(t, `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('break_glass', 'refuse_form_admin', '`+value+`'::jsonb, now() AT TIME ZONE 'UTC')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`)
}

func (d formAdminDeployment) enableIdentityProvider(t *testing.T) {
	t.Helper()
	d.exec(t, `
INSERT INTO elitea_auth.identity_providers (provider_key, kind, display_name, enabled)
VALUES ('corporate', 'oidc', 'Corporate', true)`)
}

func (d formAdminDeployment) formStatus(t *testing.T) int {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, formAdminRoute, nil)
	request.AddCookie(&http.Cookie{Name: "elitea_form_test", Value: "1"})
	recorder := httptest.NewRecorder()
	d.router.ServeHTTP(recorder, request)
	return recorder.Code
}

func (d formAdminDeployment) singleSignOnStatus(t *testing.T) int {
	t.Helper()
	recorder := httptest.NewRecorder()
	asConsoleSession(d.router, d.person).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, formAdminRoute, nil))
	return recorder.Code
}

func TestRefuseFormAdminBesideSingleSignOn(t *testing.T) {
	d := newFormAdminDeployment(t)
	d.enableIdentityProvider(t)

	// The key is off by default: the Form session keeps working.
	if status := d.formStatus(t); status != http.StatusOK {
		t.Fatalf("key off: the Form session of an admin = %d, want 200", status)
	}

	d.refuseFormAdmin(t, true)
	if status := d.formStatus(t); status != http.StatusForbidden {
		t.Fatalf("key on beside single sign-on: the Form session of an admin = %d, want 403", status)
	}
	if status := d.singleSignOnStatus(t); status != http.StatusOK {
		t.Fatalf("key on: the single sign-on session of the same person = %d, want 200", status)
	}

	// The key is read per request: off again, the Form session is back.
	d.refuseFormAdmin(t, false)
	if status := d.formStatus(t); status != http.StatusOK {
		t.Fatalf("key off again: the Form session of an admin = %d, want 200", status)
	}
}

// Mounted, not configured: the plane is mounted but no provider is enabled.
func TestRefuseFormAdminLeavesAFormOnlyDeploymentAlone(t *testing.T) {
	d := newFormAdminDeployment(t)
	d.refuseFormAdmin(t, true)
	if status := d.formStatus(t); status != http.StatusOK {
		t.Fatalf("key on, no identity provider: the Form session of an admin = %d, want 200", status)
	}
	// A disabled provider row is no enabled provider.
	d.exec(t, `
INSERT INTO elitea_auth.identity_providers (provider_key, kind, display_name, enabled)
VALUES ('draft', 'oidc', 'Draft', false)`)
	if status := d.formStatus(t); status != http.StatusOK {
		t.Fatalf("key on, a disabled provider only: the Form session of an admin = %d, want 200", status)
	}
}

// Not mounted, configured: Main booted Form-only and a provider was enabled
// in the console later. Form is still the only plane that signs people in
// until a restart, so the key does not refuse it. Not mounted, not
// configured: a Form-only deployment.
func TestRefuseFormAdminLeavesAFormOnlyBootAlone(t *testing.T) {
	d := newFormAdminDeployment(t)
	adminaccess.SetSignInPlanes(adminaccess.SignInPlanes{FormSignIn: true})
	d.refuseFormAdmin(t, true)
	if status := d.formStatus(t); status != http.StatusOK {
		t.Fatalf("key on, Form-only boot, no provider: the Form session of an admin = %d, want 200", status)
	}
	d.enableIdentityProvider(t)
	if status := d.formStatus(t); status != http.StatusOK {
		t.Fatalf("key on, Form-only boot, a provider enabled later: the Form session of an admin = %d, want 200", status)
	}
}

// OIDC from the environment is a configured identity provider.
func TestRefuseFormAdminBesideOIDCFromTheEnvironment(t *testing.T) {
	d := newFormAdminDeployment(t)
	d.refuseFormAdmin(t, true)
	adminaccess.SetSignInPlanes(adminaccess.SignInPlanes{SingleSignOnFromEnvironment: true, SingleSignOnMounted: true, FormSignIn: true})
	if status := d.formStatus(t); status != http.StatusForbidden {
		t.Fatalf("key on beside OIDC from the environment: the Form session of an admin = %d, want 403", status)
	}
}
