package nativeauth_test

// The `mcp` client kind at the token endpoint (ADR-0064 decision 4, story M0.2,
// issue 3811). There is no consent page for it yet, so each test stores and
// approves the authorization through the store, and everything after that is
// the real endpoint.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	nativeapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

const (
	agentClientID = "test.agent.client"
	agentRedirect = "https://agent.example.test/oauth/callback"
	agentResource = testOrigin + domain.AdminMCPPath
	agentScope    = "admin:access:read"
)

func agentClient() domain.Client {
	return domain.Client{
		ClientID: agentClientID, DisplayName: "Agent", Enabled: true, Source: domain.SourceFile,
		Kind: domain.KindMCP, RedirectURIs: []string{agentRedirect, "http://127.0.0.1/callback"},
	}
}

// agentStack is the stack with one app, one agent client and the resource
// admission `admit` (nil admits everybody).
func agentStack(t *testing.T, admit *error) *stack {
	return newStack(t, withFileClients(fileClient(), agentClient()),
		func(_ *nativeapi.Config, cfg *domain.Config, _ *stackSetup) {
			cfg.Resources = domain.NewResources(testOrigin)
			// As the composition root admits: the administration endpoint and no
			// other resource of the table (the project MCP server and the model
			// endpoint have no admission until they have a resource server).
			cfg.Admission = domain.ResourceAdmissionFunc(func(_ context.Context, _ domain.Querier, resource domain.Resource, _ domain.ResourcePerson) error {
				if admit != nil {
					return *admit
				}
				if resource.Kind != domain.ResourceAdminMCP {
					return domain.ErrResourceDisabled
				}
				return nil
			})
		})
}

// approve stores an approved authorization of a client and returns its code.
func (s *stack) approve(userID int64, clientID, redirect, resource string, scopes ...string) string {
	s.t.Helper()
	ctx := context.Background()
	handle, _, err := s.store.CreateAuthorizationBounded(ctx, domain.AuthorizationRequest{
		ClientID: clientID, RedirectURI: redirect, CodeChallenge: testChallenge, State: "state-123",
		DeviceName: "Agent on macOS", Platform: "macos", Resource: resource, Scopes: scopes,
	}, 1000)
	if err != nil {
		s.t.Fatalf("store the authorization: %v", err)
	}
	authorization, err := s.store.AuthorizationByHandle(ctx, handle)
	if err != nil {
		s.t.Fatalf("read the authorization: %v", err)
	}
	if authorization.Resource != resource || !slices.Equal(authorization.Scopes, scopes) {
		s.t.Fatalf("the authorization holds %q %v", authorization.Resource, authorization.Scopes)
	}
	if resource == modelResource {
		// The sign-in for the model endpoint is made for a project: the
		// person's own, as the consent page offers it first.
		decision, err := s.store.DecideResource(ctx, authorization.ID, domain.Consent{
			UserID: userID, Allow: true, Scopes: scopes, DeviceName: "Agent on macOS", DefaultProjectID: s.modelProject(userID),
		})
		if err != nil {
			s.t.Fatalf("approve: %v", err)
		}
		return decision.Code
	}
	decision, err := s.store.Decide(ctx, authorization.ID, true, userID)
	if err != nil {
		s.t.Fatalf("approve: %v", err)
	}
	return decision.Code
}

type agentTokens struct {
	tokenResponse
	Scope        string          `json:"scope"`
	Code         string          `json:"code"`
	RefreshIn    int64           `json:"refresh_token_expires_in"`
	ClientPolicy json.RawMessage `json:"client_policy"`
}

// agentToken posts a token request of the agent client. A value of "-" leaves
// the parameter out.
func (s *stack) agentToken(overrides map[string]string) (int, agentTokens) {
	s.t.Helper()
	form := url.Values{"client_id": {agentClientID}, "resource": {agentResource}}
	for name, value := range overrides {
		if value == "-" {
			form.Del(name)
			continue
		}
		form.Set(name, value)
	}
	if form.Get("grant_type") == "authorization_code" {
		form.Set("code_verifier", testVerifier)
		if !form.Has("redirect_uri") {
			form.Set("redirect_uri", agentRedirect)
		}
	}
	recorder, _ := s.token(form)
	var body agentTokens
	_ = json.Unmarshal(recorder.Body.Bytes(), &body)
	return recorder.Code, body
}

