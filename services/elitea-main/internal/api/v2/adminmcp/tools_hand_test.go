package adminmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	v2adminconsole "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

type handRoles struct{ held []v2adminconsole.Role }

func (h handRoles) HeldRoles(context.Context, objectids.UserID) ([]v2adminconsole.Role, error) {
	return h.held, nil
}
func (h handRoles) GrantingRoles(context.Context, []string) ([]v2adminconsole.GrantingRole, error) {
	return nil, nil
}

type handAudit struct {
	mu     sync.Mutex
	events []audit.Event
}

func (a *handAudit) Record(_ context.Context, e audit.Event) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, e)
}

type handSource struct {
	row       RefusalRow
	found     bool
	asked     []bool
	askedFor  []objectids.UserID
	requested []string
}

func (s *handSource) Refusal(_ context.Context, requestID string, person objectids.UserID, ownerOnly bool) (RefusalRow, bool, error) {
	s.requested = append(s.requested, requestID)
	s.asked = append(s.asked, ownerOnly)
	s.askedFor = append(s.askedFor, person)
	return s.row, s.found, nil
}

type handRig struct {
	resolution auth.PermissionResolution
	roles      handRoles
	audit      *handAudit
	source     *handSource
	elevated   bool
	reads      int
	console    *v2adminconsole.Handler
	tools      []Tool
	runner     *steprunner.Runner
}

const handRequestID = "4bf92f3577b34da6a3ce929d0e0e4736"

func newHandRig() *handRig {
	r := &handRig{
		resolution: auth.PermissionResolution{
			UserID: objectids.UserIDFromTestNumber(7), Permissions: []string{adminaccess.AdminAuthUsers, adminaccess.AccessRolesView}, Roles: []string{"user_admin"},
		},
		roles:  handRoles{held: []v2adminconsole.Role{{Name: "user_admin"}}},
		audit:  &handAudit{},
		source: &handSource{found: true},
		reads:  100,
	}
	resolver := resolverFunc(func() auth.PermissionResolution { return r.resolution })
	r.console = v2adminconsole.NewHandler(resolver, r.roles, nil)
	r.runner = steprunner.New(steprunner.Config{
		Resolver: resolver, Audit: r.audit,
		Elevation:    func(context.Context, objectids.UserID, time.Time) (bool, error) { return r.elevated, nil },
		ReadsPerHour: func(context.Context) int { return r.reads },
	})
	r.tools = HandTools(HandDeps{
		Runner: r.runner,
		Document: func(ctx context.Context, user auth.User) (any, error) {
			return r.console.Document(ctx, user)
		},
		Refusals: r.source,
		RoleNames: func(context.Context, []string) ([]string, error) {
			return []string{"user_admin", "security_auditor"}, nil
		},
	})
	return r
}

type resolverFunc func() auth.PermissionResolution

func (f resolverFunc) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	return f(), nil
}

func (r *handRig) tool(t *testing.T, name string) Tool {
	t.Helper()
	for _, tool := range r.tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("no tool %s", name)
	return Tool{}
}

func (r *handRig) config(t *testing.T) Config {
	t.Helper()
	cfg, _ := testConfig(t, r.tools...)
	cfg.Authenticator = fakeAuthenticator{user: person(adminaccess.AgentScopeName(adminaccess.Areas()[0], adminaccess.ScopeRead))}
	return cfg
}

func handCall(name, arguments string) (string, map[string]string) {
	body, headers := modern("tools/call", `"name":"`+name+`","arguments":`+arguments)
	headers["Mcp-Name"] = name
	return body, headers
}

