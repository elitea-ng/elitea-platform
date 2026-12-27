package api

// The administration step runner and its three hand-written reads, through the
// production router against a real database (ADR-0064 decisions 3 to 5; story
// M0.5, issue 3813; verification V8 and V15).
//
// The people hold real roles, the sessions are rows, the audit rows are
// written by the Postgres recorder and read back, and the resolver is the
// production one.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
)

// grant gives the person a new administration role that holds permissions.
func (f *adminMCPFixture) grant(person objectids.UserID, role string, permissions ...string) {
	f.t.Helper()
	var id objectids.RoleID
	if err := f.pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__role (name, mode) VALUES ($1, 'administration') RETURNING id`, role).Scan(&id); err != nil {
		f.t.Fatalf("seed a role: %v", err)
	}
	for _, permission := range permissions {
		f.exec(`INSERT INTO public.auth_core__role_permission (role_id, permission) VALUES ($1, $2)`, id, permission)
	}
	f.exec(`INSERT INTO public.auth_core__user_role (user_id, role_id) VALUES ($1, $2)`, person, id)
}

// elevationSessions gives each elevation a browser session of its own.
var elevationSessions int64 = 100

func (f *adminMCPFixture) elevate(person objectids.UserID, expires time.Duration) {
	f.t.Helper()
	elevationSessions++
	approver := f.user("approver-" + time.Now().Format("150405.000000000") + "@autotest.local")
	at := time.Now().UTC()
	f.exec(`INSERT INTO elitea_auth.admin_elevations
	    (user_id, browser_session_ref, level, path, reason_code, reason, requester_user_id, approver_user_id,
	     requested_at, decision, decided_at, started_at, expires_at)
	    VALUES ($1, $5, 'super_admin', 'approved', 'incident', 'a test', $1, $2, $3, 'approved', $3, $3, $4)`,
		person, approver, at.Add(-time.Hour), at.Add(expires), elevationSessions)
}

// callTool is one tools/call through the router, in the 2025-11-25 form.
func (f *adminMCPFixture) callTool(token, name, arguments string) (*callAnswer, int) {
	f.t.Helper()
	response := f.do(adminMCPRequest{token: token, headers: map[string]string{"MCP-Protocol-Version": "2025-11-25"},
		body: `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + arguments + `}}`})
	var envelope struct {
		Result *callAnswer `json:"result"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope.Result == nil {
		return nil, response.Code
	}
	return envelope.Result, response.Code
}

type callAnswer struct {
	IsError           bool           `json:"isError"`
	StructuredContent map[string]any `json:"structuredContent"`
	Content           []struct {
		Text string `json:"text"`
	} `json:"content"`
}

func (a *callAnswer) code() string {
	code, _ := a.StructuredContent["code"].(string)
	return code
}

type auditRow struct {
	Tool, Via, MCPClient, CredentialKind, Route, Method, EntityType, EntityName, Action string
	Status                                                                              int
	IsError                                                                             bool
	ActingRoles                                                                         []string
	TraceID                                                                             string
	UserID                                                                              *objectids.UserID
}

// toolRows flushes the recorder and reads the rows of tool calls back.
func (f *adminMCPFixture) toolRows(recorder *audit.PostgresRecorder) []auditRow {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := recorder.Flush(ctx); err != nil {
		f.t.Fatalf("flush the audit recorder: %v", err)
	}
	rows, err := f.pool.Query(ctx, `
SELECT tool, COALESCE(via, ''), COALESCE(mcp_client, ''), COALESCE(credential_kind, ''), http_route, http_method,
       COALESCE(entity_type, ''), COALESCE(entity_name, ''), action, status_code, is_error,
       COALESCE(acting_roles, ARRAY[]::text[]), trace_id, user_guid
FROM centry.audit_events WHERE tool IS NOT NULL ORDER BY id`)
	if err != nil {
		f.t.Fatalf("read the tool rows: %v", err)
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var row auditRow
		if err := rows.Scan(&row.Tool, &row.Via, &row.MCPClient, &row.CredentialKind, &row.Route, &row.Method,
			&row.EntityType, &row.EntityName, &row.Action, &row.Status, &row.IsError, &row.ActingRoles, &row.TraceID, &row.UserID); err != nil {
			f.t.Fatalf("scan: %v", err)
		}
		out = append(out, row)
	}
	return out
}

func (f *adminMCPFixture) withRecorder() *audit.PostgresRecorder {
	f.t.Helper()
	recorder := audit.NewPostgresRecorder(f.pool, nil)
	f.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = recorder.Close(ctx)
	})
	f.audit.forward = recorder
	return recorder
}

func (f *adminMCPFixture) setReadLimit(limit int) {
	f.t.Helper()
	f.exec(`DELETE FROM centry.platform_config WHERE section = $1 AND key = $2`, agenticadmin.Section, agenticadmin.KeyReadsPerHour)
	f.exec(`INSERT INTO centry.platform_config (section, key, value, updated_at)
		VALUES ($1, $2, $3::jsonb, now() AT TIME ZONE 'UTC')`,
		agenticadmin.Section, agenticadmin.KeyReadsPerHour, limit)
}

// V15: every read tool call writes exactly one admin audit row, with the tool,
// the view, a hash of the arguments and the result count, and no body.
func TestEveryReadToolCallWritesExactlyOneAuditRowWithNoBody(t *testing.T) {
	f := newAdminMCPFixture(t)
	recorder := f.withRecorder()
	f.grant(f.person, "step_reader", adminaccess.AdminAuthUsers)
	token := f.goodToken()
	f.audit.take()

	const request = "4bf92f3577b34da6a3ce929d0e0e4736"
	calls := []struct{ tool, arguments string }{
		{"whoami", `{}`},
		{"capabilities", `{}`},
		{"explain_refusal", `{"request_id":"` + request + `"}`},
		{"explain_refusal", `{"request_id":"not-a-request-id"}`},
	}
	for _, call := range calls {
		if _, status := f.callTool(token, call.tool, call.arguments); status != http.StatusOK {
			t.Fatalf("%s: %d", call.tool, status)
		}
	}
	rows := f.toolRows(recorder)
	if len(rows) != len(calls) {
		t.Fatalf("%d audit rows for %d calls: %+v", len(rows), len(calls), rows)
	}
	for i, row := range rows {
		call := calls[i]
		if row.Tool != call.tool || row.Via != audit.ViaMCP || row.MCPClient != adminMCPClientID ||
			row.CredentialKind != audit.CredentialKindMCP || row.UserID == nil || *row.UserID != f.person ||
			row.Method != http.MethodGet || row.TraceID == "" {
			t.Fatalf("row %d = %+v", i, row)
		}
		if !strings.Contains(strings.Join(row.ActingRoles, ","), "step_reader") {
			t.Errorf("row %d does not record the acting roles: %+v", i, row.ActingRoles)
		}
		detail, ok := steprunner.ParseReadDetail(row.EntityName)
		if row.EntityType != steprunner.EntityTypeRead || !ok || detail.ArgsHash != steprunner.ArgsHash(json.RawMessage(call.arguments)) {
			t.Fatalf("row %d detail = %+v ok=%v (%q)", i, detail, ok, row.EntityName)
		}
	}
	whoami, capabilities, missing, invalid := rows[0], rows[1], rows[2], rows[3]
	if d, _ := steprunner.ParseReadDetail(whoami.EntityName); d.View != "identity" || d.Count != 1 || whoami.Status != 200 || whoami.Route != "/mcp/console" {
		t.Fatalf("whoami row = %+v", whoami)
	}
	if d, _ := steprunner.ParseReadDetail(capabilities.EntityName); d.View != "console" || d.Count < 1 ||
		capabilities.Route != "/api/v2/console/capabilities" {
		t.Fatalf("capabilities row = %+v", capabilities)
	}
	if !missing.IsError || missing.Status != http.StatusNotFound || !invalid.IsError || invalid.Status != http.StatusBadRequest {
		t.Fatalf("explain rows = %+v %+v", missing, invalid)
	}
	// No row carries a body: the person's own address and the roles that the
	// answers hold are not in any text of any row.
	for _, row := range rows {
		text := row.Action + row.EntityName + row.EntityType + row.Route
		if strings.Contains(text, "agent-admin@autotest.local") || strings.Contains(text, "people_access") {
			t.Fatalf("a row holds a body: %+v", row)
		}
	}
	// A refused call leaves one row too, with its refusal code.
	f.exec(`DELETE FROM public.auth_core__user_role WHERE user_id = $1`, f.person)
	if answer, _ := f.callTool(token, "whoami", `{}`); answer == nil || answer.code() != "admin_mcp.no_administration_access" {
		t.Fatalf("a person with no role: %+v", answer)
	}
	rows = f.toolRows(recorder)
	last := rows[len(rows)-1]
	if len(rows) != len(calls)+1 || !last.IsError || last.EntityType != steprunner.EntityTypeRefusal ||
		last.EntityName != "admin_mcp.no_administration_access" || last.Status != http.StatusForbidden {
		t.Fatalf("refusal row = %+v (%d rows)", last, len(rows))
	}
}

// V8: with an active elevation every call except whoami is refused, and whoami
// says why; the reserved break-glass account is refused; an expired elevation
// refuses nothing.
func TestAnActiveElevationRefusesEveryToolButWhoamiAndWhoamiSaysWhy(t *testing.T) {
	f := newAdminMCPFixture(t)
	f.grant(f.person, "step_reader", adminaccess.AdminAuthUsers)
	token := f.goodToken()

	answer, _ := f.callTool(token, "capabilities", `{}`)
	if answer == nil || answer.IsError {
		t.Fatalf("before the elevation: %+v", answer)
	}

	f.elevate(f.person, 30*time.Minute)
	for _, tool := range []string{"capabilities", "explain_refusal"} {
		response := f.do(adminMCPRequest{token: token, headers: map[string]string{"MCP-Protocol-Version": "2025-11-25"},
			body: `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":{}}}`})
		if response.Code != http.StatusForbidden || refusalCode(t, response) != "admin_mcp.elevation_active" {
			t.Fatalf("%s under an elevation: %d %s", tool, response.Code, response.Body.String())
		}
	}
	whoami, status := f.callTool(token, "whoami", `{}`)
	if status != http.StatusOK || whoami == nil || whoami.IsError {
		t.Fatalf("whoami under an elevation: %d %+v", status, whoami)
	}
	elevation, _ := whoami.StructuredContent["elevation"].(map[string]any)
	if elevation["active"] != true || elevation["calls_refused"] != true || elevation["why"] == nil || whoami.StructuredContent["credential_kind"] != "mcp" {
		t.Fatalf("whoami says %v", whoami.StructuredContent)
	}
	for _, signal := range f.signals.take() {
		if signal.Kind != accesssignal.KindAgentAdminRefused || signal.Reason != "elevation_active" {
			t.Fatalf("signal %+v", signal)
		}
	}

	// The elevation of another person does not touch this one, and an expired
	// one refuses nobody.
	other := f.user("expired@autotest.local")
	f.grant(other, "step_reader_2", adminaccess.AdminAuthUsers)
	f.elevate(other, -time.Minute)
	otherToken, _ := f.session(adminMCPSession{resource: adminMCPResource, person: other, scopes: []string{adminReadScope()}})
	if answer, _ := f.callTool(otherToken, "capabilities", `{}`); answer == nil || answer.IsError {
		t.Fatalf("an expired elevation refused a call: %+v", answer)
	}

	var reserved objectids.UserID
	if err := f.pool.QueryRow(context.Background(), `
		INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'reserved')
		ON CONFLICT (email) DO UPDATE SET suspended = false RETURNING id`, adminaccess.ReservedBreakGlassEmail).Scan(&reserved); err != nil {
		t.Fatal(err)
	}
	f.grant(reserved, "step_reader_3", adminaccess.AdminAuthUsers)
	reservedToken, _ := f.session(adminMCPSession{resource: adminMCPResource, person: reserved, scopes: []string{adminReadScope()}})
	response := f.do(adminMCPRequest{token: reservedToken, headers: map[string]string{"MCP-Protocol-Version": "2025-11-25"},
		body: `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`})
	if response.Code != http.StatusForbidden || refusalCode(t, response) != "admin_mcp.reserved_account" {
		t.Fatalf("the reserved account: %d %s", response.Code, response.Body.String())
	}
}

