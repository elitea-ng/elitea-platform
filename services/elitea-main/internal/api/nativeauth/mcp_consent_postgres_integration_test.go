package nativeauth_test

// The sign-in and the consent of an `mcp` client (ADR-0064 decision 4, story
// M0.3, issue 3812), with the real routes, the real store and the real consent
// policy of the administration endpoint. The permissions of the person are
// given, because the resolver has its own tests.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	nativeapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

const agentDocument = "https://agent.example.test/client.json"

type givenPermissions struct{ held *[]string }

func (g givenPermissions) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{Permissions: slices.Clone(*g.held)}, nil
}

type consentSignals struct{ got []accesssignal.Refusal }

func (c *consentSignals) AccessRefused(r accesssignal.Refusal) { c.got = append(c.got, r) }

func (c *consentSignals) take() []accesssignal.Refusal {
	got := c.got
	c.got = nil
	return got
}

// roundTrip is the client's host.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type consentFixture struct {
	*stack
	person      auth.User
	held        []string
	admission   error
	formRefused bool
	signals     *consentSignals
	// document is what the client's host answers; dials counts its requests.
	document string
	dials    int
}

// tokenPermission is a permission of the area that a scope can admit.
func tokenPermission(area adminaccess.Area) string {
	return adminaccess.AgentScopeMembers(adminaccess.AgentScopeName(area, adminaccess.ScopeRead))[0]
}

func newConsentFixture(t *testing.T) *consentFixture {
	t.Helper()
	return newConsentFixtureFor(t, func(*domain.Client) {})
}

// newConsentFixtureFor is the fixture whose agent client `change` has edited.
func newConsentFixtureFor(t *testing.T, change func(*domain.Client)) *consentFixture {
	t.Helper()
	f := &consentFixture{signals: &consentSignals{},
		held: []string{tokenPermission(adminaccess.AreaPeopleAccess), tokenPermission(adminaccess.AreaSecurity)}}
	client := agentClient()
	client.MetadataDocumentURL = agentDocument
	change(&client)
	f.stack = newStack(t, withFileClients(fileClient(), client),
		func(cfg *nativeapi.Config, store *domain.Config, _ *stackSetup) {
			store.Resources = domain.NewResources(testOrigin)
			store.Admission = domain.ResourceAdmissionFunc(func(context.Context, domain.Querier, domain.Resource, domain.ResourcePerson) error {
				return f.admission
			})
			cfg.Consent = adminmcp.Consent{Permissions: givenPermissions{&f.held}}
			cfg.FormApprovalRefused = func(context.Context) (bool, error) { return f.formRefused, nil }
			cfg.MetadataDocuments = domain.NewMetadataDocuments(roundTrip(func(r *http.Request) (*http.Response, error) {
				f.dials++
				recorder := httptest.NewRecorder()
				recorder.Header().Set("Content-Type", "application/json")
				_, _ = recorder.WriteString(f.document)
				return recorder.Result(), nil
			}))
			cfg.Authenticate = func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					next.ServeHTTP(w, r.WithContext(auth.ContextWithAuthenticatedUser(r.Context(), f.person, auth.AuthenticationSourceSession)))
				})
			}
		})
	f.document = fmt.Sprintf(`{"client_id":%q,"redirect_uris":[%q]}`, agentDocument, agentRedirect)
	id := strconvFormat(f.seedUser("consent@autotest.local"))
	f.person = auth.User{ID: id, UserID: id, Email: "consent@autotest.local", AuthType: "session",
		CredentialKind: auth.CredentialKindSession, BrowserSessionRef: 1, BrowserSessionProvider: browsersession.ProviderOIDC,
		BrowserSessionAuthenticatedAt: time.Now().Add(-time.Minute), BrowserSessionAuthenticationProven: true}
	return f
}

func (f *consentFixture) signal(r *http.Request) {
	*r = *r.WithContext(accesssignal.WithSink(r.Context(), f.signals))
}

