package api

// The refusals at the authorization endpoint for the administration resource
// (ADR-0064 verification, "Refusals"; story M0.8, issue 3816, V12 and V8),
// through the composed router over a real database: the browser session store,
// the permission resolver, the registry of clients and the production
// admission. Each refusal asserts the answer, that no authorization code and no
// session came of it, and has a counterpart that succeeds with the right
// client and person, so a broken setup cannot read as a refusal.

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

type authorizeRig struct {
	*adminMCPFixture
	sessions *browsersession.Manager
	verifier string
}

func newAuthorizeRig(t *testing.T) *authorizeRig {
	t.Helper()
	rig := &authorizeRig{verifier: "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"}
	rig.adminMCPFixture = newAdminMCPFixture(t, func(cfg *RouterConfig) {
		store, err := browsersession.NewPostgresStore(cfg.Pool)
		if err != nil {
			t.Fatal(err)
		}
		if rig.sessions, err = browsersession.NewManager(store, browsersession.Policy{
			IdleTimeout: 8 * time.Hour, AbsoluteLifetime: 24 * time.Hour}); err != nil {
			t.Fatal(err)
		}
		cfg.Auth = AuthDeps{SessionStore: rig.sessions}
		native := nativeauth.DefaultConfig()
		native.Resources = nativeauth.NewResources(adminMCPOrigin)
		native.Admission = nativeauth.ResourceAdmissionFunc(adminmcp.AdmitResource)
		cfg.NativeStore = nativeauth.NewStore(cfg.Pool, native)
	})
	return rig
}

func (r *authorizeRig) administrator(person objectids.UserID) {
	r.exec(`INSERT INTO public.auth_core__user_role (user_id, role_id)
		SELECT $1, id FROM public.auth_core__role WHERE mode = 'administration' AND name = 'admin'`, person)
}

func (r *authorizeRig) signIn(person objectids.UserID, email string) *http.Cookie {
	r.t.Helper()
	value, err := r.sessions.Create(r.t.Context(), browsersession.NewSession{UserID: person, Email: email,
		Provider: browsersession.ProviderOIDC, AuthenticatedAt: time.Now(), AuthenticationProven: true})
	if err != nil {
		r.t.Fatal(err)
	}
	return &http.Cookie{Name: "elitea_session", Value: value}
}

func (r *authorizeRig) request(method, target string, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r.t.Helper()
	request := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
	if form != nil {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Origin", adminMCPOrigin)
	}
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	r.router.ServeHTTP(recorder, request)
	return recorder
}

func (r *authorizeRig) authorize(client, redirect, resource string) *httptest.ResponseRecorder {
	sum := sha256.Sum256([]byte(r.verifier))
	query := url.Values{"response_type": {"code"}, "client_id": {client}, "redirect_uri": {redirect}, "state": {"s"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"}}
	if resource != "" {
		query.Set("resource", resource)
	}
	return r.request(http.MethodGet, "/api/v2/auth/native/authorize?"+query.Encode(), nil)
}

// issued counts what a sign-in leaves: codes and sessions.
func (r *authorizeRig) issued() (codes, sessions int) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.t.Context(), `SELECT count(*) FROM elitea_auth.native_authorizations WHERE code_hash IS NOT NULL`).Scan(&codes); err != nil {
		r.t.Fatal(err)
	}
	if err := r.pool.QueryRow(r.t.Context(), `SELECT count(*) FROM elitea_auth.native_sessions`).Scan(&sessions); err != nil {
		r.t.Fatal(err)
	}
	return codes, sessions
}

const authorizeRedirect = adminMCPHostedOrigin + "/oauth/callback"

func TestTheAuthorizationEndpointRefusesTheWrongClientsForTheAdminResource(t *testing.T) {
	r := newAuthorizeRig(t)
	r.client("test.agent.off", "mcp", false, authorizeRedirect)
	r.client(adminMCPAppClientID+".app", "app", true, "dev.elitea.app:/oauth/callback")

	for _, tc := range []struct {
		name, client, redirect string
	}{
		{"an unregistered client", "test.agent.nobody", authorizeRedirect},
		{"a disabled client", "test.agent.off", authorizeRedirect},
		{"an app client", adminMCPAppClientID + ".app", "dev.elitea.app:/oauth/callback"},
		{"a registered client at an address it did not register", adminMCPClientID, adminMCPHostedOrigin + "/other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r.t = t
			response := r.authorize(tc.client, tc.redirect, adminMCPResource)
			location := response.Header().Get("Location")
			if strings.HasPrefix(location, "/api/v2/auth/native/authorize/continue") || response.Result().Cookies() != nil && len(response.Result().Cookies()) > 0 {
				t.Fatalf("authorize went on to the sign-in: %d %s", response.Code, location)
			}
			// An app asks for what it must not and is sent back to its own
			// address with the error; every other case is a page of the server
			// that sends nobody anywhere.
			switch tc.client {
			case adminMCPAppClientID + ".app":
				if response.Code != http.StatusFound || !strings.HasPrefix(location, tc.redirect+"?") ||
					!strings.Contains(location, "error=invalid_target") || strings.Contains(location, "code=") {
					t.Fatalf("an app asks for the admin resource: %d %s", response.Code, location)
				}
			default:
				if response.Code != http.StatusBadRequest || location != "" {
					t.Fatalf("%d %s %s, want 400 and no redirect", response.Code, location, response.Body.String())
				}
			}
			if codes, sessions := r.issued(); codes != 0 || sessions != 0 {
				t.Fatalf("the refusal left %d codes and %d sessions", codes, sessions)
			}
		})
	}

	t.Run("the control: the registered client is sent on to the sign-in", func(t *testing.T) {
		r.t = t
		response := r.authorize(adminMCPClientID, authorizeRedirect, adminMCPResource)
		if response.Code != http.StatusFound || !strings.HasPrefix(response.Header().Get("Location"), "/api/v2/auth/native/authorize/continue?request=") {
			t.Fatalf("authorize = %d %s %s", response.Code, response.Header().Get("Location"), response.Body.String())
		}
	})
}