// The `capabilities` tool answers the document of GET /api/v2/console/capabilities,
// byte for byte, for the same caller.
func TestCapabilitiesEqualsTheConsoleDocumentOfTheSameCaller(t *testing.T) {
	r := newHandRig()
	user := person(adminaccess.AgentScopeName(adminaccess.Areas()[0], adminaccess.ScopeRead))
	user.UserID, user.ID = "00000000-0000-0000-0000-000000000007", "7"

	got, err := r.tool(t, ToolCapabilities).Run(context.Background(), user, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Both sides as generic JSON, so that the order of the members is not
	// what is compared.
	encodedTool, _ := json.Marshal(got)
	var generic any
	if err := json.Unmarshal(encodedTool, &generic); err != nil {
		t.Fatal(err)
	}
	toolJSON, _ := json.Marshal(generic)

	request := httptest.NewRequest(http.MethodGet, "/console", nil).WithContext(auth.ContextWithUser(context.Background(), user))
	recorder := httptest.NewRecorder()
	r.console.Console(recorder, request)
	var rest any
	if err := json.Unmarshal(recorder.Body.Bytes(), &rest); err != nil {
		t.Fatal(err)
	}
	restJSON, _ := json.Marshal(rest)
	if !bytes.Equal(toolJSON, restJSON) {
		t.Fatalf("capabilities differs from the console document\n tool: %s\n rest: %s", toolJSON, restJSON)
	}
	if !strings.Contains(string(toolJSON), `"areas":[{`) || !strings.Contains(string(toolJSON), "user_admin") {
		t.Fatalf("the document is empty: %s", toolJSON)
	}
	// A caller who holds nothing gets the empty document of the REST route,
	// not an error (and the runner refuses the person before it).
	r.resolution.Permissions = nil
	if _, err := r.tool(t, ToolCapabilities).Run(context.Background(), user, nil); err == nil {
		t.Fatal("a person with no administration set was given a tool")
	}
}

// explain_refusal reads the caller's own rows, another person's only for a
// holder of models.admin.audit_trail.view, and names roles, not people.
func TestExplainRefusalScopesItsRowsAndNamesRolesNotPeople(t *testing.T) {
	r := newHandRig()
	r.source.row = RefusalRow{
		At: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC), Status: 403, Method: http.MethodPost,
		Route: adminaccess.AuthUsersActionPattern, EntityType: steprunner.EntityTypeRefusal,
		EntityName: "admin.permission_not_held", Tool: "plan_x",
	}
	user := person(adminaccess.AgentScopeName(adminaccess.Areas()[0], adminaccess.ScopeRead))
	user.Email = "caller@autotest.local"
	arguments := json.RawMessage(`{"request_id":"` + handRequestID + `"}`)

	got, err := r.tool(t, ToolExplainRefusal).Run(context.Background(), user, arguments)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.source.asked, []bool{true}) || r.source.askedFor[0] != objectids.UserIDFromTestNumber(7) || r.source.requested[0] != handRequestID {
		t.Fatalf("an ordinary caller asked for ownerOnly=%v person=%v", r.source.asked, r.source.askedFor)
	}
	encoded, _ := json.Marshal(got)
	for _, want := range []string{`"code":"admin.permission_not_held"`, `"roles":["user_admin","security_auditor"]`,
		`"permissions":["admin.auth.users"]`, `"admin:people_access:write"`, `"request_id":"` + handRequestID + `"`} {
		if !strings.Contains(string(encoded), want) {
			t.Errorf("the explanation lacks %s: %s", want, encoded)
		}
	}
	for _, person := range []string{"caller@autotest.local", `"user_id"`, "email"} {
		if strings.Contains(string(encoded), person) {
			t.Errorf("the explanation names a person (%s): %s", person, encoded)
		}
	}

	// A holder of the audit trail permission reads any row.
	r.resolution.Permissions = append(r.resolution.Permissions, adminaccess.ModelsAdminAuditTrailView)
	if _, err := r.tool(t, ToolExplainRefusal).Run(context.Background(), user, arguments); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.source.asked, []bool{true, false}) {
		t.Fatalf("a holder of the audit trail permission asked ownerOnly=%v", r.source.asked)
	}
}

func TestExplainRefusalAnswersNoRowAndBadArgumentsAsToolErrorsAndAuditsThem(t *testing.T) {
	r := newHandRig()
	r.source.found = false
	user := person(adminaccess.AgentScopeName(adminaccess.Areas()[0], adminaccess.ScopeRead))
	explain := r.tool(t, ToolExplainRefusal)

	_, err := explain.Run(context.Background(), user, json.RawMessage(`{"request_id":"`+handRequestID+`"}`))
	if _, ok := toolFailure(err); !ok {
		t.Fatalf("no row: %v", err)
	}
	for _, bad := range []string{`{}`, `{"request_id":"nope"}`, `{"request_id":"4BF92F3577B34DA6A3CE929D0E0E4736"}`, `[]`} {
		_, err := explain.Run(context.Background(), user, json.RawMessage(bad))
		if result, ok := toolFailure(err); !ok || result["isError"] != true {
			t.Fatalf("%s: %v", bad, err)
		}
	}
	if len(r.audit.events) != 5 {
		t.Fatalf("%d audit rows for 5 calls", len(r.audit.events))
	}
	if len(r.source.requested) != 1 {
		t.Fatal("a bad request id reached the audit reader")
	}
}

