package api

// The refusal matrix of the administration MCP endpoint (ADR-0064 decisions 1
// and 4; stories M0.1 #3810 and M0.2 #3811).
//
// Every case goes through NewRouter with the production token validators over
// a real database, and the sessions are written as ROWS. So the matrix tests
// the boundary and not the code that issues: a session that the issuing side
// would never write (an audience of another resource, an `app` client with an
// audience) is refused as well.

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	v2skills "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsvc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

const (
	adminMCPOrigin       = "https://elitea.example.test"
	adminMCPPath         = "/mcp/console"
	adminMCPResource     = adminMCPOrigin + adminMCPPath
	adminMCPClientID     = "test.agent.client"
	adminMCPAppClientID  = "dev.elitea.app"
	adminMCPHostedOrigin = "https://agent.example.test"
	adminMCPResourceMeta = "/.well-known/oauth-protected-resource/mcp/console"
	adminMCPServerMeta   = "/.well-known/oauth-authorization-server"
)

type adminMCPAudit struct {
	mu     sync.Mutex
	events []audit.Event
	// forward also hands each row to a real recorder (the step runner tests
	// read the rows back from PostgreSQL). drop makes the recorder lose every
	// row and count it, as the Postgres recorder does with a full queue.
	forward audit.Recorder
	drop    bool
}

func (a *adminMCPAudit) Record(ctx context.Context, event audit.Event) {
	_ = a.RecordChecked(ctx, event)
}

// RecordChecked is what the step runner asks: whether this row was accepted.
func (a *adminMCPAudit) RecordChecked(ctx context.Context, event audit.Event) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.drop {
		return audit.ErrNotRecorded
	}
	a.events = append(a.events, event)
	if a.forward != nil {
		a.forward.Record(ctx, event)
	}
	return nil
}

func (a *adminMCPAudit) take() []audit.Event {
	a.mu.Lock()
	defer a.mu.Unlock()
	events := a.events
	a.events = nil
	return events
}

type adminMCPSignals struct {
	mu       sync.Mutex
	refusals []accesssignal.Refusal
}

func (s *adminMCPSignals) AccessRefused(r accesssignal.Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refusals = append(s.refusals, r)
}

func (s *adminMCPSignals) take() []accesssignal.Refusal {
	s.mu.Lock()
	defer s.mu.Unlock()
	refusals := s.refusals
	s.refusals = nil
	return refusals
}

type adminMCPFixture struct {
	t       *testing.T
	pool    *pgxpool.Pool
	router  http.Handler
	audit   *adminMCPAudit
	signals *adminMCPSignals
	person  objectids.UserID
}

func (f *adminMCPFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatalf("seed: %v\n%s", err, sql)
	}
}

