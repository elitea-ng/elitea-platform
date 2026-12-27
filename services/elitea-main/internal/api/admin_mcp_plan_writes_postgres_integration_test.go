package api

// The console routes that the steps of plan_onboard_team, plan_toolkit_access
// and plan_add_llm_provider call, through the finished router and over
// PostgreSQL (ADR-0064 decision 3; stories M1.6 to M1.8, issues 3825 to 3827):
// the in-process caller reaches each declared route as the person, every gate of
// the route runs, the reason of the step is forwarded, and the facts the plans
// read are the rows the routes write.

import (
	"context"
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/consolemode"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
)

const e2eSecretKey = "sk-e2e-0123456789-never-stored-in-clear"

type writesE2E struct {
	*adminMCPFixture
	caller routerCaller
	agent  auth.User
	reason adminaccess.ReasonInput
}

func newWritesE2E(t *testing.T, permissions ...string) *writesE2E {
	t.Helper()
	// The shared project the global providers are published into: the tenant that the
	// fixture's database already has. The router reads it when it is built.
	t.Setenv("ELITEA_AI_PROJECT_ID", objectids.ProjectIDFromTestNumber(2).String())
	f := newAdminMCPFixture(t)
	f.enableWrites()
	f.grant(f.person, "plan-writes-manager", permissions...)
	e := &writesE2E{
		adminMCPFixture: f, caller: newRouterCaller(f.router),
		reason: adminaccess.ReasonInput{Code: "other", Text: "an end to end test"},
	}
	e.agent = e.agentOf(f.person)
	return e
}

// agentOf is the principal the step runner builds for a person of an mcp token.
func (e *writesE2E) agentOf(person objectids.UserID) auth.User {
	e.t.Helper()
	e.session(adminMCPSession{resource: adminMCPResource, person: person, scopes: []string{adminReadScope()}})
	anchor := e.text(`SELECT id::text FROM public.auth_core__token WHERE user_id = $1 ORDER BY id DESC LIMIT 1`, person)
	var scopes []string
	for _, permission := range permissionsOfDecls() {
		row, _ := adminaccess.Lookup(permission)
		scopes = append(scopes, adminaccess.AgentScopeName(row.Area, adminaccess.ScopeRead), adminaccess.AgentScopeName(row.Area, adminaccess.ScopeWrite))
	}
	user, err := steprunner.Person{
		Scopes: scopes, UserID: person, Email: "agent-admin@autotest.local", Kind: auth.CredentialKindMCP, TokenID: anchor, ClientID: adminMCPClientID,
	}.User()
	if err != nil {
		e.t.Fatal(err)
	}
	return user
}

func (e *writesE2E) call(method, route string, path map[string]string, body any) (int, string) {
	e.t.Helper()
	var raw json.RawMessage
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	reply, err := e.caller.Call(context.Background(), adminmcp.RouteCall{User: e.agent, Method: method, Route: route, Path: path, Body: raw, Reason: e.reason})
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, route, err)
	}
	return reply.Status, string(reply.Body)
}

func permissionsOfDecls() []string {
	var all []string
	for _, decl := range adminmcp.WriteDecls() {
		for _, entry := range decl.Entries {
			// The sections no tool changes are declared, because the tool reaches
			// their route; the person of the journeys does not hold their
			// permissions (the break-glass policy, the global administrator's).
			if section, _, _ := strings.Cut(entry.Name, ":"); decl.Tool == adminmcp.ToolPlanConfigSection &&
				adminmcp.RefusedSection(section, adminmcp.SectionEntries(section)) {
				continue
			}
			if row, ok := adminaccess.ActionTable().Lookup(entry.Method, entry.Pattern, entry.Name); ok && !slices.Contains(all, row.Permission) {
				all = append(all, row.Permission)
			}
		}
	}
	return all
}

// The caller serves a declared route only.
func TestTheRouteCallerRefusesARouteNoToolDeclares(t *testing.T) {
	e := newWritesE2E(t, permissionsOfDecls()...)
	_, err := e.caller.Call(context.Background(), adminmcp.RouteCall{
		User: e.agent, Method: http.MethodDelete, Route: "/api/v2/console/gateway/providers/{configID}", Path: map[string]string{"configID": "x"},
	})
	if err == nil {
		t.Fatal("an undeclared route was served")
	}
}

