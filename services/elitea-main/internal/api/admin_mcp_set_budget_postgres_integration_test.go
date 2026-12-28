package api

// plan_set_budget through the whole HTTP router, with the real plan service and
// PostgreSQL (ADR-0064 decision 3; story M1.5, issue 3822): a plan is made,
// applied with the write scope, and the budget is set by the REST route's own
// write path; the audit row carries via=mcp, the plan id and the tool.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
)

var budgetE2EProject = objectids.ProjectIDFromTestNumber(7301)

func (f *adminMCPFixture) enableWrites() {
	f.t.Helper()
	f.exec(`DELETE FROM centry.platform_config WHERE section = $1 AND key = $2`, agenticadmin.Section, agenticadmin.KeyWritesEnabled)
	f.exec(`INSERT INTO centry.platform_config (section, key, value, updated_at)
		VALUES ($1, $2, 'true'::jsonb, now() AT TIME ZONE 'UTC')`, agenticadmin.Section, agenticadmin.KeyWritesEnabled)
	f.settle()
}

type budgetE2E struct {
	*adminMCPFixture
	readToken      string
	writeToken     string
	readOnlyScopes []string
}

func newBudgetE2E(t *testing.T) *budgetE2E {
	t.Helper()
	f := newAdminMCPFixture(t)
	f.enableWrites()
	f.exec(`INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success)
	        VALUES ($1, 'budget-e2e', $2, '{}', true)`, budgetE2EProject, f.person)
	f.grant(f.person, "budget-e2e-manager", adminaccess.ModelsAdminProjectBudgetsEdit, adminaccess.LLMAlertsManage)
	var scopes []string
	seen := map[string]bool{}
	for _, permission := range []string{adminaccess.ModelsAdminProjectBudgetsEdit, adminaccess.LLMAlertsManage} {
		row, _ := adminaccess.Lookup(permission)
		if !seen[string(row.Area)] {
			seen[string(row.Area)] = true
			scopes = append(scopes, adminaccess.AgentScopeName(row.Area, adminaccess.ScopeRead))
		}
	}
	e := &budgetE2E{adminMCPFixture: f, readOnlyScopes: scopes}
	e.readToken, _ = f.session(adminMCPSession{resource: adminMCPResource, scopes: scopes})
	both := append([]string(nil), scopes...)
	for permission := range map[string]bool{adminaccess.ModelsAdminProjectBudgetsEdit: true, adminaccess.LLMAlertsManage: true} {
		row, _ := adminaccess.Lookup(permission)
		both = append(both, adminaccess.AgentScopeName(row.Area, adminaccess.ScopeWrite))
	}
	e.writeToken, _ = f.session(adminMCPSession{resource: adminMCPResource, scopes: both})
	return e
}

func (e *budgetE2E) plan(token, arguments string) (planID string, answer *callAnswer) {
	e.t.Helper()
	answer, status := e.callTool(token, "plan_set_budget", arguments)
	if answer == nil || answer.IsError {
		e.t.Fatalf("plan_set_budget %s: http %d %+v", arguments, status, answer)
	}
	planID, _ = answer.StructuredContent["plan_id"].(string)
	if !strings.HasPrefix(planID, "pl_") {
		e.t.Fatalf("no plan id: %+v", answer.StructuredContent)
	}
	return planID, answer
}

func (e *budgetE2E) budgetRow() (limit *string, enabled bool, soft *int, found bool) {
	e.t.Helper()
	rows, err := e.pool.Query(e.t.Context(),
		`SELECT hard_limit_usd::text, enabled, soft_alert_pct FROM gateway.project_budget WHERE project_id = $1`, budgetE2EProject)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		if err := rows.Scan(&limit, &enabled, &soft); err != nil {
			e.t.Fatal(err)
		}
		found = true
	}
	return
}

