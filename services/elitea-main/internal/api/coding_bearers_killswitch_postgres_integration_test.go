package api

// The kill switches and the identity of the coding resources (issue 4272):
// each ends the very next call, and /llm hands the gateway the real person and
// project and never the token.

import (
	"net/http"
	"strings"
	"testing"
)

// TestEveryKillSwitchEndsTheNextCall: a token that works is refused on the
// very next call after the session is revoked, the client is disabled, the
// person is suspended or removed from the project, or the project is
// suspended. Nothing is cached: the first call proves the token was good.
func TestEveryKillSwitchEndsTheNextCall(t *testing.T) {
	type resource struct {
		name       string
		probe      probe
		credential string
	}
	resources := []resource{
		{"project MCP", probe{group: "project MCP of A", method: http.MethodPost, path: "/app/00000000-0000-0000-0000-000000000007/mcp", body: adminMCPInitialize}, "mcp project A"},
		{"model endpoint", probe{group: "llm models", method: http.MethodGet, path: "/llm/v1/models", headers: projectHeader()}, "mcp model"},
	}
	switches := []struct {
		name   string
		apply  func(f *codingRig, sessionID string)
		models bool // whether the model endpoint is cut by it
	}{
		{"the session is revoked", func(f *codingRig, id string) {
			f.exec(`UPDATE elitea_auth.native_sessions SET revoked_at = now(), revoke_reason = 'user', token_id = NULL WHERE id = $1`, id)
		}, true},
		{"the client is disabled", func(f *codingRig, _ string) {
			f.exec(`UPDATE elitea_auth.native_clients SET enabled = false WHERE client_id = $1`, codingClient)
		}, true},
		{"the person is suspended", func(f *codingRig, _ string) {
			f.exec(`UPDATE public.auth_core__user SET suspended = true WHERE id = $1`, f.person)
		}, true},
		{"the person leaves the project", func(f *codingRig, _ string) {
			f.exec(`DELETE FROM public.auth_core__project_user_role WHERE project_id = $1 AND user_id = $2`, codingProject(codingProjectA), f.person)
		}, false},
		{"the project is suspended", func(f *codingRig, _ string) {
			f.exec(`UPDATE centry.project SET suspended = true WHERE id = $1`, codingProject(codingProjectA))
		}, false},
	}
	for _, r := range resources {
		for _, s := range switches {
			t.Run(r.name+"/"+s.name, func(t *testing.T) {
				f := newCodingRig(t, true)
				var token string
				var sessionID string
				switch r.credential {
				case "mcp project A":
					token, sessionID = f.session(adminMCPSession{client: codingClient, resource: f.projectResource(codingProjectA),
						scopes: []string{"project.mcp.tools"}})
				default:
					token, sessionID = f.session(adminMCPSession{client: codingClient, resource: adminMCPOrigin + "/llm",
						scopes: []string{"llm.invoke"}})
				}
				f.gateway.take()
				if response := f.send(bearer(token), r.probe); !holds(t, outAllow, response) {
					t.Fatalf("before: %d %s", response.Code, response.Body.String())
				}
				s.apply(f, sessionID)
				f.gateway.take()
				response := f.send(bearer(token), r.probe)
				if r.credential == "mcp model" && !s.models {
					// The project the sign-in bills is no longer usable: the
					// call is refused, never billed to another project.
					if code := codeOf(t, response); response.Code != http.StatusForbidden || code != "native_auth.default_project_unavailable" {
						t.Fatalf("after: %d %q, want 403 native_auth.default_project_unavailable", response.Code, code)
					}
					if calls, project, _ := f.gateway.take(); calls != 0 {
						t.Fatalf("the gateway was reached %d times, for project %s", calls, project)
					}
					return
				}
				if response.Code != http.StatusUnauthorized {
					t.Fatalf("after: %d %s, want 401", response.Code, response.Body.String())
				}
				if calls, _, _ := f.gateway.take(); calls != 0 {
					t.Fatalf("the gateway was reached %d times after the kill switch", calls)
				}
			})
		}
	}
}

// TestTheModelEndpointNamesThePersonAndTheProjectToTheGateway: the call is
// attributed to the real person and the project they named and belong to,
// exactly as for a personal access token, and no credential crosses the hop.
func TestTheModelEndpointNamesThePersonAndTheProjectToTheGateway(t *testing.T) {
	f := newCodingRig(t, true)
	token := f.coding(adminMCPOrigin+"/llm", "llm.invoke")
	person := f.person.String()

	request := probe{method: http.MethodPost, path: "/llm/v1/chat/completions", headers: projectHeader(), body: `{"model":"m"}`}
	if response := f.send(bearer(token), request); response.Code != http.StatusOK {
		t.Fatalf("status = %d %s", response.Code, response.Body.String())
	}
	calls, project, user := f.gateway.take()
	if calls != 1 || project != codingProject(codingProjectA).String() || user != person {
		t.Fatalf("gateway saw %d calls, project %q user %q; want 1, %s, %s", calls, project, user, codingProject(codingProjectA), person)
	}

	// A project the person does not belong to is never the project of the call.
	f.exec(`INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success) VALUES ('00000000-0000-0000-0000-000000000009', 'project_9', '00000000-0000-0000-0000-000000000001', '{}', true)`)
	other := probe{method: http.MethodPost, path: "/llm/v1/chat/completions", headers: map[string]string{"X-Project-Id": "9"}, body: `{"model":"m"}`}
	f.send(bearer(token), other)
	if _, project, _ := f.gateway.take(); project != codingProject(codingProjectA).String() {
		t.Fatalf("the gateway was told project %q, want the project of the sign-in", project)
	}

	// The same call with a personal access token reaches the same project as
	// the same person.
	pat, _ := f.pat("identity", "none")
	f.send(bearer(pat), request)
	if calls, project, user := f.gateway.take(); calls != 1 || project != codingProject(codingProjectA).String() || user != person {
		t.Fatalf("personal access token: %d calls, project %q user %q", calls, project, user)
	}
}

// The token is read at the edge and goes no further: no header of the call to
// the gateway holds it.
func TestTheTokenNeverReachesTheGateway(t *testing.T) {
	f := newCodingRig(t, true)
	token := f.coding(adminMCPOrigin+"/llm", "llm.invoke")
	f.gateway.keepHeaders = true
	f.send(bearer(token), probe{method: http.MethodPost, path: "/llm/v1/chat/completions", headers: projectHeader(), body: `{"model":"m"}`})
	headers := f.gateway.lastHeaders()
	if headers == "" {
		t.Fatal("the gateway was not reached")
	}
	if strings.Contains(headers, token) || strings.Contains(strings.ToLower(headers), "authorization") {
		t.Fatalf("the gateway received a credential: %s", headers)
	}
}
