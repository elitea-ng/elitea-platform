package api

// The project MCP route and /llm refuse the tokens of the resource table
// until their own resource servers exist (issue 4270; ADR-0064 A2.1). A session
// for either audience is written as a ROW here, as the refusal matrix of the
// administration endpoint does, so the test holds the routes and not the code
// that issues.

import (
	"net/http"
	"testing"
	"time"
)

func TestTheTokensOfTheOtherResourcesOpenNoRoute(t *testing.T) {
	reached := 0
	f := newAdminMCPFixture(t, func(cfg *RouterConfig) {
		cfg.GatewayProxy = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			reached++
			w.WriteHeader(http.StatusOK)
		})
	})
	f.exec(`INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success) VALUES ('00000000-0000-0000-0000-000000000007', 'project_7', '00000000-0000-0000-0000-000000000001', '{}', true)`)
	f.exec(`INSERT INTO public.auth_core__project_role (id, project_id, name) VALUES ('00000000-0000-0000-0000-000000000700', '00000000-0000-0000-0000-000000000007', 'admin')`)
	f.exec(`INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id) VALUES ('00000000-0000-0000-0000-000000000007', $1, '00000000-0000-0000-0000-000000000700')`, f.person)

	for name, resource := range map[string]string{
		"project MCP of the project": adminMCPOrigin + "/app/00000000-0000-0000-0000-000000000007/mcp",
		"project MCP of another":     adminMCPOrigin + "/app/00000000-0000-0000-0000-000000000008/mcp",
		"model endpoint":             adminMCPOrigin + "/llm",
	} {
		token, _ := f.session(adminMCPSession{
			resource: resource, scopes: []string{"project.mcp.tools", "project.mcp.agents", "llm.invoke"},
			accessExpires: 15 * time.Minute, sessionEnds: 30 * 24 * time.Hour,
		})
		for _, target := range []struct{ method, path string }{
			{http.MethodPost, "/app/00000000-0000-0000-0000-000000000007/mcp"},
			{http.MethodPost, "/app/00000000-0000-0000-0000-000000000008/mcp"},
			{http.MethodPost, "/app/00000000-0000-0000-0000-000000000007/mcp/tools"},
			{http.MethodGet, "/llm/v1/models"},
			{http.MethodPost, "/llm/v1/chat/completions"},
			{http.MethodPost, "/llm/v1/messages"},
			{http.MethodPost, adminMCPPath},
			{http.MethodGet, "/api/v2/social/author"},
			{http.MethodGet, "/api/v2/auth/native/devices"},
			{http.MethodGet, "/api/v2/admin/console"},
			{http.MethodGet, "/api/v2/projects/project/default/00000000-0000-0000-0000-000000000007"},
			{http.MethodGet, "/api/v2/artifacts/s3/bucket?project_id=00000000-0000-0000-0000-000000000007"},
			{http.MethodGet, "/api/v2/billing/summary"},
		} {
			for _, header := range []string{"Authorization", "X-API-Key"} {
				value := token
				if header == "Authorization" {
					value = "Bearer " + token
				}
				response := f.do(adminMCPRequest{method: target.method, path: target.path, body: "{}",
					headers: map[string]string{header: value}})
				if response.Code != http.StatusForbidden && response.Code != http.StatusUnauthorized && response.Code != http.StatusNotFound {
					t.Errorf("%s: %s %s with %s = %d %s", name, target.method, target.path, header, response.Code, response.Body.String())
				}
				if response.Code == http.StatusOK {
					t.Errorf("%s: %s %s with %s was served", name, target.method, target.path, header)
				}
			}
		}
	}
	if reached != 0 {
		t.Fatalf("the model gateway was reached %d times by a token of the table", reached)
	}
}