// authorizeAgent starts a sign-in as an MCP client does: no device, no platform.
func (f *consentFixture) authorizeAgent(overrides map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	values := map[string]string{"client_id": agentClientID, "redirect_uri": agentRedirect, "resource": agentResource,
		"device_name": "", "platform": "", "client_version": ""}
	for name, value := range overrides {
		values[name] = value
	}
	return f.do(http.MethodGet, authorizeQuery(values), nil, f.signal,
		withHeader("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)"))
}

type openConsent struct {
	page    *httptest.ResponseRecorder
	binder  *http.Cookie
	request string
	uid     string
}

func (f *consentFixture) open(overrides map[string]string) openConsent {
	f.t.Helper()
	start := f.authorizeAgent(overrides)
	if start.Code != http.StatusFound || !strings.HasPrefix(start.Header().Get("Location"), nativeapi.ContinuePath) {
		f.t.Fatalf("authorize = %d %s %s", start.Code, start.Header().Get("Location"), start.Body.String())
	}
	c := openConsent{binder: binderFrom(f.t, start)}
	c.page = f.do(http.MethodGet, start.Header().Get("Location"), nil, withCookies(c.binder), f.signal)
	location, _ := url.Parse(start.Header().Get("Location"))
	c.request, c.uid = location.Query().Get("request"), f.person.UserID
	return c
}

func (f *consentFixture) answer(c openConsent, decision, name string, scopes ...string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.do(http.MethodPost, nativeapi.DecisionPath, url.Values{
		"request": {c.request}, "uid": {c.uid}, "decision": {decision}, "device_name": {name}, "scope": scopes,
	}, withCookies(c.binder), withHeader("Origin", testOrigin), f.signal)
}

func redirectValues(t *testing.T, response *httptest.ResponseRecorder, redirect string) url.Values {
	t.Helper()
	location := response.Header().Get("Location")
	if response.Code != http.StatusFound || !strings.HasPrefix(location, redirect+"?") {
		t.Fatalf("no redirect to the client: %d %q %s", response.Code, location, response.Body.String())
	}
	parsed, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Query()
}

func TestAnAgentClientSignsInThroughTheConsentPage(t *testing.T) {
	f := newConsentFixture(t)
	read := adminaccess.AgentScopeName(adminaccess.AreaSecurity, adminaccess.ScopeRead)
	c := f.open(map[string]string{"scope": read})
	body := c.page.Body.String()
	if c.page.Code != http.StatusOK || !strings.Contains(body, `value="Agent on macOS"`) || !strings.Contains(body, agentResource) {
		t.Fatalf("consent page = %d %s", c.page.Code, body)
	}
	if csp := c.page.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' https://agent.example.test;") {
		t.Fatalf("the policy does not admit the client's origin: %s", csp)
	}
	allowed := redirectValues(t, f.answer(c, "allow", "My laptop", read), agentRedirect)
	if allowed.Get("iss") != testOrigin || allowed.Get("state") != "state-123" || allowed.Get("code") == "" {
		t.Fatalf("the answer to the client = %v", allowed)
	}
	status, grant := f.agentExchange(allowed.Get("code"))
	if status != http.StatusOK || grant.Scope != read {
		t.Fatalf("exchange = %d %+v", status, grant)
	}
	var name, resource string
	var scopes []string
	if err := f.pool.QueryRow(t.Context(), `SELECT device_name, resource, scopes FROM elitea_auth.native_sessions WHERE id = $1::uuid`,
		grant.DeviceID).Scan(&name, &resource, &scopes); err != nil {
		t.Fatal(err)
	}
	if name != "My laptop" || resource != agentResource || !slices.Equal(scopes, []string{read}) {
		t.Fatalf("the session is %q for %q with %v", name, resource, scopes)
	}
	signals := f.signals.take()
	if len(signals) != 1 || signals[0].Kind != accesssignal.KindAgentAdminClientAuthorized || signals[0].Reason != "read" ||
		signals[0].EntityID != agentClientID || strconvFormat(signals[0].UserGUID) != f.person.UserID || !slices.Equal(signals[0].Scopes, scopes) {
		t.Fatalf("signals = %+v", signals)
	}
	if !slices.Contains(f.audit.actions(), "Native sign-in approved: "+agentClientID+" on My laptop") {
		t.Fatalf("audit = %v", f.audit.actions())
	}

	denied := redirectValues(t, f.answer(f.open(nil), "deny", ""), agentRedirect)
	if denied.Get("error") != "access_denied" || denied.Get("iss") != testOrigin || denied.Has("code") {
		t.Fatalf("a cancelled sign-in = %v", denied)
	}
	if len(f.signals.take()) != 0 {
		t.Fatal("a cancelled sign-in raised a signal")
	}
}