func (s *stack) agentExchange(code string) (int, agentTokens) {
	return s.agentToken(map[string]string{"grant_type": "authorization_code", "code": code})
}

func (s *stack) agentRefresh(token string) (int, agentTokens) {
	return s.agentToken(map[string]string{"grant_type": "refresh_token", "refresh_token": token})
}

func (s *stack) agentValidator() *domain.ResourceValidator {
	resource, _ := domain.NewResources(testOrigin).ByPath(domain.AdminMCPPath)
	validator := domain.NewResourceValidator(s.pool, s.registry, resource)
	validator.SetClock(s.clock)
	return validator
}

func TestAgentClientLifetimes(t *testing.T) {
	s := agentStack(t, nil)
	userID := s.seedUser("agent@autotest.local")
	status, grant := s.agentExchange(s.approve(userID, agentClientID, agentRedirect, agentResource, agentScope))
	if status != http.StatusOK || grant.ExpiresIn != 600 || grant.RefreshIn != 8*3600 || grant.Scope != agentScope {
		t.Fatalf("exchange = %d %+v, want 10 minutes, 8 hours and the scope", status, grant)
	}
	if grant.ClientPolicy != nil {
		t.Fatal("the answer carries the policy of the apps")
	}
	validator := s.agentValidator()
	user, err := validator.Authenticate(t.Context(), grant.AccessToken)
	if err != nil || user.CredentialKind != auth.CredentialKindMCP || user.UserID != strconvFormat(userID) ||
		user.NativeClientID != agentClientID || !slices.Equal(user.CredentialScopes, []string{agentScope}) {
		t.Fatalf("principal = %+v, %v", user, err)
	}
	if response := s.whoami(grant.AccessToken); response.Code != http.StatusForbidden ||
		!strings.Contains(response.Body.String(), "auth.mcp_token_not_accepted") {
		t.Fatalf("the general API answered %d %s", response.Code, response.Body.String())
	}

	s.advance(10*time.Minute - time.Second)
	if _, err := validator.Authenticate(t.Context(), grant.AccessToken); err != nil {
		t.Fatalf("one second before the end: %v", err)
	}
	s.advance(time.Second)
	if _, err := validator.Authenticate(t.Context(), grant.AccessToken); !errors.Is(err, auth.ErrCredentialRejected) || errors.Is(err, auth.ErrDeviceRevoked) {
		t.Fatalf("after 10 minutes: %v, want rejected and not ended", err)
	}

	status, second := s.agentRefresh(grant.RefreshToken)
	if status != http.StatusOK || second.RefreshToken == grant.RefreshToken || second.Scope != agentScope || second.ExpiresIn != 600 {
		t.Fatalf("refresh = %d %+v", status, second)
	}

	// The cap is the session's, whatever was refreshed: 8 hours from the
	// sign-in, and the last access token does not promise more.
	s.advance(8*time.Hour - 10*time.Minute - 5*time.Minute)
	status, last := s.agentRefresh(second.RefreshToken)
	if status != http.StatusOK || last.ExpiresIn != 300 || last.RefreshIn != 300 {
		t.Fatalf("five minutes before the cap = %d %+v", status, last)
	}
	s.advance(5 * time.Minute)
	if _, err := validator.Authenticate(t.Context(), last.AccessToken); !errors.Is(err, auth.ErrDeviceRevoked) {
		t.Fatalf("at the cap: %v, want the session ended", err)
	}
	if status, _ := s.agentRefresh(last.RefreshToken); status != http.StatusUnauthorized {
		t.Fatalf("a refresh at the cap = %d", status)
	}
	if got := reason(s.family(grant.DeviceID)); got != domain.ReasonExpired {
		t.Fatalf("revoke reason = %q", got)
	}
}

