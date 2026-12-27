package plans_test

// A plan of the console assistant (ADR-0064 section 4): made under a run
// credential that names its grant row, with no client, and applied by its person
// in the console. Its grant is its own row, not a device session.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// assistantPerson seeds a browser session and a live grant for a person who
// holds the roles, and answers the person as the assistant's turn is.
func (h *harness) assistantPerson(roles ...string) (person, assistantgrant.Grant) {
	h.t.Helper()
	p := h.newPerson(roles...)
	var ref int64
	if err := h.pool.QueryRow(context.Background(), `
		INSERT INTO elitea_auth.browser_sessions (id, user_id, provider, expires_at, idle_timeout_seconds)
		VALUES ($1, $2, 'oidc', now() + interval '1 day', 0) RETURNING ref`,
		uuid.NewString()+uuid.NewString()[:32], p.UserID).Scan(&ref); err != nil {
		h.t.Fatal(err)
	}
	_, grant, err := assistantgrant.Issue(context.Background(), h.pool, assistantgrant.Request{
		TurnID: uuid.NewString(), Person: p.UserID, SessionRef: ref,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	p.Person = steprunner.Person{
		UserID: p.UserID, Email: p.Email, Kind: auth.CredentialKindRun, TokenID: grant.ID,
		Scopes: p.Scopes, AssistantGrant: grant.ID, AssistantTurn: grant.TurnID,
	}
	return p, grant
}

func TestTheAssistantMakesAPlanUnderItsOwnGrantWithNoClient(t *testing.T) {
	h := newHarness(t)
	p, grant := h.assistantPerson(adminaccess.RoleLLMManager)
	plan := h.make(p, "a")
	if plan.State != plans.StateReady {
		t.Fatalf("the plan is %s", plan.State)
	}
	if got := h.text(`SELECT client_id FROM elitea_auth.admin_plans WHERE id = $1`, plan.ID); got != plans.AssistantClientID {
		t.Fatalf("the plan is stored under client %q", got)
	}
	if got := h.text(`SELECT credential_kind FROM elitea_auth.admin_plans WHERE id = $1`, plan.ID); got != "run" {
		t.Fatalf("the plan is stored under credential %q", got)
	}
	if shown := h.show(p.Person, plan.ID); shown.State != plans.StateReady || !shown.ConsoleApply() {
		t.Fatalf("the plan of a live grant is %s (console apply %v) after a look", shown.State, shown.ConsoleApply())
	}
	// A grant that ends for any other reason than the panel's own ends the plan.
	if _, err := assistantgrant.Revoke(context.Background(), h.pool, grant.TurnID, assistantgrant.SessionEnd); err != nil {
		t.Fatal(err)
	}
	shown := h.show(p.Person, plan.ID)
	if shown.State != plans.StateExpired || shown.OutcomeCode != plans.CodeStaleGrant {
		t.Fatalf("after the grant ended for the session the plan is %s %s", shown.State, shown.OutcomeCode)
	}
}

// grantHash is the hash of the grant as the store reads it now.
func (h *harness) grantHash(p person, grant assistantgrant.Grant) string {
	h.t.Helper()
	hash, err := plans.PostgresGrants{Pool: h.pool, ConsoleAssistantOn: func(ctx context.Context) bool {
		state := h.state(ctx)
		return state.Enabled && state.AssistantEnabled && !state.ForcedOff
	}}.Hash(context.Background(), plans.GrantRef{PersonID: p.UserID, TokenID: grant.ID, Assistant: true})
	if err != nil {
		h.t.Fatal(err)
	}
	return hash
}

// The two ends that are the panel's own: the panel closes, the fifteen minutes
// pass. A plan lives by its own thirty minutes.
var panelEnds = map[string]func(h *harness, grant assistantgrant.Grant){
	"the panel closed": func(h *harness, grant assistantgrant.Grant) {
		if _, err := assistantgrant.Revoke(context.Background(), h.pool, grant.TurnID, assistantgrant.PanelClose); err != nil {
			h.t.Fatal(err)
		}
	},
	"the fifteen minutes passed": func(h *harness, grant assistantgrant.Grant) {
		h.exec(`UPDATE elitea_auth.admin_assistant_grants
		           SET created_at = now() - interval '20 minutes', expires_at = now() - interval '5 minutes' WHERE id = $1::uuid`, grant.ID)
	},
}

func TestAPlanOutlivesTheEndOfThePanelAndIsAppliedJustAfter(t *testing.T) {
	for name, end := range panelEnds {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			p, grant := h.assistantPerson(adminaccess.RoleLLMManager)
			plan := h.show(p.Person, h.make(p, "a").ID)
			before := h.grantHash(p, grant)
			end(h, grant)
			if after := h.grantHash(p, grant); after != before {
				t.Fatal("the hash of the grant changed with the end of the panel")
			}
			applied, err := h.svc.ApplyInConsole(context.Background(), h.consoleApply(p, plan))
			if err != nil || applied.State != plans.StateApplied || h.effects("a") != 1 {
				t.Fatalf("apply: %v %s, effects %d", err, applied.State, h.effects("a"))
			}
		})
	}
}