func (f *adminMCPFixture) user(email string) objectids.UserID {
	f.t.Helper()
	var id objectids.UserID
	if err := f.pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, $1) RETURNING id`, email).Scan(&id); err != nil {
		f.t.Fatalf("seed a person: %v", err)
	}
	return id
}

func (f *adminMCPFixture) enable(on bool) {
	f.t.Helper()
	value := "false"
	if on {
		value = "true"
	}
	f.exec(`DELETE FROM centry.platform_config WHERE section = $1 AND key = $2`, agenticadmin.Section, agenticadmin.KeyEnabled)
	f.exec(`INSERT INTO centry.platform_config (section, key, value, updated_at)
		VALUES ($1, $2, $3::jsonb, now() AT TIME ZONE 'UTC')`,
		agenticadmin.Section, agenticadmin.KeyEnabled, value)
}

// settle waits until anonymous callers see a change of the setting.
func (f *adminMCPFixture) settle() { time.Sleep(adminmcp.SwitchTTL + 50*time.Millisecond) }

func (f *adminMCPFixture) client(id, kind string, enabled bool, redirects ...string) {
	f.t.Helper()
	f.exec(`INSERT INTO elitea_auth.native_clients (client_id, display_name, redirect_uris, enabled, kind)
	        VALUES ($1, $1, $2, $3, $4)`, id, redirects, enabled, kind)
}

// adminMCPSession is one session row and its access token.
type adminMCPSession struct {
	client        string
	resource      any // nil: no audience
	scopes        []string
	person        objectids.UserID
	accessExpires time.Duration
	sessionEnds   time.Duration
	// defaultProject is the project a model endpoint sign-in bills. Consent
	// never records such a sign-in without one, so zero means codingProjectA.
	defaultProject objectids.ProjectID
}

func (f *adminMCPFixture) session(s adminMCPSession) (token, sessionID string) {
	f.t.Helper()
	if s.client == "" {
		s.client = adminMCPClientID
	}
	if s.person == (objectids.UserID{}) {
		s.person = f.person
	}
	if s.accessExpires == 0 {
		s.accessExpires = 10 * time.Minute
	}
	if s.sessionEnds == 0 {
		s.sessionEnds = 8 * time.Hour
	}
	if s.scopes == nil {
		s.scopes = []string{}
	}
	if s.defaultProject.IsZero() && s.resource == adminMCPOrigin+"/llm" {
		s.defaultProject = codingProject(codingProjectA)
	}
	opaque, err := nativeauth.NewOpaque()
	if err != nil {
		f.t.Fatal(err)
	}
	token = nativeauth.PrefixAccessToken + opaque
	now := time.Now().UTC()
	var defaultProject any
	if !s.defaultProject.IsZero() {
		defaultProject = s.defaultProject.String()
	}
	var anchor objectids.TokenID
	if err := f.pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__token (uuid, expires, user_id, name) VALUES (NULL, NULL, $1, 'native:test') RETURNING id`,
		s.person).Scan(&anchor); err != nil {
		f.t.Fatalf("seed the anchor: %v", err)
	}
	if err := f.pool.QueryRow(context.Background(), `
		INSERT INTO elitea_auth.native_sessions
		    (user_id, token_id, client_id, device_name, platform, idle_timeout_seconds, expires_at, resource, scopes, default_project_id)
		VALUES ($1, $2, $3, 'Agent on macOS', 'macos', 28800, $4, $5, $6, $7::uuid) RETURNING id::text`,
		s.person, anchor, s.client, now.Add(s.sessionEnds), s.resource, s.scopes, defaultProject).Scan(&sessionID); err != nil {
		f.t.Fatalf("seed the session: %v", err)
	}
	f.exec(`INSERT INTO elitea_auth.native_access_tokens (token_hash, session_id, expires_at) VALUES ($1, $2, $3)`,
		nativeauth.HashSecret(token), sessionID, now.Add(s.accessExpires))
	return token, sessionID
}

func (f *adminMCPFixture) goodToken() string {
	f.t.Helper()
	token, _ := f.session(adminMCPSession{resource: adminMCPResource, scopes: []string{adminReadScope()}})
	return token
}

func adminReadScope() string {
	return adminaccess.AgentScopeName(adminaccess.Areas()[0], adminaccess.ScopeRead)
}

func newAdminMCPFixture(t *testing.T, configure ...func(*RouterConfig)) *adminMCPFixture {
	t.Helper()
	pool := newCredentialJourneyPool(t)
	agenticadmin.WirePool(pool, func(string) (string, bool) { return "", false }, nil)
	t.Cleanup(func() { agenticadmin.Wire(nil, false, nil) })
	f := &adminMCPFixture{t: t, pool: pool, audit: &adminMCPAudit{}, signals: &adminMCPSignals{}}
	access := nativeauth.NewAccessValidator(pool)
	cfg := RouterConfig{
		Pool:               pool,
		SkillsRepo:         struct{ v2skills.Repository }{},
		AuthValidator:      authsvc.NewNativeAwareValidator(nil, access),
		PrincipalValidator: authsvc.NewPrincipalValidator(pool),
		SessionSecret:      consoleTestSessionSecret,
		PublicOrigin:       adminMCPOrigin,
		NativeClients:      nativeauth.NewRegistry(nil, pool),
		NativeStore:        nativeauth.NewStore(pool, nativeauth.DefaultConfig()),
		NativeAccess:       access,
		AuditRecorder:      f.audit,
		AccessRefusals:     f.signals,
	}
	for _, change := range configure {
		change(&cfg)
	}
	f.router = NewRouter(cfg)
	f.person = f.user("agent-admin@autotest.local")
	f.client(adminMCPClientID, "mcp", true, "http://127.0.0.1/callback", adminMCPHostedOrigin+"/oauth/callback")
	f.client(adminMCPAppClientID, "app", true, "dev.elitea.app:/oauth/callback")
	f.enable(true)
	return f
}