// V4: a token with only the read scope plans, and its apply is 403
// insufficient_scope, with the budget untouched.
func TestAReadScopeTokenPlansAndItsApplyIsInsufficientScope(t *testing.T) {
	e := newBudgetE2E(t)
	planID, answer := e.plan(e.readToken, `{"project_id":"00000000-0000-0000-0000-000000007301","monthly_limit":120,"soft_alert_pct":70}`)
	if answer.StructuredContent["level"] != "none" || answer.StructuredContent["state"] != "ready" {
		t.Fatalf("%+v", answer.StructuredContent)
	}
	response := e.do(adminMCPRequest{token: e.readToken, headers: map[string]string{"MCP-Protocol-Version": "2025-11-25"},
		body: `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"apply_plan","arguments":{"plan_id":"` + planID + `"}}}`})
	if response.Code != http.StatusForbidden {
		t.Fatalf("apply with the read scope: http %d %s", response.Code, response.Body.String())
	}
	if challenge := response.Header().Get("WWW-Authenticate"); !strings.Contains(challenge, `error="insufficient_scope"`) {
		t.Fatalf("challenge %q", challenge)
	}
	if !strings.Contains(response.Body.String(), "admin.scope_missing") {
		t.Fatalf("body %s", response.Body.String())
	}
	if _, _, _, found := e.budgetRow(); found {
		t.Fatal("a budget was written by a token with the read scope")
	}
	if state := e.text(`SELECT state FROM elitea_auth.admin_plans WHERE id = $1`, planID); state != "ready" {
		t.Fatalf("the plan is %s after a refused apply", state)
	}
}

func (f *adminMCPFixture) text(sql string, args ...any) string {
	f.t.Helper()
	var out string
	if err := f.pool.QueryRow(f.t.Context(), sql, args...).Scan(&out); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
	return out
}