// The authorization endpoint stores the canonical form of the resource, so a
// client that writes it with a trailing slash or another case of the host
// signs in for the same resource and exchanges its code with either spelling.
func TestTheAuthorizationEndpointStoresTheCanonicalResource(t *testing.T) {
	f := newConsentFixture(t)
	read := adminaccess.AgentScopeName(adminaccess.AreaPeopleAccess, adminaccess.ScopeRead)
	for _, spelling := range []string{agentResource + "/", "HTTPS://ELITEA.example.test/mcp/console", "https://elitea.example.test:443/mcp/console/"} {
		c := f.open(map[string]string{"resource": spelling})
		if c.page.Code != http.StatusOK || !strings.Contains(c.page.Body.String(), agentResource) {
			t.Fatalf("%q: the page = %d %s", spelling, c.page.Code, c.page.Body.String())
		}
		allowed := redirectValues(t, f.answer(c, "allow", "My laptop", read), agentRedirect)
		status, grant := f.agentToken(map[string]string{"grant_type": "authorization_code", "code": allowed.Get("code"), "resource": spelling})
		if status != http.StatusOK {
			t.Fatalf("%q = %d %+v", spelling, status, grant)
		}
		if got := f.sessionRow(grant.DeviceID).resource; got != agentResource {
			t.Errorf("%q: the session stores %q, want %q", spelling, got, agentResource)
		}
	}
}

func TestAnAgentAuthorizationRequestIsRefused(t *testing.T) {
	f := newConsentFixture(t)
	for name, c := range map[string]struct {
		change map[string]string
		error  string
	}{
		"no resource":                 {map[string]string{"resource": ""}, "invalid_target"},
		"a project that is no number": {map[string]string{"resource": testOrigin + "/app/one/mcp"}, "invalid_target"},
		"a project of zero":           {map[string]string{"resource": testOrigin + "/app/0/mcp"}, "invalid_target"},
		"the address of before":       {map[string]string{"resource": testOrigin + "/mcp/admin"}, "invalid_target"}, // Until 9.x
		"an endpoint of none":         {map[string]string{"resource": testOrigin + "/api/v2"}, "invalid_target"},
		"a dot segment":               {map[string]string{"resource": testOrigin + "/llm/../mcp/admin"}, "invalid_target"},
		"an encoded slash":            {map[string]string{"resource": testOrigin + "/mcp%2Fconsole"}, "invalid_target"},
		"a query":                     {map[string]string{"resource": agentResource + "?x=1"}, "invalid_target"},
		"another deployment":          {map[string]string{"resource": "https://other.example.test/mcp/console"}, "invalid_target"},
		"a longer resource":           {map[string]string{"resource": agentResource + "/more"}, "invalid_target"},
		"no challenge":                {map[string]string{"code_challenge": ""}, "invalid_request"},
		"a plain challenge":           {map[string]string{"code_challenge_method": "plain"}, "invalid_request"},
		"no challenge method":         {map[string]string{"code_challenge_method": ""}, "invalid_request"},
		"an unknown scope":            {map[string]string{"scope": "admin:everything:write"}, "invalid_scope"},
		"a permission as scope":       {map[string]string{"scope": "admin.auth.users.super_admin"}, "invalid_scope"},
		"an unknown platform":         {map[string]string{"platform": "amiga"}, "invalid_request"},
		"an implicit grant":           {map[string]string{"response_type": "token"}, "unsupported_response_type"},
		"a name that is refused":      {map[string]string{"device_name": strings.Repeat("x", 65)}, "invalid_request"},
	} {
		t.Run(name, func(t *testing.T) {
			got := redirectValues(t, f.authorizeAgent(c.change), agentRedirect)
			if got.Get("error") != c.error || got.Get("iss") != testOrigin || got.Get("state") != "state-123" || got.Has("code") {
				t.Fatalf("redirect = %v, want %s", got, c.error)
			}
		})
	}
	for _, redirect := range []string{agentRedirect + "/", agentRedirect + "/more", "https://agent.example.test:8443/oauth/callback",
		"http://agent.example.test/oauth/callback", "https://other.example.test/oauth/callback", "http://localhost/callback"} {
		if got := f.authorizeAgent(map[string]string{"redirect_uri": redirect}); got.Code != http.StatusBadRequest || got.Header().Get("Location") != "" {
			t.Errorf("redirect %q = %d %s", redirect, got.Code, got.Header().Get("Location"))
		}
	}
}