func TestTheReservedBreakGlassAccountIsRefusedAtAuthorizeAndAnAdministratorIsNot(t *testing.T) {
	r := newAuthorizeRig(t)
	reserved := r.user(adminaccess.ReservedBreakGlassEmail)
	r.administrator(reserved)
	r.administrator(r.person)
	scope := adminaccess.AgentScopeName(adminaccess.AreaPeopleAccess, adminaccess.ScopeRead)

	// continue walks the sign-in to its consent page as one person and answers
	// the page and the decision.
	continueAs := func(person objectids.UserID, email string) (page, decision *httptest.ResponseRecorder) {
		start := r.authorize(adminMCPClientID, authorizeRedirect, adminMCPResource)
		next := start.Header().Get("Location")
		if start.Code != http.StatusFound || len(start.Result().Cookies()) != 1 {
			t.Fatalf("authorize = %d %s %s", start.Code, next, start.Body.String())
		}
		binder, session := start.Result().Cookies()[0], r.signIn(person, email)
		page = r.request(http.MethodGet, next, nil, binder, session)
		handle, _ := url.Parse(next)
		decision = r.request(http.MethodPost, "/api/v2/auth/native/authorize/decision", url.Values{
			"request": {handle.Query().Get("request")}, "uid": {strconv.FormatInt(person, 10)}, "decision": {"allow"},
			"device_name": {"Agent"}, "scope": {scope}}, binder, session)
		return page, decision
	}

	t.Run("the reserved account", func(t *testing.T) {
		r.t = t
		r.signals.take()
		page, decision := continueAs(reserved, adminaccess.ReservedBreakGlassEmail)
		if page.Code != http.StatusForbidden || !strings.Contains(page.Body.String(), "admin_mcp.reserved_account") {
			t.Fatalf("the consent page = %d %s", page.Code, page.Body.String())
		}
		if strings.Contains(decision.Header().Get("Location"), "code=") || decision.Code < http.StatusBadRequest && decision.Code != http.StatusFound {
			t.Fatalf("the decision = %d %s", decision.Code, decision.Header().Get("Location"))
		}
		if codes, sessions := r.issued(); codes != 0 || sessions != 0 {
			t.Fatalf("the refusal left %d codes and %d sessions", codes, sessions)
		}
	})

	t.Run("the control: an administrator is shown the page and gets a code", func(t *testing.T) {
		r.t = t
		page, decision := continueAs(r.person, "agent-admin@autotest.local")
		if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `value="`+scope+`"`) {
			t.Fatalf("the consent page = %d %s", page.Code, page.Body.String())
		}
		if back, _ := url.Parse(decision.Header().Get("Location")); decision.Code != http.StatusFound || back.Query().Get("code") == "" {
			t.Fatalf("the decision = %d %s", decision.Code, decision.Header().Get("Location"))
		}
	})
}

// V12: a personal access token of any administration access is not an agent of
// a person. The same token opens an ordinary route, so the refusal is the
// endpoint's and not a broken token.
func TestNoPersonalAccessTokenOpensTheAdminEndpoint(t *testing.T) {
	f := newCodingRig(t, true)
	for _, access := range []string{"none", "scoped", "inherit"} {
		t.Run(access, func(t *testing.T) {
			f.t = t
			token, _ := f.pat("pat-"+access, access)
			f.audit.take()
			f.signals.take()
			for header, apply := range map[string]func(*http.Request){"Authorization": bearer(token), "X-API-Key": apiKey(token)} {
				response := f.send(apply, probe{method: http.MethodPost, path: adminMCPPath, body: adminMCPInitialize})
				want := "admin_mcp.token_not_accepted"
				if header == "X-API-Key" {
					want = "admin_mcp.credential_required"
				}
				if response.Code != http.StatusUnauthorized || refusalCode(t, response) != want {
					t.Fatalf("%s: %d %s, want 401 %s", header, response.Code, response.Body.String(), want)
				}
			}
			if rows := f.audit.take(); len(rows) != 0 {
				t.Fatalf("a refusal before any person is known wrote audit rows: %+v", rows)
			}
			control := f.send(bearer(token), probe{method: http.MethodGet, path: "/api/v2/auth/native/devices"})
			if control.Code != http.StatusOK {
				t.Fatalf("the control: the same token on an ordinary route = %d %s", control.Code, control.Body.String())
			}
		})
	}
}