// Onboarding: the project, then its members, by the console's own routes.
func TestOnboardRoutesCreateAProjectAndAddMembersAsThePerson(t *testing.T) {
	e := newWritesE2E(t, permissionsOfDecls()...)
	status, body := e.call(http.MethodPost, createProjectRoute(), map[string]string{"mode": consolemode.URLModeAdministration}, map[string]string{"name": "e2e team"})
	if status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("create: %d %s", status, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(body), &created)
	facts := newPlanFacts(e.pool)
	id, found, err := facts.ProjectByName(t.Context(), "e2e team")
	if err != nil || !found || id.String() != created.ID {
		t.Fatalf("the facts do not find the project: %v %v %s", err, found, created.ID)
	}
	roleRows, err := facts.Roles(t.Context(), id)
	if err != nil || len(roleRows) == 0 {
		t.Fatalf("roles %v %v", roleRows, err)
	}
	var roles []string
	for _, role := range roleRows {
		roles = append(roles, role.Name)
	}
	status, body = e.call(http.MethodPost, "/api/v2/console/users/console/{projectID}", map[string]string{"projectID": id.String()},
		map[string]any{"emails": []string{"new.member@example.org"}, "roles": []string{roles[0]}})
	if status/100 != 2 {
		t.Fatalf("members: %d %s", status, body)
	}
	joined, err := facts.Members(t.Context(), id, []string{"new.member@example.org"})
	if err != nil || len(joined) != 1 {
		t.Fatalf("members after: %v %v", joined, err)
	}
	// The same address again: the facts see it, so a plan made now would refuse.
	if again, _ := facts.Members(t.Context(), id, []string{"new.member@example.org", "other@example.org"}); len(again) != 1 {
		t.Fatalf("%v", again)
	}
}

func createProjectRoute() string { return "/api/v2/projects/project/{mode}" }

// Toolkit access: a type's policy, a server entry; the facts read what was written.
func TestToolkitAccessRoutesWriteTheRowsThePlanReads(t *testing.T) {
	e := newWritesE2E(t, permissionsOfDecls()...)
	facts := newPlanFacts(e.pool)
	status, body := e.call(http.MethodPut, "/api/v2/console/toolkit_types/console/{type}", map[string]string{"type": "jira"},
		map[string]string{"availability": "restricted", "reason": "pilot"})
	if status/100 != 2 {
		t.Fatalf("type: %d %s", status, body)
	}
	if got, _ := facts.ToolkitPolicy(t.Context(), "jira"); got != "restricted" {
		t.Fatalf("policy %q", got)
	}
	status, body = e.call(http.MethodPut, "/api/v2/console/mcp_prebuilt_servers/console/{key}", map[string]string{"key": "docs"},
		map[string]any{"display_name": "Docs", "url": "https://docs.example.org/mcp", "enabled": true, "transport": "http"})
	if status/100 != 2 {
		t.Fatalf("server: %d %s", status, body)
	}
	state, found, err := facts.Server(t.Context(), "docs")
	if err != nil || !found || state.ServerURL != "https://docs.example.org/mcp" || !state.Enabled {
		t.Fatalf("%+v %v %v", state, found, err)
	}
	if _, err := mcpregistry.NewPrebuiltStore(e.pool).Lookup(t.Context(), "docs"); err != nil {
		t.Fatal(err)
	}
}