func TestAnAppCannotAskForAProtectedResource(t *testing.T) {
	f := newConsentFixture(t)
	for want, change := range map[string]map[string]string{
		"invalid_target": {"resource": agentResource},
		"invalid_scope":  {"scope": "openid " + agentScopeHeld()},
	} {
		if got := redirectValues(t, f.do(http.MethodGet, authorizeQuery(change), nil), testRedirect); got.Get("error") != want || got.Get("iss") != testOrigin {
			t.Errorf("%v = %v", change, got)
		}
	}
	// An empty `resource` is one too: refused, not ignored.
	if got := redirectValues(t, f.do(http.MethodGet, authorizeQuery(nil)+"&resource=", nil), testRedirect); got.Get("error") != "invalid_target" {
		t.Errorf("an empty resource = %v", got)
	}
	// Its other scopes stay ignored, and it still names its device.
	if got := f.do(http.MethodGet, authorizeQuery(map[string]string{"scope": "openid offline_access"}), nil); !strings.HasPrefix(got.Header().Get("Location"), nativeapi.ContinuePath) {
		t.Errorf("an ordinary scope = %d %s", got.Code, got.Header().Get("Location"))
	}
	if got := redirectValues(t, f.do(http.MethodGet, authorizeQuery(map[string]string{"device_name": ""}), nil), testRedirect); got.Get("error") != "invalid_request" {
		t.Errorf("an app without a device name = %v", got)
	}
}