func TestAgentCodeIsSingleUseAndShortLived(t *testing.T) {
	s := agentStack(t, nil)
	userID := s.seedUser("agent-code@autotest.local")
	code := s.approve(userID, agentClientID, agentRedirect, agentResource, agentScope)
	_, grant := s.agentExchange(code)
	if status, body := s.agentExchange(code); status != http.StatusBadRequest || body.Error != "invalid_grant" {
		t.Fatalf("a replayed code = %d %+v", status, body)
	}
	if got := reason(s.family(grant.DeviceID)); got != domain.ReasonCodeReplay {
		t.Fatalf("revoke reason = %q", got)
	}
	late := s.approve(userID, agentClientID, agentRedirect, agentResource, agentScope)
	s.advance(61 * time.Second)
	if status, body := s.agentExchange(late); status != http.StatusBadRequest || body.Error != "invalid_grant" {
		t.Fatalf("a late code = %d %+v", status, body)
	}
}

func TestAgentRefreshReuseRevokesWhateverTheResourceSays(t *testing.T) {
	s := agentStack(t, nil)
	userID := s.seedUser("agent-reuse@autotest.local")
	_, grant := s.agentExchange(s.approve(userID, agentClientID, agentRedirect, agentResource, agentScope))
	if status, _ := s.agentRefresh(grant.RefreshToken); status != http.StatusOK {
		t.Fatalf("refresh = %d", status)
	}
	s.advance(domain.DefaultConfig().RedeliveryWindow + time.Second)
	if status, _ := s.agentToken(map[string]string{
		"grant_type": "refresh_token", "refresh_token": grant.RefreshToken, "resource": "-",
	}); status != http.StatusUnauthorized {
		t.Fatalf("reuse = %d", status)
	}
	if got := reason(s.family(grant.DeviceID)); got != domain.ReasonRefreshReuse {
		t.Fatalf("revoke reason = %q", got)
	}
}

func TestTheTokenEndpointHoldsTheResource(t *testing.T) {
	s := agentStack(t, nil)
	userID := s.seedUser("agent-resource@autotest.local")
	wrong := []string{"-", "", testOrigin, testOrigin + "/app/1/mcp", testOrigin + "/llm",
		"https://other.example.test" + domain.AdminMCPPath, agentResource + "/../mcp/admin", agentResource + "/extra"}

	code := s.approve(userID, agentClientID, agentRedirect, agentResource, agentScope)
	for _, resource := range wrong {
		status, body := s.agentToken(map[string]string{"grant_type": "authorization_code", "code": code, "resource": resource})
		if status != http.StatusBadRequest || body.Error != "invalid_target" || body.Code != "native_auth.invalid_target" || body.AccessToken != "" {
			t.Errorf("exchange with resource %q = %d %+v", resource, status, body)
		}
	}
	status, grant := s.agentExchange(code)
	if status != http.StatusOK {
		t.Fatalf("a refused resource consumed the code: %d %+v", status, grant)
	}
	for _, resource := range wrong {
		status, body := s.agentToken(map[string]string{
			"grant_type": "refresh_token", "refresh_token": grant.RefreshToken, "resource": resource})
		if status != http.StatusBadRequest || body.Error != "invalid_target" {
			t.Errorf("refresh with resource %q = %d %+v", resource, status, body)
		}
	}
	if status, _ := s.agentRefresh(grant.RefreshToken); status != http.StatusOK {
		t.Fatalf("a refused resource consumed the refresh token: %d", status)
	}

	// An authorization that names no audience, or one this deployment does
	// not serve, makes no session even when the request repeats it.
	for _, approved := range []string{"", testOrigin + "/llm"} {
		var scopes []string
		if approved != "" {
			scopes = []string{agentScope}
		}
		code := s.approve(userID, agentClientID, agentRedirect, approved, scopes...)
		for _, presented := range []string{approved, agentResource} {
			if status, body := s.agentToken(map[string]string{
				"grant_type": "authorization_code", "code": code, "resource": presented}); status != http.StatusBadRequest || body.Error != "invalid_target" {
				t.Errorf("approved %q, presented %q = %d %+v", approved, presented, status, body)
			}
		}
	}

	// An app sends none, not even an empty one, and is unchanged without.
	appForm := func(resource string) url.Values {
		form := url.Values{"grant_type": {"authorization_code"}, "redirect_uri": {testRedirect},
			"client_id": {testClientID}, "code_verifier": {testVerifier},
			"code": {s.signIn(userID, "agent-resource@autotest.local")}}
		if resource != "-" {
			form.Set("resource", resource)
		}
		return form
	}
	for _, resource := range []string{"", agentResource} {
		if recorder, body := s.token(appForm(resource)); recorder.Code != http.StatusBadRequest || body.Error != "invalid_target" {
			t.Errorf("an app with resource %q = %d %s", resource, recorder.Code, recorder.Body.String())
		}
	}
	recorder, app := s.token(appForm("-"))
	if recorder.Code != http.StatusOK || app.ExpiresIn != 900 || strings.Contains(recorder.Body.String(), `"scope"`) {
		t.Fatalf("an app sign-in = %d %s", recorder.Code, recorder.Body.String())
	}
	if _, err := s.agentValidator().Authenticate(t.Context(), app.AccessToken); !errors.Is(err, domain.ErrWrongAudience) {
		t.Fatalf("an app token at the resource: %v", err)
	}
}

