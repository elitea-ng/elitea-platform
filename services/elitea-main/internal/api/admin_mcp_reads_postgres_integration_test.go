package api

// The grouped read tools through the production router against a real database
// (ADR-0064 decisions 3 and 7; story M0.6, issue 3815; CI tests 1, 7, 8).
//
// The person holds real roles, the client holds a real session row, and every
// read goes through the step runner and then through the REAL handler and gate
// of its GET route, so the answers are the console's own, cut to the
// projection. The seeded addresses are searched for in the raw answer.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
)

const (
	seedOtherEmail = "nina.seed-reader@leak-check.test"
	seedNoteEmail  = "dpo.contact@leak-check.test"
	seedAddress    = "198.51.100.23"
)

func (f *adminMCPFixture) allowPersonalDataForExternalClients(on bool) {
	f.t.Helper()
	value := "false"
	if on {
		value = "true"
	}
	f.exec(`DELETE FROM centry.platform_config WHERE section = $1 AND key = $2`, agenticadmin.Section, agenticadmin.KeyPersonalDataExternal)
	f.exec(`INSERT INTO centry.platform_config (section, key, value, updated_at)
		VALUES ($1, $2, $3::jsonb, now() AT TIME ZONE 'UTC')`, agenticadmin.Section, agenticadmin.KeyPersonalDataExternal, value)
	f.settle()
}

func (f *adminMCPFixture) readToken(scopes ...string) string {
	f.t.Helper()
	token, _ := f.session(adminMCPSession{resource: adminMCPResource, scopes: scopes})
	return token
}

func (f *adminMCPFixture) rawCall(token, tool, arguments string) string {
	f.t.Helper()
	response := f.do(adminMCPRequest{token: token, headers: map[string]string{"MCP-Protocol-Version": "2025-11-25"},
		body: `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + arguments + `}}`})
	if response.Code != http.StatusOK {
		f.t.Fatalf("%s: status %d: %s", tool, response.Code, response.Body.String())
	}
	return response.Body.String()
}

func TestReadToolsGoThroughTheRealRouteAndMinimisePersonalData(t *testing.T) {
	f := newAdminMCPFixture(t)
	recorder := f.withRecorder()
	f.grant(f.person, "reads_admin", adminaccess.AdminAuthUsers, adminaccess.AccessRolesView)
	// A person whose display name carries an address, and one whose name is
	// plain: both are in the user list the route answers.
	f.exec(`UPDATE public.auth_core__user SET name = $2 WHERE id = $1`, f.user(seedOtherEmail), "Nina "+seedNoteEmail+" from "+seedAddress)
	area := adminaccess.AgentScopeName(adminaccess.AreaPeopleAccess, adminaccess.ScopeRead)
	token := f.readToken(area, adminaccess.AgentScopePersonalData)
	f.allowPersonalDataForExternalClients(true)
	f.audit.take()

	// The list of tools names the read tools open to these scopes.
	listed := f.do(adminMCPRequest{token: token, headers: map[string]string{"MCP-Protocol-Version": "2025-11-25"},
		body: `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`}).Body.String()
	for _, name := range []string{"read_users", "read_access", "whoami"} {
		if !strings.Contains(listed, `"`+name+`"`) {
			t.Fatalf("%s is not listed: %s", name, listed)
		}
	}
	if strings.Contains(listed, "read_security") {
		t.Fatalf("a tool of an area the client has no scope for is listed: %s", listed)
	}

	// 1. A view of no personal data: the console's own answer, projected.
	answer := f.rawCall(token, "read_access", `{"view":"role_definitions"}`)
	if !strings.Contains(answer, `"view":"role_definitions"`) || strings.Contains(answer, `"isError":true`) {
		t.Fatalf("role_definitions: %s", answer)
	}

	// 2. The user list: no e-mail address and no IP address anywhere in the raw
	// answer, the free text of a name included.
	answer = f.rawCall(token, "read_users", `{"view":"accounts","limit":100}`)
	if strings.Contains(answer, `"isError":true`) || !strings.Contains(answer, "Nina") {
		t.Fatalf("accounts: %s", answer)
	}
	for _, seed := range []string{"agent-admin@autotest.local", seedOtherEmail, seedNoteEmail, seedAddress, "autotest.local", "leak-check"} {
		if strings.Contains(answer, seed) {
			t.Fatalf("the answer holds %q: %s", seed, answer)
		}
	}
	var structured struct {
		Result struct {
			Structured map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(answer), &structured); err != nil || structured.Result.Structured["personal_data"] != true {
		t.Fatalf("structured content: %v %s", err, answer)
	}
	// 3. Asked for explicitly, the e-mail fields come, and the free text still
	// has no address.
	answer = f.rawCall(token, "read_users", `{"view":"accounts","limit":100,"include":["email"]}`)
	if !strings.Contains(answer, seedOtherEmail) || strings.Contains(answer, seedNoteEmail) || strings.Contains(answer, seedAddress) {
		t.Fatalf("accounts with e-mail: %s", answer)
	}

	// One audit row per call, each with the tool, the view and the REST route
	// of the real GET, and no second row from the route's own audit.
	rows := f.toolRows(recorder)
	if len(rows) != 3 {
		t.Fatalf("%d audit rows for 3 calls: %+v", len(rows), rows)
	}
	for i, route := range []string{"/api/v2/console/access/role-definitions", "/api/v2/console/auth_users/{mode}", "/api/v2/console/auth_users/{mode}"} {
		if rows[i].Route != route || rows[i].Method != http.MethodGet || rows[i].Via != "mcp" || rows[i].IsError {
			t.Errorf("row %d = %+v", i, rows[i])
		}
	}
	// The person's e-mail address is in no audit row either.
	for _, row := range rows {
		if strings.Contains(row.Action+row.EntityName, "autotest.local") {
			t.Fatalf("an audit row holds an address: %+v", row)
		}
	}
}

func TestPersonalDataViewsNeedTheScopeAndTheSetting(t *testing.T) {
	f := newAdminMCPFixture(t)
	f.grant(f.person, "reads_admin", adminaccess.AdminAuthUsers)
	area := adminaccess.AgentScopeName(adminaccess.AreaPeopleAccess, adminaccess.ScopeRead)

	// No personal data scope: a tool whose every view is personal data is not
	// open at all (403, the scope the client lacks), and a mixed tool refuses
	// the view with its own code, reading nothing.
	response := f.do(adminMCPRequest{token: f.readToken(area), headers: map[string]string{"MCP-Protocol-Version": "2025-11-25"},
		body: `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read_users","arguments":{"view":"accounts"}}}`})
	if response.Code != http.StatusForbidden || strings.Contains(response.Body.String(), "agent-admin") {
		t.Fatalf("no scope: %d %s", response.Code, response.Body.String())
	}
	f.grant(f.person, "signals", adminaccess.SecuritySignalsView)
	mixed := f.readToken(adminaccess.AgentScopeName(adminaccess.AreaSecurity, adminaccess.ScopeRead))
	answer := f.rawCall(mixed, "read_security", `{"view":"signals"}`)
	if !strings.Contains(answer, string(faults.AdminMcpPersonalDataScopeMissing)) || !strings.Contains(answer, `"isError":true`) {
		t.Fatalf("a personal view without the scope: %s", answer)
	}
	// The scope, and the setting off (the default).
	token := f.readToken(area, adminaccess.AgentScopePersonalData)
	answer = f.rawCall(token, "read_users", `{"view":"accounts"}`)
	if !strings.Contains(answer, string(faults.AdminMcpPersonalDataExternalOff)) || !strings.Contains(answer, `"isError":true`) {
		t.Fatalf("setting off: %s", answer)
	}
	// Switched on, the same call reads.
	f.allowPersonalDataForExternalClients(true)
	answer = f.rawCall(token, "read_users", `{"view":"accounts"}`)
	if strings.Contains(answer, `"isError":true`) {
		t.Fatalf("setting on: %s", answer)
	}
}