type adminMCPRequest struct {
	method  string
	path    string
	token   string
	headers map[string]string
	body    string
}

const adminMCPInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25",` +
	`"capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`

func (f *adminMCPFixture) do(r adminMCPRequest) *httptest.ResponseRecorder {
	f.t.Helper()
	if r.method == "" {
		r.method = http.MethodPost
	}
	if r.path == "" {
		r.path = adminMCPPath
	}
	if r.body == "" && r.method == http.MethodPost {
		r.body = adminMCPInitialize
	}
	request := httptest.NewRequest(r.method, r.path, strings.NewReader(r.body))
	request.Header.Set("Content-Type", "application/json")
	if r.token != "" {
		request.Header.Set("Authorization", "Bearer "+r.token)
	}
	for name, value := range r.headers {
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, request)
	return recorder
}

// refusalCode reads the registered code of a refusal: the flat body of the
// endpoint, or the nested one of the general authentication middleware.
func refusalCode(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Code  string          `json:"code"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("the refusal is not JSON: %q", response.Body.String())
	}
	if body.Code != "" {
		return body.Code
	}
	var nested struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body.Error, &nested)
	return nested.Code
}

func TestAdminMCPRefusesEveryRequestThatIsNotTheAgentOfALivePerson(t *testing.T) {
	f := newAdminMCPFixture(t)
	good := adminMCPSession{resource: adminMCPResource, scopes: []string{adminReadScope()}}
	tokenOf := func(change func(*adminMCPSession)) func() adminMCPRequest {
		return func() adminMCPRequest {
			s := good
			change(&s)
			token, _ := f.session(s)
			return adminMCPRequest{token: token}
		}
	}
	valid := func() adminMCPRequest { return adminMCPRequest{token: f.goodToken()} }

	cases := []struct {
		name    string
		request func() adminMCPRequest
		status  int
		code    string
		signal  string // the reason of the signal, "" for none
	}{
		{"no credential", func() adminMCPRequest { return adminMCPRequest{} },
			http.StatusUnauthorized, "admin_mcp.credential_required", ""},
		{"a session cookie and no bearer", func() adminMCPRequest {
			return adminMCPRequest{headers: map[string]string{"Cookie": "elitea_session=anything"}}
		}, http.StatusUnauthorized, "admin_mcp.credential_required", ""},
		{"a valid token in X-API-Key", func() adminMCPRequest {
			return adminMCPRequest{headers: map[string]string{"X-API-Key": f.goodToken()}}
		}, http.StatusUnauthorized, "admin_mcp.credential_required", ""},
		{"a valid token as Basic", func() adminMCPRequest {
			return adminMCPRequest{headers: map[string]string{"Authorization": "Basic " + f.goodToken()}}
		}, http.StatusUnauthorized, "admin_mcp.token_not_accepted", "token_not_accepted"},
		{"a personal access token", func() adminMCPRequest { return adminMCPRequest{token: "eyJhbGciOiJIUzI1NiJ9.e30.x"} },
			http.StatusUnauthorized, "admin_mcp.token_not_accepted", "token_not_accepted"},
		{"an unknown token", func() adminMCPRequest {
			opaque, _ := nativeauth.NewOpaque()
			return adminMCPRequest{token: nativeauth.PrefixAccessToken + opaque}
		}, http.StatusUnauthorized, "admin_mcp.token_rejected", "token_rejected"},
		{"the token of an app", tokenOf(func(s *adminMCPSession) {
			s.client, s.resource, s.scopes = adminMCPAppClientID, nil, nil
		}), http.StatusUnauthorized, "admin_mcp.token_not_accepted", "token_not_accepted"},
		{"an app client with an audience", tokenOf(func(s *adminMCPSession) { s.client = adminMCPAppClientID }),
			http.StatusUnauthorized, "admin_mcp.token_not_accepted", "token_not_accepted"},
		{"an mcp client with no audience", tokenOf(func(s *adminMCPSession) { s.resource, s.scopes = nil, nil }),
			http.StatusUnauthorized, "admin_mcp.token_not_accepted", "token_not_accepted"},
		{"the audience of a project endpoint", tokenOf(func(s *adminMCPSession) {
			s.resource = adminMCPOrigin + "/app/00000000-0000-0000-0000-000000000001/mcp"
		}),
			http.StatusUnauthorized, "admin_mcp.token_not_accepted", "token_not_accepted"},
		{"the audience of the model gateway", tokenOf(func(s *adminMCPSession) { s.resource = adminMCPOrigin + "/llm" }),
			http.StatusUnauthorized, "admin_mcp.token_not_accepted", "token_not_accepted"},
		{"the audience of another deployment", tokenOf(func(s *adminMCPSession) { s.resource = "https://other.example.test/mcp/console" }),
			http.StatusUnauthorized, "admin_mcp.token_not_accepted", "token_not_accepted"},
		{"the address the endpoint had before", tokenOf(func(s *adminMCPSession) { s.resource = adminMCPOrigin + "/mcp/admin" }), // Until 9.x: the old address
			http.StatusUnauthorized, "admin_mcp.token_not_accepted", "token_not_accepted"},
		{"the audience with a trailing slash", tokenOf(func(s *adminMCPSession) { s.resource = adminMCPResource + "/" }),
			http.StatusUnauthorized, "admin_mcp.token_not_accepted", "token_not_accepted"},
		{"an expired access token", tokenOf(func(s *adminMCPSession) { s.accessExpires = -time.Second }),
			http.StatusUnauthorized, "admin_mcp.token_rejected", "token_rejected"},
		{"a session past its cap", tokenOf(func(s *adminMCPSession) { s.sessionEnds = -time.Second }),
			http.StatusUnauthorized, "admin_mcp.session_ended", "device_revoked"},
		{"a client that is not registered", tokenOf(func(s *adminMCPSession) { s.client = "test.agent.gone" }),
			http.StatusUnauthorized, "admin_mcp.session_ended", "device_revoked"},
		{"a disabled client", func() adminMCPRequest {
			f.client("test.agent.disabled", "mcp", false, "http://127.0.0.1/callback")
			token, _ := f.session(adminMCPSession{client: "test.agent.disabled", resource: adminMCPResource})
			return adminMCPRequest{token: token}
		}, http.StatusUnauthorized, "admin_mcp.session_ended", "device_revoked"},
		{"a revoked session", func() adminMCPRequest {
			token, id := f.session(good)
			f.exec(`UPDATE elitea_auth.native_sessions SET revoked_at = now(), revoke_reason = 'user', token_id = NULL WHERE id = $1`, id)
			return adminMCPRequest{token: token}
		}, http.StatusUnauthorized, "admin_mcp.session_ended", "device_revoked"},
		{"a suspended person", func() adminMCPRequest {
			s := good
			s.person = f.user("suspended@autotest.local")
			token, _ := f.session(s)
			f.exec(`UPDATE public.auth_core__user SET suspended = true WHERE id = $1`, s.person)
			return adminMCPRequest{token: token}
		}, http.StatusUnauthorized, "admin_mcp.session_ended", "device_revoked"},
		{"a foreign origin", func() adminMCPRequest {
			r := valid()
			r.headers = map[string]string{"Origin": "https://evil.example.test"}
			return r
		}, http.StatusForbidden, "admin_mcp.origin_refused", "origin_refused"},
		{"the opaque origin", func() adminMCPRequest {
			r := valid()
			r.headers = map[string]string{"Origin": "null"}
			return r
		}, http.StatusForbidden, "admin_mcp.origin_refused", "origin_refused"},
		{"the plain http form of the public origin", func() adminMCPRequest {
			r := valid()
			r.headers = map[string]string{"Origin": "http://elitea.example.test"}
			return r
		}, http.StatusForbidden, "admin_mcp.origin_refused", "origin_refused"},
		{"a loopback origin", func() adminMCPRequest {
			r := valid()
			r.headers = map[string]string{"Origin": "http://127.0.0.1"}
			return r
		}, http.StatusForbidden, "admin_mcp.origin_refused", "origin_refused"},
		{"the origin of a disabled client", func() adminMCPRequest {
			f.client("test.agent.off", "mcp", false, "https://disabled.example.test/callback")
			r := valid()
			r.headers = map[string]string{"Origin": "https://disabled.example.test"}
			return r
		}, http.StatusForbidden, "admin_mcp.origin_refused", "origin_refused"},
		{"GET", func() adminMCPRequest { r := valid(); r.method = http.MethodGet; return r },
			http.StatusMethodNotAllowed, "admin_mcp.method_not_allowed", ""},
		{"DELETE", func() adminMCPRequest { r := valid(); r.method = http.MethodDelete; return r },
			http.StatusMethodNotAllowed, "admin_mcp.method_not_allowed", ""},
		{"PUT", func() adminMCPRequest { r := valid(); r.method = http.MethodPut; return r },
			http.StatusMethodNotAllowed, "admin_mcp.method_not_allowed", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.t = t
			request := tc.request()
			f.signals.take()
			response := f.do(request)
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", response.Code, tc.status, response.Body.String())
			}
			if got := refusalCode(t, response); got != tc.code {
				t.Fatalf("code = %q, want %q", got, tc.code)
			}
			if response.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatal("the answer carries a CORS allow header")
			}
			if tc.status == http.StatusUnauthorized {
				challenge := response.Header().Get("WWW-Authenticate")
				if !strings.HasPrefix(challenge, `Bearer resource_metadata="`+adminMCPOrigin+adminMCPResourceMeta+`"`) {
					t.Fatalf("WWW-Authenticate = %q", challenge)
				}
			}
			refusals := f.signals.take()
			if tc.signal == "" {
				if len(refusals) != 0 {
					t.Fatalf("signals = %+v, want none", refusals)
				}
				return
			}
			if len(refusals) != 1 || refusals[0].Kind != accesssignal.KindAuthnFailed ||
				refusals[0].Reason != tc.signal || refusals[0].Plane != "mcp_admin" || refusals[0].Route != adminMCPPath {
				t.Fatalf("signals = %+v, want one access.authn_failed with the reason %s", refusals, tc.signal)
			}
		})
	}

	t.Run("the control: a valid token is accepted", func(t *testing.T) {
		f.t = t
		for _, origin := range []string{"", adminMCPOrigin, adminMCPHostedOrigin} {
			request := adminMCPRequest{token: f.goodToken(), headers: map[string]string{}}
			if origin != "" {
				request.headers["Origin"] = origin
			}
			response := f.do(request)
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"protocolVersion":"2025-11-25"`) {
				t.Fatalf("Origin %q: %d %s", origin, response.Code, response.Body.String())
			}
			if response.Header().Get("Mcp-Session-Id") != "" {
				t.Fatal("the stateless endpoint issued a session id")
			}
		}
	})
}