func TestARefusedAdmissionIssuesNothingAndKeepsTheGrant(t *testing.T) {
	var refusal error
	s := agentStack(t, &refusal)
	userID := s.seedUser("agent-admission@autotest.local")
	code := s.approve(userID, agentClientID, agentRedirect, agentResource, agentScope)
	cases := []struct {
		err         error
		status      int
		oauth, code string
	}{
		{domain.ErrResourceDisabled, http.StatusBadRequest, "invalid_target", "native_auth.resource_disabled"},
		{domain.ErrElevationActive, http.StatusForbidden, "access_denied", "admin_mcp.elevation_active"},
		{domain.ErrReservedAccount, http.StatusForbidden, "access_denied", "admin_mcp.reserved_account"},
		{errors.New("the store is down"), http.StatusServiceUnavailable, "temporarily_unavailable", ""},
	}
	check := func(grantType string, post func() (int, agentTokens)) {
		t.Helper()
		for _, c := range cases {
			refusal = c.err
			status, body := post()
			if status != c.status || body.Error != c.oauth || body.Code != c.code || body.AccessToken != "" {
				t.Errorf("%s, %v = %d %+v", grantType, c.err, status, body)
			}
		}
		refusal = nil
	}
	check("exchange", func() (int, agentTokens) { return s.agentExchange(code) })
	status, grant := s.agentExchange(code)
	if status != http.StatusOK {
		t.Fatalf("a refused admission consumed the code: %d %+v", status, grant)
	}
	check("refresh", func() (int, agentTokens) { return s.agentRefresh(grant.RefreshToken) })
	if status, _ := s.agentRefresh(grant.RefreshToken); status != http.StatusOK {
		t.Fatal("a refused admission consumed the refresh token")
	}
	if got := s.audit.actions(); !slices.Contains(got, "Administration MCP sign-in refused: elevation_active") ||
		!slices.Contains(got, "Administration MCP sign-in refused: reserved_account") {
		t.Fatalf("audit actions = %v", got)
	}

	// No admission composed is a refusal.
	bare := newStack(t, withFileClients(agentClient()), func(_ *nativeapi.Config, cfg *domain.Config, _ *stackSetup) {
		cfg.Resources = domain.NewResources(testOrigin)
	})
	bareUser := bare.seedUser("agent-bare@autotest.local")
	if status, body := bare.agentExchange(bare.approve(bareUser, agentClientID, agentRedirect, agentResource, agentScope)); status != http.StatusBadRequest || body.Code != "native_auth.resource_disabled" {
		t.Fatalf("without an admission = %d %+v", status, body)
	}
}