// Every other event after the end of the panel makes the plan stale. The
// triggers of the grant table reach only live grants, so each of these is read
// from the live facts.
func TestAnEventAfterThePanelEndedStalesThePlan(t *testing.T) {
	events := map[string]struct {
		do   func(h *harness, p person, grant assistantgrant.Grant)
		code string
	}{
		"the session is revoked": {func(h *harness, p person, grant assistantgrant.Grant) {
			h.exec(`UPDATE elitea_auth.browser_sessions SET revoked_at = now() WHERE ref = $1`, grant.SessionRef)
		}, plans.CodeStaleGrant},
		"the person is suspended": {func(h *harness, p person, _ assistantgrant.Grant) {
			h.exec(`UPDATE public.auth_core__user SET suspended = true WHERE id = $1`, p.UserID)
		}, ""},
		"a role is taken": {func(h *harness, p person, _ assistantgrant.Grant) {
			h.exec(`DELETE FROM public.auth_core__user_role WHERE user_id = $1`, p.UserID)
		}, plans.CodeStaleStandingSet},
		"the switch is turned off": {func(h *harness, _ person, _ assistantgrant.Grant) {
			h.set(func(state *agenticadmin.State) { state.AssistantEnabled = false })
		}, plans.CodeStaleGrant},
		"an elevation starts": {func(h *harness, p person, grant assistantgrant.Grant) {
			h.elevate(p, grant.SessionRef)
		}, plans.CodeStaleGrant},
	}
	for ended, end := range panelEnds {
		for event, want := range events {
			t.Run(ended+", then "+event, func(t *testing.T) {
				h := newHarness(t)
				p, grant := h.assistantPerson(adminaccess.RoleLLMManager)
				plan := h.show(p.Person, h.make(p, "a").ID)
				end(h, grant)
				want.do(h, p, grant)
				shown := h.show(p.Person, plan.ID)
				if shown.State != plans.StateExpired {
					t.Fatalf("the plan is %s", shown.State)
				}
				if want.code != "" && shown.OutcomeCode != want.code {
					t.Fatalf("the plan ended with %s, want %s", shown.OutcomeCode, want.code)
				}
				if _, err := h.svc.ApplyInConsole(context.Background(), h.consoleApply(p, plan)); err == nil {
					t.Fatal("a stale plan was applied")
				}
				if h.effects("a") != 0 {
					t.Fatal("a step ran")
				}
			})
		}
	}
}

// elevate starts an elevation of the person on the session, after the grant.
func (h *harness) elevate(p person, session int64) {
	h.t.Helper()
	var approver objectids.UserID
	if err := h.pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'Approver') RETURNING id`,
		fmt.Sprintf("approver-%d@autotest.local", dbSeq.Add(1))).Scan(&approver); err != nil {
		h.t.Fatal(err)
	}
	h.exec(`INSERT INTO public.auth_core__user_role (user_id, role_id)
	        SELECT $1, id FROM public.auth_core__role WHERE name = $2 AND mode = 'administration'`, approver, adminaccess.RoleSuperAdmin)
	appender, err := securityaudit.NewPostgresAppender("elitea-main/plans-test")
	if err != nil {
		h.t.Fatal(err)
	}
	if err := pgx.BeginFunc(context.Background(), h.pool, func(tx pgx.Tx) error {
		_, err := adminaccess.StartElevation(context.Background(), tx, appender, adminaccess.ElevationStart{
			UserID: p.UserID, BrowserSessionRef: session, Level: adminaccess.ElevationLevelAdmin,
			Path: adminaccess.ElevationPathApproved, ReasonCode: adminaccess.ElevationReasonIncident,
			Reason: "a plan test", ApproverUserID: approver, At: time.Now().Add(time.Second), Duration: time.Hour,
		})
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
}

// The row of a grant an open plan still refers to is kept by the housekeeping
// pass, whatever its age; a day is far more than the thirty minutes of a plan.
func TestHousekeepingKeepsTheGrantOfAnOpenPlan(t *testing.T) {
	h := newHarness(t)
	p, grant := h.assistantPerson(adminaccess.RoleLLMManager)
	plan := h.make(p, "a")
	h.exec(`UPDATE elitea_auth.admin_assistant_grants
	           SET created_at = now() - interval '3 days 20 minutes', expires_at = now() - interval '3 days 5 minutes' WHERE id = $1::uuid`, grant.ID)
	if _, err := assistantgrant.Housekeep(context.Background(), h.pool); err != nil {
		t.Fatal(err)
	}
	if h.scalar(`SELECT count(*) FROM elitea_auth.admin_assistant_grants WHERE id = $1::uuid`, grant.ID) != 1 {
		t.Fatal("the grant of an open plan was removed")
	}
	if _, err := h.svc.Discard(context.Background(), inBrowser(p), plan.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := assistantgrant.Housekeep(context.Background(), h.pool); err != nil {
		t.Fatal(err)
	}
	if h.scalar(`SELECT count(*) FROM elitea_auth.admin_assistant_grants WHERE id = $1::uuid`, grant.ID) != 0 {
		t.Fatal("the grant of a closed plan was kept")
	}
}

func TestOnlyTheAssistantsTurnMakesAPlanWithNoClient(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	// An mcp credential with no client, and a run credential with no grant.
	for name, mutate := range map[string]func(*steprunner.Person){
		"mcp without a client":  func(x *steprunner.Person) { x.ClientID = "" },
		"run without its grant": func(x *steprunner.Person) { x.Kind, x.ClientID = auth.CredentialKindRun, "" },
	} {
		in := h.newPlan(p, stepSpec{label: "a"})
		mutate(&in.Person)
		if _, _, err := h.svc.Create(context.Background(), in); err == nil {
			t.Errorf("%s: a plan was made", name)
		}
	}
}