// The person is known, so these are refusals of an administration call: one
// audit row and one access.agent_admin_refused each.
func TestAdminMCPRefusesAPersonUnderAnElevationAndTheReservedAccount(t *testing.T) {
	f := newAdminMCPFixture(t)
	elevated := f.user("elevated@autotest.local")
	approver := f.user("approver@autotest.local")
	at := time.Now().UTC()
	f.exec(`INSERT INTO elitea_auth.admin_elevations
	    (user_id, browser_session_ref, level, path, reason_code, reason, requester_user_id, approver_user_id,
	     requested_at, decision, decided_at, started_at, expires_at)
	    VALUES ($1, 41, 'super_admin', 'approved', 'incident', 'a test', $1, $2, $3, 'approved', $3, $3, $4)`,
		elevated, approver, at.Add(-time.Minute), at.Add(30*time.Minute))
	var reserved objectids.UserID
	if err := f.pool.QueryRow(context.Background(), `
		INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'reserved')
		ON CONFLICT (email) DO UPDATE SET suspended = false RETURNING id`, adminaccess.ReservedBreakGlassEmail).Scan(&reserved); err != nil {
		t.Fatalf("seed the reserved account: %v", err)
	}
	for _, tc := range []struct {
		name, code, reason string
		person             objectids.UserID
	}{
		{"an active elevation", "admin_mcp.elevation_active", "elevation_active", elevated},
		{"the reserved break-glass account", "admin_mcp.reserved_account", "reserved_account", reserved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.t = t
			token, _ := f.session(adminMCPSession{resource: adminMCPResource, person: tc.person, scopes: []string{adminReadScope()}})
			f.audit.take()
			f.signals.take()
			response := f.do(adminMCPRequest{token: token})
			if response.Code != http.StatusForbidden || refusalCode(t, response) != tc.code {
				t.Fatalf("%d %s, want 403 %s", response.Code, response.Body.String(), tc.code)
			}
			refusals := f.signals.take()
			if len(refusals) != 1 || refusals[0].Kind != accesssignal.KindAgentAdminRefused || refusals[0].Reason != tc.reason ||
				refusals[0].UserGUID != tc.person || refusals[0].EntityID != adminMCPClientID {
				t.Fatalf("signals = %+v", refusals)
			}
			rows := f.audit.take()
			if len(rows) != 1 || rows[0].UserGUID == nil || *rows[0].UserGUID != tc.person || !rows[0].IsError ||
				rows[0].Via != audit.ViaMCP || rows[0].MCPClient != adminMCPClientID ||
				rows[0].CredentialKind != audit.CredentialKindMCP || rows[0].HTTPRoute != adminMCPPath {
				t.Fatalf("audit rows = %+v", rows)
			}
		})
	}
}