// V14: a person who holds the catalogue permission and no permission of the
// vault creates the provider with a key; the route seals the key, and nothing
// the plan reads holds it.
func TestAProviderIsCreatedWithAKeyByAPersonWithoutTheVaultPermission(t *testing.T) {
	e := newWritesE2E(t, adminaccess.LLMCatalogueManage)
	// The critical route of the provider is the console person's, with the recent
	// sign-in the step runner admitted (an mcp person has it only with the approval
	// of a plan: see the approval tests); the vault rule is the route's either way.
	status, body := e.consoleCall(e.person, http.MethodPost, "/api/v2/console/gateway/providers", map[string]any{
		"elitea_title": "e2e vllm", "type": "vllm", "data": map[string]any{"api_base": "https://llm.example.org/v1", "api_key": e2eSecretKey},
	})
	if status/100 != 2 {
		t.Fatalf("provider: %d %s", status, body)
	}
	if strings.Contains(body, e2eSecretKey) {
		t.Fatal("the route echoed the key")
	}
	facts := newPlanFacts(e.pool)
	if _, found, err := facts.ProviderOf(t.Context(), "e2e vllm"); err != nil || !found {
		t.Fatalf("the facts do not find the provider: %v %v", found, err)
	}
	schema, _ := facts.schema()
	var stored string
	if err := e.pool.QueryRow(t.Context(), `SELECT data::text FROM `+schema+`.configuration WHERE elitea_title = 'e2e vllm'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, e2eSecretKey) {
		t.Fatalf("the key is stored in the clear: %s", stored)
	}
	// The model, its price and the default, by their routes; the facts read them.
	status, body = e.call(http.MethodPost, "/api/v2/console/gateway/platform_models", nil, map[string]any{
		"elitea_title": "e2e-chat", "type": "llm_model",
		"data": map[string]any{"name": "qwen-27b", "ai_credentials": map[string]string{"elitea_title": "e2e vllm"}, "context_window": 32768},
	})
	if status/100 != 2 {
		t.Fatalf("model: %d %s", status, body)
	}
	if _, taken, err := facts.ModelOf(t.Context(), "e2e-chat"); err != nil || !taken {
		t.Fatalf("the facts do not see the model: %v %v", taken, err)
	}
	status, body = e.call(http.MethodPut, "/api/v2/console/gateway/models", nil, map[string]any{
		"provider": "vllm", "model_name": "qwen-27b", "input_cost_per_1m_tokens": 0.5, "output_cost_per_1m_tokens": 1.5,
	})
	if status/100 != 2 {
		t.Fatalf("price: %d %s", status, body)
	}
	if price, err := facts.ModelPrice(t.Context(), "vllm", "qwen-27b"); err != nil || !price.Found || !price.Overridden ||
		!strings.HasPrefix(price.Columns[0], "0.5") {
		t.Fatalf("the facts do not see the price: %+v %v", price, err)
	}
	// A person without the permission is refused by the route's own gate.
	if status, _ := e.consoleCall(e.user("nobody@autotest.local"), http.MethodPost, "/api/v2/console/gateway/providers", map[string]any{
		"elitea_title": "e2e refused", "type": "vllm", "data": map[string]any{"api_base": "https://llm.example.org/v1"},
	}); status != http.StatusForbidden {
		t.Fatalf("a person without the permission got %d", status)
	}
}

// consoleCall is the provider step of a console person: a Session credential with
// the recent sign-in the step runner decided.
func (e *writesE2E) consoleCall(person objectids.UserID, method, route string, body any) (int, string) {
	e.t.Helper()
	user, err := steprunner.Person{UserID: person, Email: "agent-admin@autotest.local", Kind: auth.CredentialKindSession, BrowserSessionRef: 1}.User()
	if err != nil {
		e.t.Fatal(err)
	}
	raw, _ := json.Marshal(body)
	reply, err := e.caller.Call(e.t.Context(), adminmcp.RouteCall{User: user, Method: method, Route: route, Body: raw, Reason: e.reason, SignedInRecently: true})
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, route, err)
	}
	return reply.Status, string(reply.Body)
}

// A person of the console (a Session or a Form credential) applies the provider
// plan: the critical route asks for a recent sign-in of the browser session, which
// an in-process call has none of, so the step runner's decision (it admitted the
// step with the person's own request) is what the route is given. Without it the
// route stays refused. This is through the finished router.
func TestAConsolePersonsProviderStepNeedsTheRecentSignIn(t *testing.T) {
	e := newWritesE2E(t, adminaccess.LLMCatalogueManage)
	for i, kind := range []auth.CredentialKind{auth.CredentialKindSession, auth.CredentialKindForm} {
		person, err := steprunner.Person{
			UserID: e.person, Email: "agent-admin@autotest.local", Kind: kind, BrowserSessionRef: 1,
		}.User()
		if err != nil {
			t.Fatal(err)
		}
		call := func(recent bool, title string) int {
			reply, err := e.caller.Call(t.Context(), adminmcp.RouteCall{
				User: person, Method: http.MethodPost, Route: "/api/v2/console/gateway/providers", Reason: e.reason, SignedInRecently: recent,
				Body: []byte(`{"elitea_title":"` + title + `","type":"vllm","data":{"api_base":"https://llm.example.org/v1"}}`),
			})
			if err != nil {
				t.Fatal(err)
			}
			if !recent && !strings.Contains(string(reply.Body), "reauth") {
				t.Errorf("%s: the refusal is not the sign-in's: %s", kind, reply.Body)
			}
			return reply.Status
		}
		if status := call(false, "console not recent "+string(kind)); status != http.StatusUnauthorized {
			t.Errorf("%s without a recent sign-in: %d", kind, status)
		}
		if status := call(true, "console recent "+string(kind)); status/100 != 2 {
			t.Errorf("%s with the runner's decision: %d (%d)", kind, status, i)
		}
	}
	// A token credential gets nothing from the decision: it is not a console person.
	// The route is critical, and an mcp person has the approval of a plan or nothing:
	// the route's own gate refuses a call without it (see the approval tests).
	if status, body := e.call(http.MethodPost, "/api/v2/console/gateway/providers", nil, map[string]any{
		"elitea_title": "mcp person", "type": "vllm", "data": map[string]any{"api_base": "https://llm.example.org/v1"},
	}); status != http.StatusForbidden || !strings.Contains(body, adminaccess.CodeTokenCriticalAction) {
		t.Errorf("an mcp person without the approval of a plan: %d %s", status, body)
	}
}