// The read limit, the missing scope and the missing permission, end to end;
// each refusal raises its signal.
func TestToolRefusalsRaiseTheirSignalsAndTheReadLimitTrips(t *testing.T) {
	f := newAdminMCPFixture(t)
	f.grant(f.person, "step_reader", adminaccess.AdminAuthUsers)
	token := f.goodToken()
	f.signals.take()

	f.setReadLimit(2)
	for i := range 2 {
		if answer, _ := f.callTool(token, "whoami", `{}`); answer == nil || answer.IsError {
			t.Fatalf("read %d: %+v", i+1, answer)
		}
	}
	limited, status := f.callTool(token, "whoami", `{}`)
	if status != http.StatusOK || limited == nil || !limited.IsError || limited.code() != "admin_mcp.read_rate_limited" ||
		limited.StructuredContent["retry_after_seconds"] == nil || limited.StructuredContent["request_id"] == nil {
		t.Fatalf("the third read: %d %+v", status, limited)
	}
	var kinds []accesssignal.Kind
	for _, signal := range f.signals.take() {
		kinds = append(kinds, signal.Kind)
		if signal.Reason != "rate_limited" || signal.UserGUID != f.person || signal.EntityID != adminMCPClientID {
			t.Fatalf("signal %+v", signal)
		}
	}
	if len(kinds) != 2 || kinds[0] != accesssignal.KindAgentAdminRefused || kinds[1] != accesssignal.KindResourceRateLimited {
		t.Fatalf("signals = %v", kinds)
	}

	// No scope: refused at the endpoint with the scope refusal.
	f.setReadLimit(100)
	scopeless, _ := f.session(adminMCPSession{resource: adminMCPResource, scopes: []string{}})
	response := f.do(adminMCPRequest{token: scopeless, headers: map[string]string{"MCP-Protocol-Version": "2025-11-25"},
		body: `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"capabilities","arguments":{}}}`})
	var rejected struct {
		Error struct {
			Data struct {
				Code string `json:"code"`
			} `json:"data"`
		} `json:"error"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &rejected)
	if response.Code != http.StatusForbidden || rejected.Error.Data.Code != "admin.scope_missing" {
		t.Fatalf("no scope: %d %s", response.Code, response.Body.String())
	}

	// A person who holds none of the permissions the scope covers: no tool.
	nobody := f.user("nobody@autotest.local")
	nobodyToken, _ := f.session(adminMCPSession{resource: adminMCPResource, person: nobody, scopes: []string{adminReadScope()}})
	f.signals.take()
	if answer, _ := f.callTool(nobodyToken, "capabilities", `{}`); answer == nil || answer.code() != "admin_mcp.no_administration_access" {
		t.Fatalf("a person with no permission: %+v", answer)
	}
	if signals := f.signals.take(); len(signals) != 1 || signals[0].Kind != accesssignal.KindAgentAdminRefused || signals[0].Reason != "no_administration_access" {
		t.Fatalf("signals = %+v", signals)
	}
	list := f.do(adminMCPRequest{token: nobodyToken, headers: map[string]string{"MCP-Protocol-Version": "2025-11-25"},
		body: `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`})
	if strings.Contains(list.Body.String(), `"whoami"`) {
		t.Fatalf("a person with no permission is offered tools: %s", list.Body.String())
	}
}

// An audit row that the recorder loses withholds the result.
func TestAToolCallWhoseAuditRowIsLostReturnsNoResult(t *testing.T) {
	f := newAdminMCPFixture(t)
	f.grant(f.person, "step_reader", adminaccess.AdminAuthUsers)
	token := f.goodToken()
	f.audit.drop = true
	answer, status := f.callTool(token, "capabilities", `{}`)
	if status != http.StatusOK || answer == nil || !answer.IsError || answer.code() != "admin_mcp.audit_unavailable" || answer.StructuredContent["areas"] != nil {
		t.Fatalf("a call whose audit row was lost: %d %+v", status, answer)
	}
}

// explain_refusal end to end over the real audit table: the caller's own
// refusal is explained, another person's is not found, and a holder of
// models.admin.audit_trail.view reads it. The answer names roles only.
func TestExplainRefusalReadsOwnRowsAndAuditorsReadAny(t *testing.T) {
	f := newAdminMCPFixture(t)
	recorder := f.withRecorder()
	f.grant(f.person, "step_reader", adminaccess.AdminAuthUsers)
	token := f.goodToken()
	f.setReadLimit(1)
	f.callTool(token, "whoami", `{}`)
	limited, _ := f.callTool(token, "whoami", `{}`)
	if limited == nil || limited.code() != "admin_mcp.read_rate_limited" {
		t.Fatalf("no refusal to explain: %+v", limited)
	}
	request, _ := limited.StructuredContent["request_id"].(string)
	f.toolRows(recorder) // flush
	f.setReadLimit(100)
	arguments := `{"request_id":"` + request + `"}`

	explained, _ := f.callTool(token, "explain_refusal", arguments)
	if explained == nil || explained.IsError || explained.StructuredContent["code"] != "admin_mcp.read_rate_limited" ||
		explained.StructuredContent["request_id"] != request {
		t.Fatalf("the caller's own refusal: %+v", explained)
	}

	stranger := f.user("stranger@autotest.local")
	f.grant(stranger, "step_reader_2", adminaccess.AdminAuthUsers)
	strangerToken, _ := f.session(adminMCPSession{resource: adminMCPResource, person: stranger, scopes: []string{adminReadScope()}})
	if answer, _ := f.callTool(strangerToken, "explain_refusal", arguments); answer == nil || !answer.IsError || answer.code() != "admin_mcp.refusal_not_found" {
		t.Fatalf("another person's refusal was explained: %+v", answer)
	}

	auditor := f.user("auditor@autotest.local")
	f.grant(auditor, "step_auditor", adminaccess.AdminAuthUsers, adminaccess.ModelsAdminAuditTrailView)
	auditorScopes := []string{adminReadScope(), adminaccess.AgentScopeName(adminaccess.AreaSecurity, adminaccess.ScopeRead)}
	auditorToken, _ := f.session(adminMCPSession{resource: adminMCPResource, person: auditor, scopes: auditorScopes})
	seen, _ := f.callTool(auditorToken, "explain_refusal", arguments)
	if seen == nil || seen.IsError || seen.StructuredContent["code"] != "admin_mcp.read_rate_limited" {
		t.Fatalf("the auditor: %+v", seen)
	}
	encoded, _ := json.Marshal(seen.StructuredContent)
	for _, person := range []string{"agent-admin@autotest.local", "stranger@autotest.local", "auditor@autotest.local"} {
		if strings.Contains(string(encoded), person) {
			t.Fatalf("the explanation names a person: %s", encoded)
		}
	}
}