// Plan, then apply: the budget is set by the route's write path, the plan ends
// applied, and the audit rows say via=mcp, the plan id and the tool.
func TestAPlanSetBudgetAppliesThroughTheRoutesWritePathAndIsAudited(t *testing.T) {
	e := newBudgetE2E(t)
	recorder := e.withRecorder()
	planID, _ := e.plan(e.writeToken, `{"project_id":"00000000-0000-0000-0000-000000007301","monthly_limit":120.5,"soft_alert_pct":70}`)
	if _, _, _, found := e.budgetRow(); found {
		t.Fatal("planning wrote the budget")
	}
	answer, status := e.callTool(e.writeToken, "apply_plan", `{"plan_id":"`+planID+`"}`)
	if answer == nil || answer.IsError || answer.StructuredContent["state"] != "applied" {
		t.Fatalf("apply: http %d %+v", status, answer)
	}
	limit, enabled, soft, found := e.budgetRow()
	if !found || limit == nil || *limit != "120.50" || !enabled || soft == nil || *soft != 70 {
		t.Fatalf("budget %v %v %v %v", limit, enabled, soft, found)
	}

	// The audit row of the apply step: via, plan id and tool.
	e.toolRows(recorder)
	var via, tool, plan, route string
	if err := e.pool.QueryRow(t.Context(), `
SELECT COALESCE(via, ''), COALESCE(tool, ''), COALESCE(plan_id::text, ''), http_route
FROM centry.audit_events WHERE plan_id IS NOT NULL AND tool = 'plan_set_budget' AND action LIKE '%plan step%'
ORDER BY id DESC LIMIT 1`).Scan(&via, &tool, &plan, &route); err != nil {
		var rows []string
		all, _ := e.pool.Query(t.Context(), `SELECT tool || ' ' || action || ' ' || COALESCE(plan_id::text, '-') FROM centry.audit_events WHERE tool IS NOT NULL`)
		for all.Next() {
			var line string
			_ = all.Scan(&line)
			rows = append(rows, line)
		}
		t.Fatalf("no audit row of the apply: %v; rows %v", err, rows)
	}
	if via != "mcp" || tool != "plan_set_budget" || plan != planID {
		t.Fatalf("audit row via=%q tool=%q plan_id=%q (plan %s)", via, tool, plan, planID)
	}
	if !strings.Contains(route, "project_budget") {
		t.Fatalf("the row's route is %q", route)
	}

	// The trail's project filter must find the rows of the plan: the plan call
	// and the apply step both name the project, as the REST route's row does.
	rows, err := e.pool.Query(t.Context(), `
SELECT action, project_guid::text FROM centry.audit_events
WHERE tool = 'plan_set_budget' AND action LIKE 'Administration plan%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var action string
		var project *string
		if err := rows.Scan(&action, &project); err != nil {
			t.Fatal(err)
		}
		seen++
		if project == nil || *project != budgetE2EProject.String() {
			t.Errorf("%q has project_guid %v, want %s", action, project, budgetE2EProject)
		}
	}
	if seen < 2 {
		t.Fatalf("%d plan rows", seen)
	}

	// An unrelated field keeps its stored value on a second plan.
	second, _ := e.plan(e.writeToken, `{"project_id":"00000000-0000-0000-0000-000000007301","soft_alert_pct":90}`)
	if _, status := e.callTool(e.writeToken, "apply_plan", `{"plan_id":"`+second+`"}`); status != http.StatusOK {
		t.Fatalf("http %d", status)
	}
	limit, _, soft, _ = e.budgetRow()
	if limit == nil || *limit != "120.50" || soft == nil || *soft != 90 {
		t.Fatalf("after the second plan: %v %v", limit, soft)
	}
}

// A budget changed between the plan and the apply makes the plan stale, and
// nothing is written.
func TestABudgetChangedMeanwhileMakesThePlanStale(t *testing.T) {
	e := newBudgetE2E(t)
	planID, _ := e.plan(e.writeToken, `{"project_id":"00000000-0000-0000-0000-000000007301","monthly_limit":50}`)
	e.exec(`INSERT INTO gateway.project_budget (project_id, hard_limit_usd, is_unlimited, enabled, soft_alert_pct)
	        VALUES ($1, 999, false, true, 80)`, budgetE2EProject)
	answer, _ := e.callTool(e.writeToken, "apply_plan", `{"plan_id":"`+planID+`"}`)
	if answer == nil || !answer.IsError || answer.code() != "admin_mcp.plan_stale" {
		t.Fatalf("%+v", answer)
	}
	if outcome := e.text(`SELECT COALESCE(outcome_code,'') FROM elitea_auth.admin_plans WHERE id = $1`, planID); outcome != "state_changed" {
		t.Fatalf("outcome %q", outcome)
	}
	limit, _, _, _ := e.budgetRow()
	if limit == nil || *limit != "999.00" {
		t.Fatalf("the stale plan wrote: %v", limit)
	}
}

// A member's budget and the platform alert default are steps of their own, in
// one plan; both are set by their routes' write paths.
func TestAPlanSetsAMemberBudgetAndTheAlertDefault(t *testing.T) {
	e := newBudgetE2E(t)
	member := e.user("member-e2e@autotest.local")
	args, _ := json.Marshal(map[string]any{
		"project_id": budgetE2EProject, "user_id": member, "monthly_limit": 15,
		"alert_defaults": map[string]any{"threshold_pct": 65},
	})
	e.exec(`INSERT INTO gateway.project_budget (project_id, hard_limit_usd, is_unlimited, enabled) VALUES ($1, 100, false, true)`, budgetE2EProject)
	planID, _ := e.plan(e.writeToken, string(args))
	answer, status := e.callTool(e.writeToken, "apply_plan", `{"plan_id":"`+planID+`"}`)
	if answer == nil || answer.IsError || answer.StructuredContent["state"] != "applied" {
		t.Fatalf("http %d %+v", status, answer)
	}
	if got := e.text(`SELECT hard_limit_usd::text FROM gateway.user_budget WHERE project_id = $1 AND user_id = $2`, budgetE2EProject, member); got != "15.00" {
		t.Fatalf("member limit %s", got)
	}
}

// The refusals before a plan exists: invalid input and writes off.
func TestPlanSetBudgetRefusesBadInputAndWritesOff(t *testing.T) {
	e := newBudgetE2E(t)
	answer, _ := e.callTool(e.writeToken, "plan_set_budget", `{"project_id":"00000000-0000-0000-0000-000000007301","monthly_limit":-3}`)
	if answer == nil || !answer.IsError || answer.code() != "admin_mcp.arguments_invalid" || answer.StructuredContent["argument"] != "monthly_limit" {
		t.Fatalf("%+v", answer)
	}
	e.exec(`DELETE FROM centry.platform_config WHERE section = $1 AND key = $2`, agenticadmin.Section, agenticadmin.KeyWritesEnabled)
	e.settle()
	answer, _ = e.callTool(e.writeToken, "plan_set_budget", `{"project_id":"00000000-0000-0000-0000-000000007301","monthly_limit":3}`)
	if answer != nil && !answer.IsError {
		t.Fatalf("a plan was made with writes off: %+v", answer)
	}
}

// project_id with only the platform alert default is refused naming project_id.
func TestPlanSetBudgetNamesProjectIDWhenOnlyTheAlertDefaultIsAsked(t *testing.T) {
	e := newBudgetE2E(t)
	answer, _ := e.callTool(e.writeToken, "plan_set_budget", `{"project_id":"00000000-0000-0000-0000-000000007301","alert_defaults":{"enabled":false}}`)
	if answer == nil || !answer.IsError || answer.code() != "admin_mcp.arguments_invalid" || answer.StructuredContent["argument"] != "project_id" {
		t.Fatalf("%+v", answer)
	}
}