// Off is the default and it hides everything: the endpoint, whatever the
// method and the credential, and both metadata documents.
func TestAdminMCPAnswers404WhileItIsOff(t *testing.T) {
	f := newAdminMCPFixture(t)
	token := f.goodToken()
	requests := []adminMCPRequest{
		{token: token}, {}, {token: token, method: http.MethodGet}, {token: token, method: http.MethodDelete},
		{method: http.MethodOptions, headers: map[string]string{
			"Origin": adminMCPOrigin, "Access-Control-Request-Method": "POST"}},
		{method: http.MethodGet, path: adminMCPResourceMeta}, {method: http.MethodGet, path: adminMCPServerMeta},
	}
	expect := func(t *testing.T, state string) {
		t.Helper()
		f.t = t
		f.settle()
		for _, request := range requests {
			if response := f.do(request); response.Code != http.StatusNotFound {
				t.Errorf("%s: %s %s = %d %s, want 404", state, request.method, request.path, response.Code, response.Body.String())
			}
		}
	}
	t.Run("never saved", func(t *testing.T) {
		f.exec(`DELETE FROM centry.platform_config WHERE section = $1`, agenticadmin.Section)
		expect(t, "never saved")
	})
	t.Run("turned off", func(t *testing.T) { f.enable(false); expect(t, "off") })
	t.Run("forced off at boot", func(t *testing.T) {
		f.enable(true)
		agenticadmin.WirePool(f.pool, func(string) (string, bool) { return "1", true }, nil)
		t.Cleanup(func() { agenticadmin.WirePool(f.pool, func(string) (string, bool) { return "", false }, nil) })
		expect(t, "forced off")
	})
	t.Run("the control: on", func(t *testing.T) {
		f.t = t
		f.enable(true)
		f.settle()
		if response := f.do(adminMCPRequest{token: token}); response.Code != http.StatusOK {
			t.Fatalf("on = %d %s", response.Code, response.Body.String())
		}
		// A person's call is held to the stored setting at once.
		f.enable(false)
		if response := f.do(adminMCPRequest{token: token}); response.Code != http.StatusNotFound {
			t.Fatalf("the call right after the switch-off = %d %s", response.Code, response.Body.String())
		}
	})
}