func TestAClientIDThatIsAnAddressIsAnAliasOfOneRegisteredClient(t *testing.T) {
	f := newConsentFixture(t)
	refused := func(name string, change map[string]string, dials int) {
		t.Helper()
		f.dials = 0
		got := f.authorizeAgent(change)
		if got.Code != http.StatusBadRequest || got.Header().Get("Location") != "" || f.dials != dials {
			t.Errorf("%s = %d %q with %d requests, want 400 and %d", name, got.Code, got.Header().Get("Location"), f.dials, dials)
		}
	}
	for _, address := range []string{"https://evil.example.test/client.json", agentDocument + "/", agentDocument + "?a=b",
		"https://AGENT.example.test/client.json", "http://agent.example.test/client.json", "https://169.254.169.254/latest/meta-data"} {
		refused(address, map[string]string{"client_id": address}, 0)
	}
	refused("a return address outside the registration", map[string]string{
		"client_id": agentDocument, "redirect_uri": "https://agent.example.test/other"}, 0)

	allowed := redirectValues(t, f.answer(f.open(map[string]string{"client_id": agentDocument}), "allow", "Agent", agentScopeHeld()), agentRedirect)
	status, grant := f.agentToken(map[string]string{"grant_type": "authorization_code", "code": allowed.Get("code"), "client_id": agentDocument})
	if status != http.StatusOK || f.dials != 1 {
		t.Fatalf("exchange = %d %+v with %d requests", status, grant, f.dials)
	}
	if status, _ := f.agentToken(map[string]string{"grant_type": "refresh_token", "refresh_token": grant.RefreshToken, "client_id": agentDocument}); status != http.StatusOK {
		t.Fatalf("refresh = %d", status)
	}
	if status, body := f.agentToken(map[string]string{"grant_type": "refresh_token", "refresh_token": grant.RefreshToken,
		"client_id": "https://evil.example.test/client.json"}); status < 400 || body.Error == "" || body.AccessToken != "" {
		t.Fatalf("a refresh with an unknown address = %d %+v", status, body)
	}

	for name, document := range map[string]string{
		"another client_id":     fmt.Sprintf(`{"client_id":"https://agent.example.test/other.json","redirect_uris":[%q]}`, agentRedirect),
		"another return list":   fmt.Sprintf(`{"client_id":%q,"redirect_uris":["https://agent.example.test/other"]}`, agentDocument),
		"no return list":        fmt.Sprintf(`{"client_id":%q}`, agentDocument),
		"not a document at all": `<html>`,
	} {
		g := newConsentFixture(t)
		g.document = document
		got := g.authorizeAgent(map[string]string{"client_id": agentDocument})
		if got.Code != http.StatusBadRequest || !strings.Contains(got.Body.String(), "native_auth.metadata_document_refused") {
			t.Errorf("%s = %d %s", name, got.Code, got.Body.String())
		}
	}
}

func agentScopeHeld() string {
	return adminaccess.AgentScopeName(adminaccess.AreaSecurity, adminaccess.ScopeRead)
}

