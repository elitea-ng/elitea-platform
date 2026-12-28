package mcp

// The scopes of an `mcp` session at the project MCP server (ADR-0064
// Amendment 2, A2.3): the listing shows only what the scopes cover, a call to
// anything else is 403 insufficient_scope naming the scope, and every other
// credential sees and calls what it always did.

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

func scopeFixtureTools() *funcSource {
	return staticSource(
		Tool{Name: "researcher", Description: "an agent", InputSchema: map[string]any{"type": "object"},
			applicationID: objectids.ApplicationIDFromTestNumber(3), applicationVersionID: objectids.ApplicationVersionIDFromTestNumber(4)},
		Tool{Name: "reader", Description: "a toolkit tool", InputSchema: map[string]any{"type": "object"},
			toolkitID: objectids.ToolkitIDFromTestNumber(5), toolkitToolName: "read"},
	)
}

func callAs(t *testing.T, user *auth.User, body string) *httptest.ResponseRecorder {
	t.Helper()
	router := newTestRouter(newTestHandler(t, scopeFixtureTools()))
	request := httptest.NewRequest(http.MethodPost, "/app/00000000-0000-0000-0000-000000000007/mcp", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if user != nil {
		request = request.WithContext(auth.ContextWithAuthenticatedUser(request.Context(), *user, auth.AuthenticationSourceToken))
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func codingUser(scopes ...string) *auth.User {
	return &auth.User{ID: "00000000-0000-0000-0000-000000000009", UserID: "00000000-0000-0000-0000-000000000009", CredentialKind: auth.CredentialKindMCP, NativeClientID: "coding.client", CredentialScopes: scopes}
}

const listBody = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

func listedNames(t *testing.T, recorder *httptest.ResponseRecorder) []string {
	t.Helper()
	var names []string
	for _, tool := range resultOf(t, recorder)["tools"].([]any) {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	return names
}

func TestTheListingIsCutToTheScopesOfAnMCPSession(t *testing.T) {
	for name, tc := range map[string]struct {
		user *auth.User
		want []string
	}{
		"a personal access token sees everything": {user: &auth.User{ID: "00000000-0000-0000-0000-000000000009", UserID: "00000000-0000-0000-0000-000000000009", CredentialKind: auth.CredentialKindToken}, want: []string{"reader", "researcher"}},
		"no principal at all sees everything":     {user: nil, want: []string{"reader", "researcher"}},
		"tools only":                              {user: codingUser(nativeauth.ScopeProjectMCPTools), want: []string{"reader"}},
		"agents only":                             {user: codingUser(nativeauth.ScopeProjectMCPAgents), want: []string{"researcher"}},
		"both":                                    {user: codingUser(nativeauth.ScopeProjectMCPTools, nativeauth.ScopeProjectMCPAgents), want: []string{"reader", "researcher"}},
		"no scope":                                {user: codingUser(), want: nil},
		"the model scope":                         {user: codingUser(nativeauth.ScopeModelInvoke), want: nil},
	} {
		t.Run(name, func(t *testing.T) {
			got := listedNames(t, callAs(t, tc.user, listBody))
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("listed %v, want %v", got, tc.want)
			}
		})
	}
}

func TestACallOutsideTheScopesIsA403NamingTheScope(t *testing.T) {
	call := func(name string) string {
		return `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"` + name + `","arguments":{"task":"x"}}}`
	}
	for name, tc := range map[string]struct {
		user  *auth.User
		tool  string
		scope string
	}{
		"an agent with the tools scope":   {codingUser(nativeauth.ScopeProjectMCPTools), "researcher", nativeauth.ScopeProjectMCPAgents},
		"a tool with the agents scope":    {codingUser(nativeauth.ScopeProjectMCPAgents), "reader", nativeauth.ScopeProjectMCPTools},
		"an agent with no scope":          {codingUser(), "researcher", nativeauth.ScopeProjectMCPAgents},
		"a tool with no scope":            {codingUser(), "reader", nativeauth.ScopeProjectMCPTools},
		"a tool with the model scope":     {codingUser(nativeauth.ScopeModelInvoke), "reader", nativeauth.ScopeProjectMCPTools},
		"a tool with an admin area scope": {codingUser("admin:people_access:read"), "reader", nativeauth.ScopeProjectMCPTools},
	} {
		t.Run(name, func(t *testing.T) {
			recorder := callAs(t, tc.user, call(tc.tool))
			if recorder.Code != http.StatusForbidden {
				t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
			}
			want := `Bearer error="insufficient_scope", scope="` + tc.scope + `"`
			if got := recorder.Header().Get("WWW-Authenticate"); got != want {
				t.Fatalf("WWW-Authenticate = %q, want %q", got, want)
			}
		})
	}
}

// A scope never adds: with the right scope the call goes on to the checks the
// tool already has, and a name that is no tool is the unknown tool it always
// was, not a scope answer.
func TestTheRightScopeLeavesTheCallToTheToolsOwnChecks(t *testing.T) {
	recorder := callAs(t, codingUser(nativeauth.ScopeProjectMCPTools),
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"nothing","arguments":{}}}`)
	if recorder.Code != http.StatusOK || errorOf(t, recorder)["message"] != "unknown tool: nothing" {
		t.Fatalf("answer = %d %s", recorder.Code, recorder.Body.String())
	}
	recorder = callAs(t, codingUser(nativeauth.ScopeProjectMCPTools),
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"reader","arguments":{}}}`)
	if recorder.Code == http.StatusForbidden {
		t.Fatalf("the scope the tool needs was refused: %s", recorder.Body.String())
	}
}

// The two fixed tools that start a run need the agents scope, as an agent does.
func TestToolsThatStartARunNeedTheAgentsScope(t *testing.T) {
	for name, tool := range map[string]Tool{
		"run a pipeline": {internalBuilderOperation: internalBuilderRunPipeline},
		"send a message": {internalChatOperation: internalChatSend},
		"an agent":       {applicationID: objectids.ApplicationIDFromTestNumber(1), applicationVersionID: objectids.ApplicationVersionIDFromTestNumber(1)},
	} {
		if got := neededScope(tool); got != nativeauth.ScopeProjectMCPAgents {
			t.Errorf("%s needs %q", name, got)
		}
	}
	if got := neededScope(Tool{}); got != nativeauth.ScopeProjectMCPTools {
		t.Errorf("a plain tool needs %q", got)
	}
}