func TestSwitchingTheEndpointOffRevokesItsSessionsOnly(t *testing.T) {
	s := agentStack(t, nil)
	userID := s.seedUser("agent-off@autotest.local")
	_, agent := s.agentExchange(s.approve(userID, agentClientID, agentRedirect, agentResource, agentScope))
	pending := s.approve(userID, agentClientID, agentRedirect, agentResource, agentScope)
	app := s.exchange(s.signIn(userID, "agent-off@autotest.local"))

	// A session of another resource whose path ends the same.
	_, other := s.agentExchange(s.approve(userID, agentClientID, agentRedirect, agentResource, agentScope))
	if _, err := s.pool.Exec(t.Context(), `UPDATE elitea_auth.native_sessions SET resource = $2 WHERE id = $1`,
		other.DeviceID, testOrigin+"/app/1/mcp/admin"); err != nil {
		t.Fatal(err)
	}
	if count, err := s.store.RevokeAudience(t.Context(), domain.AdminMCPPath); err != nil || count != 1 {
		t.Fatalf("revoked %d, %v; want 1", count, err)
	}
	state := s.family(agent.DeviceID)
	if reason(state) != domain.ReasonSettingOff || state.tokenID != nil {
		t.Fatalf("the agent session = %+v (%s)", state, reason(state))
	}
	if _, err := s.agentValidator().Authenticate(t.Context(), agent.AccessToken); !errors.Is(err, auth.ErrDeviceRevoked) {
		t.Fatalf("an access token after the switch: %v", err)
	}
	if status, _ := s.agentRefresh(agent.RefreshToken); status != http.StatusUnauthorized {
		t.Fatalf("a refresh after the switch = %d", status)
	}
	if status, _ := s.agentExchange(pending); status != http.StatusBadRequest {
		t.Fatalf("a code from before the switch = %d", status)
	}
	if response := s.whoami(app.AccessToken); response.Code != http.StatusOK {
		t.Fatalf("the app session was touched: %d", response.Code)
	}
	if state := s.family(other.DeviceID); state.revokedAt != nil {
		t.Fatalf("the session of another resource was revoked (%s)", reason(state))
	}
}

func TestTheKindOfAClientIsFixed(t *testing.T) {
	s := agentStack(t, nil)
	ctx := t.Context()
	agent := agentClient()
	if _, err := s.store.UpsertClient(ctx, agent, 0); err != nil {
		t.Fatalf("save an agent client: %v", err)
	}
	asApp := domain.Client{ClientID: agentClientID, DisplayName: "x", Enabled: true, RedirectURIs: []string{"http://127.0.0.1/cb"}}
	if _, err := s.store.UpsertClient(ctx, asApp, 0); !errors.Is(err, domain.ErrClientKindFixed) {
		t.Fatalf("mcp to app: %v", err)
	}
	app := fileClient()
	if _, err := s.store.UpsertClient(ctx, app, 0); err != nil {
		t.Fatalf("save an app: %v", err)
	}
	app.Kind, app.RedirectURIs = domain.KindMCP, []string{"http://127.0.0.1/cb"}
	if _, err := s.store.UpsertClient(ctx, app, 0); !errors.Is(err, domain.ErrClientKindFixed) {
		t.Fatalf("app to mcp: %v", err)
	}
	var invalid *domain.ClientValidationError
	if _, err := s.store.UpsertClient(ctx, domain.Client{ClientID: "dev.a.new", DisplayName: "x", Kind: "agent",
		RedirectURIs: []string{"http://127.0.0.1/cb"}}, 0); !errors.As(err, &invalid) {
		t.Fatalf("an unknown kind: %v", err)
	}

	// The database holds the same rules for a hand-written row.
	for name, statement := range map[string]string{
		"an unknown kind": `INSERT INTO elitea_auth.native_clients (client_id, display_name, redirect_uris, kind)
			VALUES ('dev.a.raw', 'x', '{http://127.0.0.1/cb}', 'agent')`,
		"an app with a metadata document": `INSERT INTO elitea_auth.native_clients (client_id, display_name, redirect_uris, metadata_document_url)
			VALUES ('dev.a.raw', 'x', '{http://127.0.0.1/cb}', 'https://a.example.test/c.json')`,
		"scopes without an audience": `UPDATE elitea_auth.native_sessions SET scopes = '{admin:access:read}', resource = NULL`,
	} {
		userID := s.seedUser(strings.ReplaceAll(name, " ", "-") + "@autotest.local")
		s.exchange(s.signIn(userID, "x@autotest.local"))
		if _, err := s.pool.Exec(ctx, statement); err == nil {
			t.Errorf("%s was stored", name)
		}
	}
}