// The rules hold when the page is shown and when it is answered: each case
// changes the person after the page was open, too.
func TestWhoMayNotApproveAnAgentClient(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*consentFixture)
		code   string
		signal string
	}{
		"a sealed session": {func(f *consentFixture) { f.person.CredentialKind = auth.CredentialKindSealed },
			"native_auth.browser_session_refused", "browser_session_refused"},
		"a session of no kind": {func(f *consentFixture) { f.person.CredentialKind = auth.CredentialKindNone },
			"native_auth.browser_session_refused", "browser_session_refused"},
		"an elevated person": {func(f *consentFixture) { f.admission = domain.ErrElevationActive },
			"admin_mcp.elevation_active", "elevation_active"},
		"the reserved account": {func(f *consentFixture) { f.admission = domain.ErrReservedAccount },
			"admin_mcp.reserved_account", "reserved_account"},
		"a form session while it is refused": {func(f *consentFixture) {
			f.person.CredentialKind, f.formRefused = auth.CredentialKindForm, true
		}, "native_auth.form_session_refused", "form_session_refused"},
		"a switched-off endpoint": {func(f *consentFixture) { f.admission = domain.ErrResourceDisabled },
			"native_auth.resource_disabled", ""},
		"a sign-in 16 minutes ago": {func(f *consentFixture) {
			f.person.BrowserSessionAuthenticatedAt = time.Now().Add(-16 * time.Minute)
		}, "native_auth.recent_sign_in_required", ""},
		"a sign-in without proof": {func(f *consentFixture) { f.person.BrowserSessionAuthenticationProven = false },
			"native_auth.recent_sign_in_required", ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newConsentFixture(t)
			before := f.open(nil)
			if before.page.Code != http.StatusOK {
				t.Fatalf("the page = %d", before.page.Code)
			}
			c.change(f)
			shown := f.open(nil)
			answered := f.answer(before, "allow", "Agent", agentScopeHeld())
			for step, response := range map[string]*httptest.ResponseRecorder{"shown": shown.page, "answered": answered} {
				if response.Code != http.StatusForbidden || response.Header().Get("Location") != "" ||
					!strings.Contains(response.Body.String(), c.code) || strings.Contains(response.Body.String(), "native-consent-allow") {
					t.Errorf("%s: %d %q %s", step, response.Code, response.Header().Get("Location"), response.Body.String())
				}
			}
			signals := f.signals.take()
			if c.signal == "" && len(signals) != 0 {
				t.Errorf("signals = %+v", signals)
			}
			if c.signal != "" {
				if len(signals) != 2 || signals[0].Kind != accesssignal.KindAgentAdminRefused || signals[0].Reason != c.signal || signals[1].Reason != c.signal {
					t.Errorf("signals = %+v", signals)
				}
				if !slices.Contains(f.audit.actions(), "Administration MCP sign-in refused: "+c.signal) {
					t.Errorf("audit = %v", f.audit.actions())
				}
			}
			var approved int
			if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM elitea_auth.native_authorizations WHERE code_hash IS NOT NULL`).Scan(&approved); err != nil || approved != 0 {
				t.Errorf("codes = %d, %v", approved, err)
			}
		})
	}
}

func TestAnOldSignInIsSentToItsOwnPlane(t *testing.T) {
	f := newConsentFixture(t)
	f.person.BrowserSessionAuthenticatedAt = time.Now().Add(-time.Hour)
	for provider, link := range map[string]string{
		browsersession.ProviderOIDC: "/auth/oidc/login?max_age=900&amp;target_to=",
		browsersession.ProviderSAML: "/auth/saml/login?max_age=900&amp;target_to=",
		browsersession.ProviderForm: "/auth/form/reauthenticate?target_to=",
	} {
		f.person.BrowserSessionProvider = provider
		if body := f.open(nil).page.Body.String(); !strings.Contains(body, `href="`+link+url.QueryEscape(nativeapi.ContinuePath+"?request=")) {
			t.Errorf("%s: no way back in %s", provider, body)
		}
	}
}

func TestAnAppStillSignsInWithAnOldSession(t *testing.T) {
	f := newConsentFixture(t)
	f.person.BrowserSessionAuthenticatedAt = time.Now().Add(-24 * time.Hour)
	f.admission = domain.ErrElevationActive
	if status := approve(t, f.stack); status != http.StatusFound {
		t.Fatalf("an app approval = %d", status)
	}
}

func TestAnAnswerCanGrantOnlyWhatThePersonHolds(t *testing.T) {
	f := newConsentFixture(t)
	for _, scope := range []string{
		adminaccess.AgentScopeName(adminaccess.AreaPlatform, adminaccess.ScopeRead),
		adminaccess.AgentScopeName(adminaccess.AreaPlatform, adminaccess.ScopeWrite),
		"admin.auth.users.super_admin", "runtime.plugins", "",
	} {
		got := f.answer(f.open(nil), "allow", "Agent", agentScopeHeld(), scope)
		if got.Code != http.StatusForbidden || !strings.Contains(got.Body.String(), "native_auth.scope_refused") {
			t.Errorf("scope %q = %d %s", scope, got.Code, got.Body.String())
		}
		if signals := f.signals.take(); len(signals) != 1 || signals[0].Reason != "scope_not_held" {
			t.Errorf("scope %q raised %+v", scope, signals)
		}
	}
	// A permission lost while the page was open.
	open := f.open(nil)
	f.held = []string{tokenPermission(adminaccess.AreaPeopleAccess)}
	if got := f.answer(open, "allow", "Agent", agentScopeHeld()); got.Code != http.StatusForbidden {
		t.Errorf("a lost permission = %d", got.Code)
	}
	f.held = nil
	if page := f.open(nil).page; page.Code != http.StatusOK || strings.Contains(page.Body.String(), "native-consent-allow") ||
		!strings.Contains(page.Body.String(), "native-consent-nothing") {
		t.Errorf("a person with no area = %d %s", page.Code, page.Body.String())
	}
}