// An administration token opens the administration endpoint and nothing else.
func TestAnAdminMCPTokenIsRefusedOnEveryOtherRoute(t *testing.T) {
	f := newAdminMCPFixture(t)
	token := f.goodToken()
	for _, target := range []struct{ method, path string }{
		{http.MethodGet, "/api/v2/social/author"},
		{http.MethodGet, "/api/v2/auth/native/devices"},
		{http.MethodGet, "/api/v2/console/capabilities"},
		{http.MethodGet, "/api/v2/console/native_clients/console"},
		{http.MethodGet, "/api/v2/projects/project/default"},
		{http.MethodPost, "/app/00000000-0000-0000-0000-000000000001/mcp"},
	} {
		for _, header := range []string{"Authorization", "X-API-Key"} {
			value := token
			if header == "Authorization" {
				value = "Bearer " + token
			}
			response := f.do(adminMCPRequest{method: target.method, path: target.path, body: "{}",
				headers: map[string]string{header: value}})
			if response.Code != http.StatusForbidden || refusalCode(t, response) != "auth.mcp_token_not_accepted" {
				t.Errorf("%s %s with %s = %d %s, want 403 auth.mcp_token_not_accepted",
					target.method, target.path, header, response.Code, response.Body.String())
			}
		}
	}

	// The control: the token of an app is accepted by the same routes.
	appToken, _ := f.session(adminMCPSession{client: adminMCPAppClientID})
	if response := f.do(adminMCPRequest{method: http.MethodGet, path: "/api/v2/auth/native/devices", token: appToken}); response.Code != http.StatusOK {
		t.Fatalf("an app token on its device list = %d %s", response.Code, response.Body.String())
	}
}