// Under an active elevation the endpoint lets one call through: whoami, which
// says why the others are refused. Every other call is refused with 403.
func TestWhoamiIsTheOneCallOfAnElevatedPerson(t *testing.T) {
	r := newHandRig()
	r.elevated = true
	cfg := r.config(t)
	cfg.Admit = func(context.Context, nativeauth.ResourcePerson) error { return nativeauth.ErrElevationActive }
	sink := &recorder{}

	body, headers := handCall(ToolWhoami, `{}`)
	response := post(cfg, sink, body, headers)
	answered := decode(t, response)
	if response.Code != http.StatusOK || answered.Result == nil || answered.Result["isError"] == true {
		t.Fatalf("whoami under an elevation: %d %s", response.Code, response.Body.String())
	}
	structured, _ := answered.Result["structuredContent"].(map[string]any)
	elevation, _ := structured["elevation"].(map[string]any)
	if elevation["active"] != true || elevation["calls_refused"] != true || elevation["why"] == "" || structured["credential_kind"] != "mcp" {
		t.Fatalf("whoami says %v", structured)
	}

	for _, other := range []string{ToolCapabilities, ToolExplainRefusal} {
		body, headers := handCall(other, `{}`)
		response := post(cfg, sink, body, headers)
		var refusal struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &refusal)
		if response.Code != http.StatusForbidden || refusal.Code != "admin_mcp.elevation_active" {
			t.Fatalf("%s under an elevation: %d %s", other, response.Code, response.Body.String())
		}
	}
	// A call to whoami hidden in another shape is not the exception.
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"whoami"}}`,
		`[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whoami"}}]`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"Whoami"}}`,
		`not json`,
	} {
		if response := post(cfg, sink, body, nil); response.Code != http.StatusForbidden {
			t.Fatalf("%s: %d %s", body, response.Code, response.Body.String())
		}
	}
	// Even if the endpoint's check were skipped, the runner asks again.
	cfg.Admit = func(context.Context, nativeauth.ResourcePerson) error { return nil }
	body, headers = handCall(ToolCapabilities, `{}`)
	response = post(cfg, sink, body, headers)
	answered = decode(t, response)
	if answered.Result == nil || answered.Result["isError"] != true ||
		!strings.Contains(answered.Result["content"].([]any)[0].(map[string]any)["text"].(string), "admin_mcp.elevation_active") {
		t.Fatalf("the runner let an elevated person through: %s", response.Body.String())
	}
}

func TestTheReadLimitAnswersAToolErrorWithTheTimeToWait(t *testing.T) {
	r := newHandRig()
	r.reads = 1
	cfg := r.config(t)
	body, headers := handCall(ToolWhoami, `{}`)
	if first := decode(t, post(cfg, &recorder{}, body, headers)); first.Result["isError"] == true {
		t.Fatalf("the first read: %v", first.Result)
	}
	second := decode(t, post(cfg, &recorder{}, body, headers)).Result
	structured, _ := second["structuredContent"].(map[string]any)
	if second["isError"] != true || structured["code"] != "admin_mcp.read_rate_limited" ||
		structured["retry_after_seconds"] == nil || structured["request_id"] == "" || structured["message"] == "" {
		t.Fatalf("the limited read: %v", second)
	}
}

func TestTheHandWrittenToolsAreOpenToAnyScopeAndHiddenFromAPersonWithNoAccess(t *testing.T) {
	r := newHandRig()
	list, headers := modern("tools/list", "")
	names := func(cfg Config) []string {
		var out []string
		tools, _ := decode(t, post(cfg, &recorder{}, list, headers)).Result["tools"].([]any)
		for _, tool := range tools {
			out = append(out, tool.(map[string]any)["name"].(string))
		}
		return out
	}
	cfg := r.config(t)
	if got := names(cfg); !slices.Equal(got, []string{ToolCapabilities, ToolExplainRefusal, ToolWhoami}) {
		t.Fatalf("listed %v", got)
	}
	cfg.Authenticator = fakeAuthenticator{user: person()}
	if got := names(cfg); len(got) != 0 {
		t.Fatalf("a session with no scope lists %v", got)
	}
	cfg = r.config(t)
	cfg.ToolAccess = func(context.Context, auth.User) bool { return false }
	if got := names(cfg); len(got) != 0 {
		t.Fatalf("a person with no administration set lists %v", got)
	}
	// A call without a scope is refused at the endpoint.
	cfg = r.config(t)
	cfg.Authenticator = fakeAuthenticator{user: person()}
	body, headers := handCall(ToolWhoami, `{}`)
	if response := post(cfg, &recorder{}, body, headers); response.Code != http.StatusForbidden {
		t.Fatalf("a call without a scope: %d", response.Code)
	}
}

func TestAToolOpenToAnyScopeNamesNoMinimumScope(t *testing.T) {
	r := newHandRig()
	tool := r.tool(t, ToolWhoami)
	tool.Scope = "admin:security:read"
	if _, err := NewTools(tool); err == nil {
		t.Fatal("a tool with both AnyScope and a scope was accepted")
	}
}

// Every refusal the runner decides is an access.agent_admin_refused signal
// with its reason, through the endpoint.
func TestARefusedToolStepRaisesTheRefusalSignal(t *testing.T) {
	r := newHandRig()
	r.resolution.Permissions = nil
	cfg := r.config(t)
	sink := &recorder{}
	body, headers := handCall(ToolCapabilities, `{}`)
	post(cfg, sink, body, headers)
	if len(r.audit.events) != 1 || !r.audit.events[0].IsError || r.audit.events[0].Tool != ToolCapabilities {
		t.Fatalf("audit rows = %+v", r.audit.events)
	}
	if len(sink.refusals) != 1 || sink.refusals[0].Kind != accesssignal.KindAgentAdminRefused ||
		sink.refusals[0].Reason != steprunner.ReasonNoAccess || sink.refusals[0].EntityID != "test.agent" {
		t.Fatalf("signals = %+v", sink.refusals)
	}
}
