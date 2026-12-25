package api

// What the two routes did before MCP client tokens existed, and still do
// (issue 4272; ADR-0064 A2.9): a personal access token, the `X-API-Key` header
// and a governed run's run token keep working on the project MCP route and on
// /llm, as the same person in the same project.
//
// This file names nothing that this change added, so it runs against the code
// before it as well, and passes there.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy/gatewaytest"
)

type liveLeases struct{}

func (liveLeases) ClaimLive(context.Context, runtoken.Binding) (bool, error) { return true, nil }

// patTokens answers the personal access tokens of the matrix and leaves every
// other token to the production validator.
type patTokens struct {
	inner interface {
		ValidateToken(context.Context, string) (auth.User, error)
	}
	mu    sync.Mutex
	users map[string]auth.User
}

func (p *patTokens) ValidateToken(ctx context.Context, token string) (auth.User, error) {
	p.mu.Lock()
	user, ok := p.users[token]
	p.mu.Unlock()
	if ok {
		return user, nil
	}
	return p.inner.ValidateToken(ctx, token)
}

type recordingGateway struct {
	mu            sync.Mutex
	calls         int
	project, user string
	keepHeaders   bool
	headers       string
}

func (g *recordingGateway) lastHeaders() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.headers
}

func (g *recordingGateway) record(r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls++
	if g.keepHeaders {
		var all strings.Builder
		for name, values := range r.Header {
			all.WriteString(name + ": " + strings.Join(values, ",") + "\n")
		}
		g.headers = all.String()
	}
	g.project, g.user = r.Header.Get(llmproxy.HeaderProjectID), r.Header.Get(llmproxy.HeaderUserID)
}

func (g *recordingGateway) take() (calls int, project, user string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	calls, project, user = g.calls, g.project, g.user
	g.calls, g.project, g.user = 0, "", ""
	return
}

func bearer(token string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
}

func apiKey(token string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("X-API-Key", token) }
}

const (
	codingClient    = "coding.client"
	codingProjectA  = 7
	codingProjectB  = 8
	codingGatewayHM = "edge-secret"
)

type codingRig struct {
	*adminMCPFixture
	pats    *patTokens
	gateway *recordingGateway
	signer  *runtoken.Signer
}