func TestAdminMCPIsOutsideTheWildcardCORSPolicy(t *testing.T) {
	f := newAdminMCPFixture(t)
	preflight := func(path, origin string) *httptest.ResponseRecorder {
		return f.do(adminMCPRequest{method: http.MethodOptions, path: path, headers: map[string]string{
			"Origin": origin, "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "authorization"}})
	}
	for _, origin := range []string{"https://evil.example.test", adminMCPOrigin} {
		response := preflight(adminMCPPath, origin)
		for name := range response.Header() {
			if strings.HasPrefix(name, "Access-Control-Allow") {
				t.Errorf("a preflight from %s got %s: %q", origin, name, response.Header().Get(name))
			}
		}
		if response.Code < 400 {
			t.Errorf("a preflight from %s = %d", origin, response.Code)
		}
	}
	// The endpoints that issue its tokens are outside it too.
	for _, path := range []string{"/api/v2/auth/native/authorize", "/api/v2/auth/native/authorize/continue",
		"/api/v2/auth/native/authorize/decision", "/api/v2/auth/native/token", "/api/v2/auth/native/revoke"} {
		if got := preflight(path, "https://evil.example.test").Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("a preflight of %s got %q", path, got)
		}
	}
	// The control: every other route keeps the policy it had.
	if got := preflight("/api/v2/social/author", "https://any.example.test").Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("the general policy answered %q, want *", got)
	}
}

func TestAdminMCPMetadataDocuments(t *testing.T) {
	f := newAdminMCPFixture(t)
	read := func(path string) map[string]any {
		t.Helper()
		response := f.do(adminMCPRequest{method: http.MethodGet, path: path})
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, response.Code, response.Body.String())
		}
		var document map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &document); err != nil {
			t.Fatal(err)
		}
		return document
	}
	same := func(name string, got any, want any) {
		t.Helper()
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		if !bytes.Equal(g, w) {
			t.Errorf("%s = %s, want %s", name, g, w)
		}
	}
	same("the protected resource document", read(adminMCPResourceMeta), map[string]any{
		"resource": adminMCPResource, "authorization_servers": []string{adminMCPOrigin},
		"scopes_supported": adminaccess.AgentScopes(), "bearer_methods_supported": []string{"header"},
		"resource_name": "Administration MCP",
	})
	same("the authorization server document", read(adminMCPServerMeta), map[string]any{
		"issuer":                                         adminMCPOrigin,
		"authorization_endpoint":                         adminMCPOrigin + "/api/v2/auth/native/authorize",
		"token_endpoint":                                 adminMCPOrigin + "/api/v2/auth/native/token",
		"revocation_endpoint":                            adminMCPOrigin + "/api/v2/auth/native/revoke",
		"scopes_supported":                               adminaccess.AgentScopes(),
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"revocation_endpoint_auth_methods_supported":     []string{"none"},
		"authorization_response_iss_parameter_supported": true,
	})
}