// A person without any permission the client's scopes cover is refused by the
// step runner, and a call with arguments the schema refuses is a client error:
// neither reads anything.
func TestAReadWithoutTheRightsOrWithBadArgumentsReadsNothing(t *testing.T) {
	f := newAdminMCPFixture(t)
	recorder := f.withRecorder()
	token := f.readToken(adminaccess.AgentScopeName(adminaccess.AreaPeopleAccess, adminaccess.ScopeRead))
	f.audit.take()
	answer := f.rawCall(token, "read_access", `{"view":"role_definitions"}`)
	if !strings.Contains(answer, `"isError":true`) || !strings.Contains(answer, string(faults.AdminMcpNoAdministrationAccess)) {
		t.Fatalf("no permission: %s", answer)
	}
	f.grant(f.person, "roles_viewer", adminaccess.AccessRolesView)
	answer = f.rawCall(token, "read_access", `{"view":"role_definitions","password":"x"}`)
	if !strings.Contains(answer, string(faults.AdminMcpArgumentsInvalid)) {
		t.Fatalf("bad arguments: %s", answer)
	}
	// A view of the catalogue's other tool is not reachable by name.
	answer = f.rawCall(token, "read_access", `{"view":"accounts"}`)
	if !strings.Contains(answer, string(faults.AdminMcpArgumentsInvalid)) {
		t.Fatalf("a view of another tool: %s", answer)
	}
	rows := f.toolRows(recorder)
	if len(rows) != 3 || !rows[0].IsError || rows[1].Status != http.StatusBadRequest || rows[2].Status != http.StatusBadRequest {
		t.Fatalf("rows = %+v", rows)
	}
}