// A server that composes no consent for the resource signs no agent client in.
func TestAnAgentClientGetsNoConsentPageWithoutAConsentPolicy(t *testing.T) {
	s := agentStack(t, nil)
	response := s.do(http.MethodGet, authorizeQuery(map[string]string{
		"client_id": agentClientID, "redirect_uri": agentRedirect}), nil)
	if response.Code != http.StatusForbidden || response.Header().Get("Location") != "" ||
		!strings.Contains(response.Body.String(), "native_auth.mcp_sign_in_unavailable") {
		t.Fatalf("authorize = %d %s", response.Code, response.Body.String())
	}
}

func TestADisabledOrRemovedAgentClientIsRefusedOnTheNextCall(t *testing.T) {
	s := agentStack(t, nil)
	ctx := t.Context()
	userID := s.seedUser("agent-disabled@autotest.local")
	validator := s.agentValidator()
	_, grant := s.agentExchange(s.approve(userID, agentClientID, agentRedirect, agentResource, agentScope))
	disabled := agentClient()
	disabled.Enabled = false
	if _, err := s.store.UpsertClient(ctx, disabled, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := validator.Authenticate(ctx, grant.AccessToken); !errors.Is(err, auth.ErrCredentialRejected) {
		t.Fatalf("a disabled client: %v", err)
	}
	if status, _ := s.agentRefresh(grant.RefreshToken); status != http.StatusUnauthorized {
		t.Fatalf("a refresh of a disabled client = %d", status)
	}
}

// The three kinds of app that sign in today keep their flow, lifetimes and
// access: the `mcp` kind changes nothing for a client that names no kind.
func TestTheExistingAppsSignInAsBefore(t *testing.T) {
	for name, app := range map[string]struct{ id, registered, presented, platform string }{
		"mobile":  {"ai.elitea.app", "ai.elitea.app:/oauth/callback", "ai.elitea.app:/oauth/callback", "ios"},
		"desktop": {"desktop", "http://127.0.0.1/callback", "http://127.0.0.1:53123/callback", "macos"},
		"Pi":      {"pi-extension", "http://127.0.0.1/callback", "http://127.0.0.1:41000/callback", "linux"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStack(t, withFileClients(domain.Client{ClientID: app.id, DisplayName: name, Enabled: true,
				RedirectURIs: []string{app.registered}, Source: domain.SourceFile}, agentClient()))
			email := "existing@autotest.local"
			userID := s.seedUser(email)
			code := s.signInWith(userID, email, map[string]string{
				"client_id": app.id, "redirect_uri": app.presented, "platform": app.platform})
			recorder, grant := s.token(url.Values{"grant_type": {"authorization_code"}, "code": {code},
				"redirect_uri": {app.presented}, "client_id": {app.id}, "code_verifier": {testVerifier}})
			if recorder.Code != http.StatusOK || grant.ExpiresIn != 900 {
				t.Fatalf("exchange = %d %s", recorder.Code, recorder.Body.String())
			}
			var body map[string]any
			_ = json.Unmarshal(recorder.Body.Bytes(), &body)
			if len(body) != 7 || body["client_policy"] == nil || body["refresh_token_expires_in"] != float64(domain.DefaultConfig().RefreshIdleTTL/time.Second) {
				t.Fatalf("the token answer changed: %v", body)
			}
			if response := s.whoami(grant.AccessToken); response.Code != http.StatusOK {
				t.Fatalf("the API answered %d", response.Code)
			}
			recorder, next := s.token(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {grant.RefreshToken}, "client_id": {app.id}})
			if recorder.Code != http.StatusOK || next.RefreshToken == grant.RefreshToken {
				t.Fatalf("refresh = %d %s", recorder.Code, recorder.Body.String())
			}
			var kindless int
			if err := s.pool.QueryRow(t.Context(), `SELECT count(*) FROM elitea_auth.native_sessions
				WHERE resource IS NULL AND scopes = '{}' AND id = $1`, grant.DeviceID).Scan(&kindless); err != nil || kindless != 1 {
				t.Fatalf("the session carries an audience or scopes (%v)", err)
			}
		})
	}
}