// No log line carries a token, whether the request is accepted or refused.
func TestAdminMCPLogsNoToken(t *testing.T) {
	f := newAdminMCPFixture(t)
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	token := f.goodToken()
	expired, _ := f.session(adminMCPSession{resource: adminMCPResource, accessExpires: -time.Second})
	f.do(adminMCPRequest{token: token})
	f.do(adminMCPRequest{token: expired})
	f.do(adminMCPRequest{token: token, path: "/api/v2/social/author", method: http.MethodGet})
	if logs.Len() == 0 {
		t.Fatal("nothing was logged, so this test measured nothing")
	}
	for _, secret := range []string{token, expired, strings.TrimPrefix(token, nativeauth.PrefixAccessToken)} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("a log line carries an access token")
		}
	}
	var plain int
	if err := f.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_auth.native_access_tokens WHERE token_hash LIKE 'elnat_%'`).Scan(&plain); err != nil || plain != 0 {
		t.Fatalf("%d tokens are stored in clear (%v)", plain, err)
	}
}

// The endpoint runs the version gate of the API after its own authentication:
// an outdated client gets the shared 426, and a request without a good token
// learns nothing about the minimum.
func TestAdminMCPIsSubjectToTheClientVersionGate(t *testing.T) {
	f := newAdminMCPFixture(t)
	f.exec(`UPDATE elitea_auth.native_clients SET min_client_version = '2.0.0' WHERE client_id = $1`, adminMCPClientID)
	token := f.goodToken()
	call := func(token, version string) *httptest.ResponseRecorder {
		headers := map[string]string{}
		if version != "" {
			headers[apimw.ClientVersionHeader] = version
		}
		return f.do(adminMCPRequest{token: token, headers: headers})
	}
	if response := call(token, "1.9.9"); response.Code != http.StatusUpgradeRequired ||
		response.Header().Get(apimw.MinClientVersionHeader) != "2.0.0" {
		t.Fatalf("an outdated client = %d %s", response.Code, response.Body.String())
	}
	for _, version := range []string{"2.0.0", ""} {
		if response := call(token, version); response.Code != http.StatusOK {
			t.Errorf("version %q = %d %s", version, response.Code, response.Body.String())
		}
	}
	if response := call("", "1.9.9"); response.Code != http.StatusUnauthorized {
		t.Errorf("an outdated client without a token = %d, want 401", response.Code)
	}
}