// pat writes a personal access token row of the person and answers its token.
func (f *codingRig) pat(name string, adminAccess string) (token string, anchor objectids.TokenID) {
	f.t.Helper()
	if err := f.pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__token (uuid, expires, user_id, name, admin_access) VALUES (NULL, NULL, $1, $2, $3) RETURNING id`,
		f.person, name, adminAccess).Scan(&anchor); err != nil {
		f.t.Fatalf("seed a personal access token: %v", err)
	}
	token = "pat." + name
	id := f.person.String()
	f.pats.mu.Lock()
	f.pats.users[token] = auth.User{ID: id, UserID: id, TokenID: anchor.String(), AuthType: "token",
		CredentialKind: auth.CredentialKindToken}
	f.pats.mu.Unlock()
	return token, anchor
}

type probe struct {
	group, method, path string
	headers             map[string]string
	body                string
}

func projectHeader() map[string]string {
	return map[string]string{"X-Project-Id": codingProject(codingProjectA).String()}
}

func (f *codingRig) send(apply func(*http.Request), p probe) *httptest.ResponseRecorder {
	f.t.Helper()
	request := httptest.NewRequest(p.method, p.path, strings.NewReader(p.body))
	request.Header.Set("Content-Type", "application/json")
	for name, value := range p.headers {
		request.Header.Set(name, value)
	}
	apply(request)
	recorder := httptest.NewRecorder()
	f.router.ServeHTTP(recorder, request)
	return recorder
}

func codeOf(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Code  string          `json:"code"`
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(response.Body.Bytes(), &body) != nil {
		return ""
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

// newRegressionRig builds the router with a recording gateway and the
// credentials of the three old kinds.
func newRegressionRig(t *testing.T) *codingRig {
	t.Helper()
	rig := &codingRig{gateway: &recordingGateway{}, pats: &patTokens{users: map[string]auth.User{}}}
	signer, err := runtoken.NewSigner(runtoken.DeriveKey([]byte("coding-bearers")))
	if err != nil {
		t.Fatal(err)
	}
	rig.signer = signer
	runValidator, err := runtoken.NewValidator(signer, liveLeases{})
	if err != nil {
		t.Fatal(err)
	}
	gateway := gatewaytest.Client(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.gateway.record(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}), codingGatewayHM)
	proxy, err := llmproxy.New(llmproxy.Config{Gateway: gateway})
	if err != nil {
		t.Fatal(err)
	}
	rig.adminMCPFixture = newAdminMCPFixture(t, func(cfg *RouterConfig) {
		rig.pats.inner = cfg.AuthValidator
		cfg.AuthValidator = rig.pats
		cfg.GatewayProxy = proxy
		cfg.GatewayProjectResolver = personalProject{id: codingProject(codingProjectA)}
		cfg.RunTokens = runValidator
	})
	return rig
}

func TestPersonalAccessTokensAPIKeysAndRunTokensKeepWorkingOnBothRoutes(t *testing.T) {
	f := newRegressionRig(t)
	project := codingProject(codingProjectA).String()
	f.exec(`INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success) VALUES ('00000000-0000-0000-0000-000000000007', 'project_7', '00000000-0000-0000-0000-000000000001', '{}', true)`)
	f.exec(`INSERT INTO public.auth_core__project_role (id, project_id, name) VALUES ('00000000-0000-0000-0000-000000000700', '00000000-0000-0000-0000-000000000007', 'admin')`)
	f.exec(`INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id) VALUES ('00000000-0000-0000-0000-000000000007', $1, '00000000-0000-0000-0000-000000000700')`, f.person)
	pat, anchor := f.pat("regression", "none")
	run, err := f.signer.Issue(runtoken.Binding{
		ExecutionID: "exec-1", Generation: 1, ClaimID: "claim-1", FenceToken: bytes.Repeat([]byte{1}, 32),
		ProjectID: codingProject(codingProjectA), UserID: f.person, TokenID: anchor,
	})
	if err != nil {
		t.Fatal(err)
	}
	person := f.person.String()
	mcp := probe{group: "project MCP", method: http.MethodPost, path: "/app/00000000-0000-0000-0000-000000000007/mcp", body: adminMCPInitialize}
	models := probe{group: "llm", method: http.MethodGet, path: "/llm/v1/models", headers: map[string]string{"X-Project-Id": project}}

	for name, credential := range map[string]func(*http.Request){
		"personal access token": bearer(pat),
		"X-API-Key":             apiKey(pat),
	} {
		if response := f.send(credential, mcp); response.Code != http.StatusOK || codeOf(t, response) != "" {
			t.Errorf("%s at the project MCP route: %d %s", name, response.Code, response.Body.String())
		}
		f.gateway.take()
		if response := f.send(credential, models); response.Code != http.StatusOK {
			t.Errorf("%s at /llm: %d %s", name, response.Code, response.Body.String())
		}
		if calls, got, user := f.gateway.take(); calls != 1 || got != project || user != person {
			t.Errorf("%s at /llm: the gateway saw %d calls, project %q, user %q", name, calls, got, user)
		}
	}

	// The run token of a governed run is the model gateway's, and no other
	// route's: 403 run_token_audience at the project MCP route.
	if response := f.send(bearer(run), models); response.Code != http.StatusOK {
		t.Errorf("run token at /llm: %d %s", response.Code, response.Body.String())
	}
	if response := f.send(bearer(run), mcp); response.Code != http.StatusForbidden || codeOf(t, response) != "run_token_audience" {
		t.Errorf("run token at the project MCP route: %d %s", response.Code, response.Body.String())
	}

	// No credential, and an unknown token, are 401 on both.
	for _, p := range []probe{mcp, models} {
		if response := f.send(func(*http.Request) {}, p); response.Code != http.StatusUnauthorized {
			t.Errorf("no credential at %s: %d", p.path, response.Code)
		}
		if response := f.send(bearer("not.a.token"), p); response.Code != http.StatusUnauthorized {
			t.Errorf("an unknown token at %s: %d", p.path, response.Code)
		}
	}
}

// personalProject is the caller's own project, for a call that names none.
// codingProject is the project with test number n, named by its GUID. The rig keeps
// its numbers (7 and 8) as the names of the two projects.
func codingProject(n int) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(uint64(n)) }

type personalProject struct{ id objectids.ProjectID }

func (p personalProject) PersonalProjectID(context.Context, string) (objectids.ProjectID, error) {
	return p.id, nil
}