func TestAnAnswerToCorrectKeepsTheRequestOpen(t *testing.T) {
	f := newConsentFixture(t)
	open := f.open(nil)
	write := adminaccess.AgentScopeName(adminaccess.AreaSecurity, adminaccess.ScopeWrite)
	for name, answer := range map[string]*httptest.ResponseRecorder{
		"no permission":  f.answer(open, "allow", "Agent"),
		"no name":        f.answer(open, "allow", "  ", write),
		"a control code": f.answer(open, "allow", "a\x07b", write),
		"a long name":    f.answer(open, "allow", strings.Repeat("x", 65), write),
	} {
		if answer.Code != http.StatusUnprocessableEntity || !strings.Contains(answer.Body.String(), "native-consent-notice") {
			t.Errorf("%s = %d", name, answer.Code)
		}
	}
	corrected := f.answer(open, "allow", "", write)
	if !strings.Contains(corrected.Body.String(), `value="`+write+`" checked`) || strings.Contains(corrected.Body.String(), `value="`+agentScopeHeld()+`" checked`) {
		t.Fatalf("the page lost the choice: %s", corrected.Body.String())
	}
	if got := redirectValues(t, f.answer(open, "allow", "Agent", write, adminaccess.AgentScopePersonalData), agentRedirect); got.Get("code") == "" {
		t.Fatalf("the corrected answer = %v", got)
	}
	if signals := f.signals.take(); len(signals) != 1 || signals[0].Reason != "personal_data" {
		t.Fatalf("signals = %+v", signals)
	}
	if again := f.answer(open, "allow", "Agent", write); again.Code != http.StatusBadRequest {
		t.Fatalf("a second answer = %d", again.Code)
	}
	if len(f.signals.take()) != 0 {
		t.Fatal("a second answer raised a signal")
	}
}

func TestAnAgentClientThatEndsWhileThePageIsOpen(t *testing.T) {
	f := newConsentFixture(t)
	open := f.open(nil)
	disabled := agentClient()
	disabled.Enabled = false
	if _, err := f.store.UpsertClient(t.Context(), disabled, objectids.UserIDFromTestNumber(0)); err != nil {
		t.Fatal(err)
	}
	f.registry.Invalidate()
	if got := f.answer(open, "allow", "Agent", agentScopeHeld()); got.Code != http.StatusBadRequest || got.Header().Get("Location") != "" {
		t.Fatalf("a disabled client = %d", got.Code)
	}
}

func TestDecideResourceNeedsAnAudience(t *testing.T) {
	f := newConsentFixture(t)
	handle, _, err := f.store.CreateAuthorization(t.Context(), domain.AuthorizationRequest{ClientID: testClientID,
		RedirectURI: testRedirect, CodeChallenge: testChallenge, State: "s", DeviceName: "Phone", Platform: "ios"})
	if err != nil {
		t.Fatal(err)
	}
	app, err := f.store.AuthorizationByHandle(t.Context(), handle)
	if err != nil {
		t.Fatal(err)
	}
	userID, _ := f.person.OwningUserID()
	if _, err := f.store.DecideResource(t.Context(), app.ID, domain.Consent{UserID: userID, Allow: true, Scopes: []string{agentScope}, DeviceName: "x"}); !errors.Is(err, domain.ErrNotPending) {
		t.Fatalf("an app request took scopes: %v", err)
	}
	if _, err := f.store.DecideResource(t.Context(), app.ID, domain.Consent{UserID: userID, Allow: true, DeviceName: "x"}); !errors.Is(err, domain.ErrInvalidTarget) {
		t.Fatalf("an approval without scopes: %v", err)
	}
}
