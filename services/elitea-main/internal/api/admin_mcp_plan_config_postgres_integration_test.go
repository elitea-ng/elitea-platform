package api

// plan_update_configuration_section from the plan to the rows, through the
// finished router over PostgreSQL (ADR-0064 decision 3; story M2.4, issue 3832
// and the rule of issue 3837): a step is made on exactly the entry of its
// section, the permission of the section is asked at the plan and at the apply,
// and the route opens a critical section only for the approval of that section's
// own step.

import (
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/approvals"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

const configPattern = adminaccess.ConfigurationValuesPattern

func (j *journey) sectionValue(section, key string) string {
	j.t.Helper()
	return j.text(`SELECT COALESCE((SELECT value::text FROM centry.platform_config WHERE section = $1 AND key = $2), 'absent')`, section, key)
}

// stepEntry is the name of the entry the first step of a plan holds.
func (j *journey) stepEntries(planID string) string {
	j.t.Helper()
	return j.text(`SELECT steps::text FROM elitea_auth.admin_plans WHERE id = $1`, planID)
}

func TestJourneyAPlainSectionIsPlannedOnItsOwnEntryAndAppliedByTheClient(t *testing.T) {
	j := newJourney(t)
	j.exec(`DELETE FROM centry.platform_config WHERE section = 'markdown_images'`)
	planID, made := j.plan("plan_update_configuration_section", `{"section":"markdown_images","values":{"mode":"open","hosts":["images.example.org"]}}`)
	if made["level"] != "none" || made["console_only"] != false {
		t.Fatalf("%v", made)
	}
	steps := j.stepEntries(planID)
	if !strings.Contains(steps, `"markdown_images"`) || strings.Contains(steps, "maintenance") {
		t.Fatalf("the step is not on the entry of its section: %s", steps)
	}
	if j.sectionValue("markdown_images", "mode") != "absent" {
		t.Fatal("planning wrote the section")
	}
	applied, status := j.callTool(j.token, "apply_plan", `{"plan_id":"`+planID+`"}`)
	if applied == nil || applied.IsError || applied.StructuredContent["state"] != "applied" {
		t.Fatalf("apply: http %d %+v receipts %v", status, applied, j.receipts(planID))
	}
	if got := j.sectionValue("markdown_images", "mode"); got != `"open"` {
		t.Fatalf("mode %s", got)
	}
	if got := j.sectionValue("markdown_images", "hosts"); got != `["images.example.org"]` {
		t.Fatalf("hosts %s", got)
	}
	// What the plan did not name stayed.
	second, _ := j.plan("plan_update_configuration_section", `{"section":"markdown_images","values":{"hosts":["images.example.org","cdn.example.org"]}}`)
	if applied, _ := j.callTool(j.token, "apply_plan", `{"plan_id":"`+second+`"}`); applied == nil || applied.StructuredContent["state"] != "applied" {
		t.Fatalf("second apply: %+v", applied)
	}
	if j.sectionValue("markdown_images", "mode") != `"open"` {
		t.Fatal("a field the plan did not name changed")
	}
}

func TestJourneyMaintenanceOnIsADangerousPlanTheClientCannotApplyUnconfirmed(t *testing.T) {
	j := newJourney(t)
	j.exec(`DELETE FROM centry.platform_config WHERE section = 'maintenance'`)
	t.Cleanup(func() {
		j.exec(`DELETE FROM centry.platform_config WHERE section = 'maintenance'`)
		j.settle()
	})
	planID, made := j.plan("plan_update_configuration_section", `{"section":"maintenance","values":{"maintenance_enabled":true}}`)
	if made["level"] != "dangerous" {
		t.Fatalf("%v", made)
	}
	if steps := j.stepEntries(planID); !strings.Contains(steps, `"maintenance:on"`) {
		t.Fatalf("the step is not on the dangerous entry: %s", steps)
	}
	// The client cannot apply it until the person confirms.
	answer := j.do(adminMCPRequest{token: j.token, headers: map[string]string{"MCP-Protocol-Version": "2025-11-25"},
		body: `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"apply_plan","arguments":{"plan_id":"` + planID + `"}}}`})
	if !needsThePerson(answer.Body.String()) || j.sectionValue("maintenance", "maintenance_enabled") != "absent" {
		t.Fatalf("an unconfirmed dangerous plan was applied: %s", answer.Body.String())
	}
	j.confirmAndApply(planID)
	if got := j.sectionValue("maintenance", "maintenance_enabled"); got != "true" {
		t.Fatalf("maintenance %s", got)
	}
	// Turning it off is the ordinary entry: no confirmation asked.
	off, madeOff := j.plan("plan_update_configuration_section", `{"section":"maintenance","values":{"maintenance_enabled":false}}`)
	if madeOff["level"] != "none" || !strings.Contains(j.stepEntries(off), `"maintenance:other"`) {
		t.Fatalf("%v %s", madeOff, j.stepEntries(off))
	}
	// It has no reason, and the route asks none for it: the client applies it.
	if applied, _ := j.callTool(j.token, "apply_plan", `{"plan_id":"`+off+`"}`); applied == nil || applied.IsError || applied.StructuredContent["state"] != "applied" {
		t.Fatalf("the plan that turns maintenance off was not applied: %+v", applied)
	}
	if got := j.sectionValue("maintenance", "maintenance_enabled"); got != "false" {
		t.Fatalf("maintenance %s", got)
	}
	// A change of the text alone is the same ordinary entry.
	text, madeText := j.plan("plan_update_configuration_section", `{"section":"maintenance","values":{"maintenance_title":"Back soon"}}`)
	if madeText["level"] != "none" {
		t.Fatalf("%v", madeText)
	}
	if applied, _ := j.callTool(j.token, "apply_plan", `{"plan_id":"`+text+`"}`); applied == nil || applied.IsError || applied.StructuredContent["state"] != "applied" {
		t.Fatalf("the plan that changes the maintenance text was not applied: %+v", applied)
	}
	if got := j.sectionValue("maintenance", "maintenance_title"); got != `"Back soon"` {
		t.Fatalf("title %s", got)
	}
}

// On the plain route, turning maintenance on asks for the reason and turning it
// off or editing the text does not: the route classifies the save itself, from the
// stored value and the new one.
func TestJourneyTheMaintenanceRouteAsksTheReasonOnlyForOn(t *testing.T) {
	j := newJourney(t)
	j.exec(`DELETE FROM centry.platform_config WHERE section = 'maintenance'`)
	t.Cleanup(func() {
		j.exec(`DELETE FROM centry.platform_config WHERE section = 'maintenance'`)
		j.settle()
	})
	const route = "/api/v2/console/plugin_config_values/console/maintenance"
	on := map[string]any{"values": map[string]any{"maintenance_enabled": true}}
	status, answer := j.consoleReason(http.MethodPut, route, on, true, false)
	if status != http.StatusBadRequest || answer["code"] != adminaccess.CodeReasonRequired {
		t.Fatalf("turning it on without a reason = %d %v, want 400 %s", status, answer, adminaccess.CodeReasonRequired)
	}
	if got := j.sectionValue("maintenance", "maintenance_enabled"); got != "absent" {
		t.Fatalf("a refused save wrote %s", got)
	}
	if status, answer := j.consoleReason(http.MethodPut, route, on, true, true); status/100 != 2 {
		t.Fatalf("turning it on with a reason = %d %v", status, answer)
	}
	off := map[string]any{"values": map[string]any{"maintenance_enabled": false}}
	if status, answer := j.consoleReason(http.MethodPut, route, off, true, false); status/100 != 2 {
		t.Fatalf("turning it off without a reason = %d %v", status, answer)
	}
	text := map[string]any{"values": map[string]any{"maintenance_title": "Back soon"}}
	if status, answer := j.consoleReason(http.MethodPut, route, text, true, false); status/100 != 2 {
		t.Fatalf("a text change without a reason = %d %v", status, answer)
	}
}

// On the plain route, turning the requirement of allowed hosts off asks for the
// reason and turning it on does not, and a plan of the same change is
// dangerous: the route and the plan classify the save by one function.
func TestJourneyTheSecretHostRequirementAsksTheReasonOnlyForOff(t *testing.T) {
	j := newJourney(t)
	j.exec(`DELETE FROM centry.platform_config WHERE section = 'default_secrets'`)
	t.Cleanup(func() {
		j.exec(`DELETE FROM centry.platform_config WHERE section = 'default_secrets'`)
		j.settle()
	})
	const route = "/api/v2/console/plugin_config_values/console/default_secrets"
	on := map[string]any{"values": map[string]any{"require_secret_hosts": true}}
	if status, answer := j.consoleReason(http.MethodPut, route, on, true, false); status/100 != 2 {
		t.Fatalf("turning it on without a reason = %d %v", status, answer)
	}
	_, madeOff := j.plan("plan_update_configuration_section", `{"section":"default_secrets","values":{"require_secret_hosts":false}}`)
	if madeOff["level"] != "dangerous" {
		t.Fatalf("the plan that turns it off is %v, want dangerous", madeOff["level"])
	}
	off := map[string]any{"values": map[string]any{"require_secret_hosts": false}}
	status, answer := j.consoleReason(http.MethodPut, route, off, true, false)
	if status != http.StatusBadRequest || answer["code"] != adminaccess.CodeReasonRequired {
		t.Fatalf("turning it off without a reason = %d %v, want 400 %s", status, answer, adminaccess.CodeReasonRequired)
	}
	if got := j.sectionValue("default_secrets", "require_secret_hosts"); got != "true" {
		t.Fatalf("a refused save wrote %s", got)
	}
	if status, answer := j.consoleReason(http.MethodPut, route, off, true, true); status/100 != 2 {
		t.Fatalf("turning it off with a reason = %d %v", status, answer)
	}
	_, madeOn := j.plan("plan_update_configuration_section", `{"section":"default_secrets","values":{"require_secret_hosts":true}}`)
	if madeOn["level"] != "none" {
		t.Fatalf("the plan that turns it on is %v, want none", madeOn["level"])
	}
}

func TestJourneyTheSectionsNoToolChangesAreRefusedAndTheRowsStay(t *testing.T) {
	j := newJourney(t)
	before := j.text(`SELECT count(*)::text FROM centry.platform_config WHERE section IN ('break_glass', 'agentic_administration')`)
	for _, section := range []string{"break_glass", "agentic_administration", "email"} {
		answer, _ := j.callTool(j.token, "plan_update_configuration_section", `{"section":"`+section+`","values":{"enabled":true}}`)
		if answer == nil || !answer.IsError {
			t.Fatalf("%s: a plan tool did not refuse the section: %+v", section, answer)
		}
		if id, _ := answer.StructuredContent["plan_id"].(string); id != "" {
			t.Fatalf("%s: a plan was made", section)
		}
	}
	if j.text(`SELECT count(*)::text FROM elitea_auth.admin_plans WHERE tool = 'plan_update_configuration_section'`) != "0" {
		t.Fatal("a plan row exists")
	}
	if j.text(`SELECT count(*)::text FROM centry.platform_config WHERE section IN ('break_glass', 'agentic_administration')`) != before {
		t.Fatal("a section changed")
	}
}

// The permission of the section is asked at the plan and again at the apply, not
// only the permission that opens the route.
func TestJourneyThePermissionOfTheSectionIsAskedAtPlanAndAtApply(t *testing.T) {
	j := newJourney(t)
	j.exec(`DELETE FROM centry.platform_config WHERE section IN ('markdown_images', 'worker_egress')`)
	planID, _ := j.plan("plan_update_configuration_section", `{"section":"worker_egress","values":{"allowlist":["files.example.org"]}}`)
	// The person loses the permission of this section but keeps the one of the route.
	j.exec(`DELETE FROM public.auth_core__role_permission WHERE permission = $1`, adminaccess.AgentsGovernanceManage)
	j.settle()
	answer, _ := j.callTool(j.token, "plan_update_configuration_section", `{"section":"worker_egress","values":{"allowlist":["other.example.org"]}}`)
	if answer == nil || !answer.IsError || answer.code() == "" {
		t.Fatalf("a person without the permission of the section planned it: %+v", answer)
	}
	if applied, _ := j.callTool(j.token, "apply_plan", `{"plan_id":"`+planID+`"}`); applied != nil && applied.StructuredContent["state"] == "applied" {
		t.Fatalf("a plan was applied after the permission was taken away: %+v", applied)
	}
	if j.sectionValue("worker_egress", "allowlist") != "absent" {
		t.Fatal("the section was written")
	}
	// A section whose permission the person still holds is planned as before.
	if _, made := j.plan("plan_update_configuration_section", `{"section":"markdown_images","values":{"mode":"open"}}`); made["level"] != "none" {
		t.Fatalf("%v", made)
	}
}

// The route, as the step of an mcp person reaches it. A plain section and the
// ordinary entry of maintenance are served; a critical section is opened only for
// the approval of that section's own step, and an approval of another section's
// step on the same route opens nothing.
func TestTheRouteOpensACriticalSectionOnlyForTheApprovalOfItsOwnEntry(t *testing.T) {
	j := newJourney(t)
	j.criticalInClient(true)
	proof, user := j.consumed(j.criticalPlan())
	call := func(approval *approvals.Consumed, actions []string, section, body string) (int, string) {
		ctx := t.Context()
		if approval != nil {
			ctx = auth.ContextWithInProcessApproval(ctx, approval, http.MethodPut, configPattern, actions...)
		}
		reply, err := newRouterCaller(j.router).Call(ctx, adminmcp.RouteCall{
			User: user, Method: http.MethodPut, Route: configPattern, Path: map[string]string{"plugin": section}, Body: []byte(body),
			Reason: adminaccess.ReasonInput{Code: "other", Text: "an end to end test"},
		})
		if err != nil {
			t.Fatal(err)
		}
		return reply.Status, string(reply.Body)
	}
	refused := func(status int, body string) bool {
		return status == http.StatusForbidden && strings.Contains(body, adminaccess.CodeTokenCriticalAction)
	}
	// A plain section needs no approval.
	if status, body := call(nil, nil, "markdown_images", `{"values":{"mode":"open"}}`); status/100 != 2 {
		t.Fatalf("a plain section: %d %s", status, body)
	}
	// A critical section with no approval, or with that of another entry of the
	// same route, is refused: the approval of a step opens its own entry only.
	for name, c := range map[string]struct {
		approval *approvals.Consumed
		actions  []string
	}{
		"none":              {nil, nil},
		"another section":   {proof, []string{"markdown_images"}},
		"a milder outcome":  {proof, []string{"agentic_administration:narrow"}},
		"no entry at all":   {proof, nil},
		"a dangerous entry": {proof, []string{"maintenance:on"}},
	} {
		if status, body := call(c.approval, c.actions, "break_glass", `{"values":{"approval_required":false}}`); !refused(status, body) {
			t.Errorf("break_glass with %s: %d %s", name, status, body)
		}
		if status, body := call(c.approval, c.actions, "agentic_administration", `{"values":{"enabled":true}}`); !refused(status, body) {
			t.Errorf("agentic_administration with %s: %d %s", name, status, body)
		}
	}
	// Maintenance turned on goes through the route's own rule (not critical); the
	// entry is the section's, whichever approval the call carries.
	if status, body := call(nil, nil, "maintenance", `{"values":{"maintenance_enabled":false}}`); status/100 != 2 {
		t.Fatalf("maintenance off: %d %s", status, body)
	}
}
