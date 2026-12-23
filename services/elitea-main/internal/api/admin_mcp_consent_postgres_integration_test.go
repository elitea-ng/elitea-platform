package api

// One sign-in of an administration MCP client through the composed router
// (ADR-0064 M0.3, issue 3812): the browser session store, the permission
// resolver, the admission, the consent, the token endpoint and the MCP endpoint
// are the production ones. The rules one by one are in
// internal/api/nativeauth/mcp_consent_postgres_integration_test.go.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

func TestAnAdministratorApprovesAnAgentClient(t *testing.T) {
	var sessions *browsersession.Manager
	f := newAdminMCPFixture(t, func(cfg *RouterConfig) {
		store, err := browsersession.NewPostgresStore(cfg.Pool)
		if err != nil {
			t.Fatal(err)
		}
		if sessions, err = browsersession.NewManager(store, browsersession.Policy{
			IdleTimeout: 8 * time.Hour, AbsoluteLifetime: 24 * time.Hour}); err != nil {
			t.Fatal(err)
		}
		cfg.Auth = AuthDeps{SessionStore: sessions}
		// As cmd/elitea-main composes the store.
		native := nativeauth.DefaultConfig()
		native.Resources = nativeauth.NewResources(adminMCPOrigin)
		native.Admission = nativeauth.ResourceAdmissionFunc(adminmcp.AdmitResource)
		cfg.NativeStore = nativeauth.NewStore(cfg.Pool, native)
	})
	f.exec(`INSERT INTO public.auth_core__user_role (user_id, role_id)
		SELECT $1, id FROM public.auth_core__role WHERE mode = 'administration' AND name = 'admin'`, f.person)
	signedIn := func(age time.Duration) string {
		t.Helper()
		value, err := sessions.Create(t.Context(), browsersession.NewSession{UserID: f.person, Email: "agent-admin@autotest.local",
			Provider: browsersession.ProviderOIDC, AuthenticatedAt: time.Now().Add(-age), AuthenticationProven: true})
		if err != nil {
			t.Fatal(err)
		}
		return value
	}

	const verifier = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	const redirect = adminMCPHostedOrigin + "/oauth/callback"
	sum := sha256.Sum256([]byte(verifier))
	request := func(method, target string, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		if form != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", adminMCPOrigin)
		}
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, r)
		return w
	}
	start := request(http.MethodGet, "/api/v2/auth/native/authorize?"+url.Values{
		"response_type": {"code"}, "client_id": {adminMCPClientID}, "redirect_uri": {redirect}, "state": {"s"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"resource": {adminMCPResource}}.Encode(), nil)
	next := start.Header().Get("Location")
	if start.Code != http.StatusFound || !strings.HasPrefix(next, "/api/v2/auth/native/authorize/continue?request=") || len(start.Result().Cookies()) != 1 {
		t.Fatalf("authorize = %d %s %s", start.Code, next, start.Body.String())
	}
	binder := start.Result().Cookies()[0]

	old := &http.Cookie{Name: "elitea_session", Value: signedIn(time.Hour)}
	if page := request(http.MethodGet, next, nil, binder, old); page.Code != http.StatusForbidden ||
		!strings.Contains(page.Body.String(), "native_auth.recent_sign_in_required") {
		t.Fatalf("an old sign-in = %d %s", page.Code, page.Body.String())
	}
	session := &http.Cookie{Name: "elitea_session", Value: signedIn(0)}
	page := request(http.MethodGet, next, nil, binder, session)
	scope := adminaccess.AgentScopeName(adminaccess.AreaPeopleAccess, adminaccess.ScopeRead)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `value="`+scope+`" checked`) {
		t.Fatalf("consent = %d %s", page.Code, page.Body.String())
	}
	handle, _ := url.Parse(next)
	allowed := request(http.MethodPost, "/api/v2/auth/native/authorize/decision", url.Values{
		"request": {handle.Query().Get("request")}, "uid": {strconv.FormatInt(f.person, 10)}, "decision": {"allow"},
		"device_name": {"Agent"}, "scope": {scope}}, binder, session)
	back, _ := url.Parse(allowed.Header().Get("Location"))
	if allowed.Code != http.StatusFound || !strings.HasPrefix(back.String(), redirect+"?") || back.Query().Get("code") == "" {
		t.Fatalf("decision = %d %s %s", allowed.Code, back, allowed.Body.String())
	}
	exchanged := request(http.MethodPost, "/api/v2/auth/native/token", url.Values{"grant_type": {"authorization_code"},
		"code": {back.Query().Get("code")}, "client_id": {adminMCPClientID}, "redirect_uri": {redirect},
		"code_verifier": {verifier}, "resource": {adminMCPResource}})
	var grant struct {
		AccessToken string `json:"access_token"`
		Scope       string `json:"scope"`
	}
	if err := json.Unmarshal(exchanged.Body.Bytes(), &grant); err != nil || exchanged.Code != http.StatusOK || grant.Scope != scope {
		t.Fatalf("exchange = %d %s", exchanged.Code, exchanged.Body.String())
	}
	if response := f.do(adminMCPRequest{token: grant.AccessToken}); response.Code != http.StatusOK {
		t.Fatalf("the endpoint = %d %s", response.Code, response.Body.String())
	}
	if response := f.do(adminMCPRequest{method: http.MethodGet, path: "/api/v2/auth/native/devices", token: grant.AccessToken}); response.Code != http.StatusForbidden {
		t.Fatalf("the application API = %d", response.Code)
	}
}
