package api

// plan_user_lifecycle from the plan to the rows, through the finished router over
// PostgreSQL (ADR-0064 decision 3; story M2.6, issue 3834): the suspension, the
// reactivation and the removal of people with the console's own routes deciding,
// the end of a person's plans with the person, and what the kill switch does to
// the pending plans and the sessions of a client.

import (
	"context"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/consolemode"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

func (j *journey) suspended(email string) string {
	j.t.Helper()
	return j.text(`SELECT suspended::text FROM public.auth_core__user WHERE email = $1`, email)
}

func (j *journey) planRow(planID string) string {
	j.t.Helper()
	return j.text(`SELECT state || '|' || outcome_code FROM elitea_auth.admin_plans WHERE id = $1`, planID)
}

func TestJourneyASuspensionIsDangerousAndAReactivationIsNot(t *testing.T) {
	j := newJourney(t)
	alice := j.user("alice-lifecycle@example.org")
	planID, made := j.plan("plan_user_lifecycle", `{"action":"suspend","users":[{"user_id":"`+alice.String()+`"}]}`)
	if made["level"] != "dangerous" {
		t.Fatalf("%v", made)
	}
	if j.suspended("alice-lifecycle@example.org") != "false" {
		t.Fatal("planning suspended the account")
	}
	j.confirmAndApply(planID)
	if j.suspended("alice-lifecycle@example.org") != "true" {
		t.Fatal("the account was not suspended")
	}
	// The reactivation is an ordinary plan: the client applies it when asked.
	back, madeBack := j.plan("plan_user_lifecycle", `{"action":"reactivate","users":[{"email":"alice-lifecycle@example.org"}]}`)
	if madeBack["level"] != "none" {
		t.Fatalf("%v", madeBack)
	}
	applied, status := j.callTool(j.token, "apply_plan", `{"plan_id":"`+back+`"}`)
	if applied == nil || applied.IsError || applied.StructuredContent["state"] != "applied" {
		t.Fatalf("apply: http %d %+v receipts %v", status, applied, j.receipts(back))
	}
	if j.suspended("alice-lifecycle@example.org") != "false" {
		t.Fatal("the account was not reactivated")
	}
}

func TestJourneyARemovalGoesThroughTheConsolesDeleteAndNeedsTheConfirmation(t *testing.T) {
	j := newJourney(t)
	alice := j.user("alice-removed@example.org")
	planID, made := j.plan("plan_user_lifecycle", `{"action":"remove","users":[{"user_id":"`+alice.String()+`"}]}`)
	if made["level"] != "dangerous" {
		t.Fatalf("%v", made)
	}
	answer := j.do(adminMCPRequest{token: j.token, headers: map[string]string{"MCP-Protocol-Version": "2025-11-25"},
		body: `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"apply_plan","arguments":{"plan_id":"` + planID + `"}}}`})
	if !needsThePerson(answer.Body.String()) || j.text(`SELECT count(*)::text FROM public.auth_core__user WHERE email = 'alice-removed@example.org'`) != "1" {
		t.Fatalf("an unconfirmed removal was applied: %s", answer.Body.String())
	}
	j.confirmAndApply(planID)
	if j.text(`SELECT count(*)::text FROM public.auth_core__user WHERE email = 'alice-removed@example.org'`) != "0" {
		t.Fatal("the account was not removed")
	}
}

// The only administrator is refused while planning, with the route's code, and
// the route itself refuses the same call when it is made without the plan.
func TestJourneyTheLastAdministratorIsRefusedAtPlanAndByTheRoute(t *testing.T) {
	j := newJourney(t)
	// The rule counts the holders of the administration role: this person is the
	// only one.
	j.exec(`INSERT INTO public.auth_core__user_role (user_id, role_id)
		SELECT $1, id FROM public.auth_core__role WHERE mode = 'administration' AND name = 'admin'`, j.person)
	for _, action := range []string{"suspend", "remove"} {
		answer, _ := j.callTool(j.token, "plan_user_lifecycle", `{"action":"`+action+`","users":[{"user_id":"`+j.person.String()+`"}]}`)
		if answer == nil || !answer.IsError || !strings.Contains(answer.code()+" "+answer.Content[0].Text, "last_administrator") {
			t.Fatalf("%s: %+v", action, answer)
		}
	}
	if j.text(`SELECT count(*)::text FROM elitea_auth.admin_plans WHERE tool = 'plan_user_lifecycle'`) != "0" {
		t.Fatal("a plan row exists")
	}
	// The route, called as a step would call it: the console decides.
	user, err := steprunner.Person{
		UserID: j.person, Email: "agent-admin@autotest.local", Kind: auth.CredentialKindSession, BrowserSessionRef: 1,
	}.User()
	if err != nil {
		t.Fatal(err)
	}
	reply, err := newRouterCaller(j.router).Call(t.Context(), adminmcp.RouteCall{
		User: user, Method: http.MethodPut, Route: "/api/v2/console/user_suspend/{mode}/{userID}",
		Path: map[string]string{"mode": consolemode.URLModeAdministration, "userID": j.person.String()}, Body: []byte(`{"suspended":true}`),
		Reason: adminaccess.ReasonInput{Code: "other", Text: "an end to end test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Status != http.StatusConflict || !strings.Contains(string(reply.Body), adminaccess.CodeLastAdministrator) {
		t.Fatalf("the route answered %d %s", reply.Status, reply.Body)
	}
	if j.suspended("agent-admin@autotest.local") != "false" {
		t.Fatal("the last administrator was suspended")
	}
}

// Suspending the planning person's own account, when another administrator
// remains, ends the person's open plans with it: the suspension expires them in
// its own transaction.
func TestJourneySuspendingTheOwnAccountExpiresTheOpenPlans(t *testing.T) {
	j := newJourney(t)
	second := j.user("second-administrator@example.org")
	j.grant(second, "second-administrator", adminaccess.AdminAuthUsers)
	j.exec(`DELETE FROM centry.platform_config WHERE section = 'branding'`)
	open, _ := j.plan("plan_branding_and_email", `{"branding":{"values":{"product_name":"Never applied"}}}`)
	alice := j.user("alice-open@example.org")
	other, _ := j.plan("plan_user_lifecycle", `{"action":"suspend","users":[{"user_id":"`+alice.String()+`"}]}`)
	own, made := j.plan("plan_user_lifecycle", `{"action":"suspend","users":[{"user_id":"`+j.person.String()+`"}]}`)
	if made["level"] != "dangerous" {
		t.Fatalf("%v", made)
	}
	j.confirmAndApply(own)
	if j.suspended("agent-admin@autotest.local") != "true" {
		t.Fatal("the account was not suspended")
	}
	for _, id := range []string{open, other} {
		if got := j.planRow(id); got != "expired|"+plans.CodePersonSuspended {
			t.Errorf("the plan %s is %q", id, got)
		}
	}
	if j.platformValue("branding", "product_name") != "absent" {
		t.Fatal("a plan of a suspended person was applied")
	}
	if j.suspended("alice-open@example.org") != "false" {
		t.Fatal("an open plan of the suspended person ran")
	}
}

// V10: with the setting turned off while plans are pending and a client holds a
// token, the next call is refused, the plans are expired and the sessions of the
// client are revoked, and a token of before never works again.
func TestJourneyTurningAgenticAdministrationOffMidTurn(t *testing.T) {
	j := newJourney(t)
	alice := j.user("alice-v10@example.org")
	suspendPlan, _ := j.plan("plan_user_lifecycle", `{"action":"suspend","users":[{"user_id":"`+alice.String()+`"}]}`)
	j.exec(`DELETE FROM centry.platform_config WHERE section = 'branding'`)
	brandingPlan, _ := j.plan("plan_branding_and_email", `{"branding":{"values":{"product_name":"Never applied"}}}`)

	store := nativeauth.NewStore(j.pool, nativeauth.Config{})
	revoked := int64(-1)
	agenticadmin.ResetHooks()
	t.Cleanup(agenticadmin.ResetHooks)
	agenticadmin.OnNarrowed(plans.ExpireOnSwitchOff(j.pool, nil))
	agenticadmin.OnNarrowed(func(ctx context.Context, narrowing agenticadmin.Narrowing) error {
		if !narrowing.EnabledOff {
			return nil
		}
		count, err := store.RevokeAudience(ctx, nativeauth.AdminMCPPath)
		revoked = count
		return err
	})

	if answer, _ := j.callTool(j.token, "whoami", `{}`); answer == nil || answer.IsError {
		t.Fatalf("the control: the client is admitted: %+v", answer)
	}
	j.enable(false)
	if err := agenticadmin.NotifyNarrowed(t.Context(), agenticadmin.Narrowing{EnabledOff: true}, nil); err != nil {
		t.Fatal(err)
	}
	// The sessions are revoked with the switch-off, so the call is refused as a
	// session that ended (401) or as a surface that is off (404), never served.
	if response := j.do(adminMCPRequest{token: j.token}); response.Code != http.StatusNotFound && response.Code != http.StatusUnauthorized {
		t.Fatalf("the next call = %d %s", response.Code, response.Body.String())
	}
	for _, id := range []string{suspendPlan, brandingPlan} {
		if got := j.planRow(id); got != "expired|"+plans.CodeKillSwitch {
			t.Errorf("the plan %s is %q", id, got)
		}
	}
	if revoked < 1 {
		t.Fatalf("%d sessions were revoked", revoked)
	}
	// Turned on again, the token of before is revoked and the plans stay expired.
	j.enable(true)
	if response := j.do(adminMCPRequest{token: j.token}); response.Code == http.StatusOK {
		t.Fatalf("a token of before the switch-off works again: %d", response.Code)
	}
	if j.suspended("alice-v10@example.org") != "false" || j.platformValue("branding", "product_name") != "absent" {
		t.Fatal("a plan of before the switch-off was applied")
	}
}

// The accounts of the platform itself are not people the tool acts on, whatever the
// case of their address: the pattern is the one of the token validator, matched on
// the lower-cased address.
func TestJourneyThePlatformsOwnAccountsAreNeverPlanned(t *testing.T) {
	j := newJourney(t)
	for _, address := range []string{"System@Centry.User", "SYSTEM_USER_7@CENTRY.USER", "system_user_0b1c2d3e-0000-4000-8000-000000000001@Centry.User"} {
		id := j.user(address)
		for _, action := range []string{"suspend", "remove"} {
			answer, _ := j.callTool(j.token, "plan_user_lifecycle", `{"action":"`+action+`","users":[{"user_id":"`+id.String()+`"}]}`)
			if answer == nil || !answer.IsError {
				t.Fatalf("%s of the platform account %s was planned: %+v", action, address, answer)
			}
		}
	}
	if j.text(`SELECT count(*)::text FROM elitea_auth.admin_plans WHERE tool = 'plan_user_lifecycle'`) != "0" {
		t.Fatal("a plan row exists")
	}
}