// The clients editor cannot make, change or enable an agent client yet; it can
// switch one off.
func TestTheClientsEditorOnlyDisablesAnAgentClient(t *testing.T) {
	s := agentStack(t, nil)
	router := chi.NewRouter()
	router.Put("/clients/{clientID}", s.handler.AdminSave)
	save := func(id, body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPut, "/clients/"+id, strings.NewReader(body)))
		return recorder
	}
	const uris = `["` + agentRedirect + `","http://127.0.0.1/callback"]`
	for name, body := range map[string]string{
		"enable":           `{"display_name":"Agent","redirect_uris":` + uris + `,"enabled":true}`,
		"no enabled field": `{"display_name":"Agent","redirect_uris":` + uris + `}`,
		"another address":  `{"display_name":"Agent","redirect_uris":["https://evil.example.test/cb"],"enabled":false}`,
		"another name":     `{"display_name":"Other","redirect_uris":` + uris + `,"enabled":false}`,
	} {
		if response := save(agentClientID, body); response.Code != http.StatusConflict ||
			!strings.Contains(response.Body.String(), "native_auth.client_kind_not_editable") {
			t.Errorf("%s = %d %s", name, response.Code, response.Body.String())
		}
	}
	if response := save(agentClientID, `{"display_name":"Agent","redirect_uris":`+uris+`,"enabled":false}`); response.Code != http.StatusOK {
		t.Fatalf("disable = %d %s", response.Code, response.Body.String())
	}
	client, found, err := s.registry.Lookup(t.Context(), agentClientID)
	if err != nil || !found || client.Enabled || client.EffectiveKind() != domain.KindMCP {
		t.Fatalf("after the disable: %+v, %v, %v", client, found, err)
	}
	// The editor's list answers the fields it always had.
	encoded, _ := json.Marshal(client)
	if strings.Contains(string(encoded), "kind") || strings.Contains(string(encoded), "metadata_document_url") {
		t.Fatalf("the admin contract changed: %s", encoded)
	}
}

// Discovery tells the apps that they can sign in. An agent client is no app.
func TestDiscoveryStaysNullWithAgentClientsOnly(t *testing.T) {
	s := newStack(t, withFileClients(agentClient()))
	if got, err := s.handler.NativeAuth(t.Context(), testOrigin); err != nil || got != nil {
		t.Fatalf("native_auth = %+v, %v; want null", got, err)
	}
}

// The database holds the hash of each secret of an agent session, never the
// secret.
func TestAgentSecretsAreStoredAsHashes(t *testing.T) {
	s := agentStack(t, nil)
	code := s.approve(s.seedUser("agent-hash@autotest.local"), agentClientID, agentRedirect, agentResource, agentScope)
	status, grant := s.agentExchange(code)
	if status != http.StatusOK {
		t.Fatalf("exchange = %d", status)
	}
	for _, table := range []string{"native_authorizations", "native_sessions", "native_access_tokens", "native_refresh_tokens"} {
		var rows, holding int
		if err := s.pool.QueryRow(t.Context(), `SELECT count(*), count(*) FILTER (WHERE strpos(t::text, $1) > 0
			OR strpos(t::text, $2) > 0 OR strpos(t::text, $3) > 0) FROM elitea_auth.`+table+` AS t`,
			grant.AccessToken, grant.RefreshToken, code).Scan(&rows, &holding); err != nil {
			t.Fatal(err)
		}
		if rows == 0 || holding != 0 {
			t.Errorf("%s: %d of %d rows hold a secret", table, holding, rows)
		}
	}
}

// modelProject is a project the person belongs to, made when a test first needs
// one for a sign-in to the model endpoint.
func (s *stack) modelProject(userID int64) int64 {
	s.t.Helper()
	id := 2000 + userID
	if _, err := s.pool.Exec(context.Background(), `
		INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success)
		VALUES ($1::int, 'model_project_' || $1::text, 1, '{}', true) ON CONFLICT DO NOTHING`, id); err != nil {
		s.t.Fatalf("seed the model project: %v", err)
	}
	s.role(id, userID, "editor")
	return id
}
