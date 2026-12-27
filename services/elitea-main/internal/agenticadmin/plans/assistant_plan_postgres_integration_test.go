package plans_test

// A plan of the console assistant (ADR-0064 section 4): made under a run
// credential that names its grant row, with no client, and applied by its person
// in the console. Its grant is its own row, not a device session.

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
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
	if shown := h.show(p.Person, plan.ID); shown.State != plans.StateReady {
		t.Fatalf("the plan of a live grant is %s after a look", shown.State)
	}
	// The grant ends (the panel closes): the plan is stale and says so.
	if _, err := assistantgrant.Revoke(context.Background(), h.pool, grant.TurnID, assistantgrant.PanelClose); err != nil {
		t.Fatal(err)
	}
	shown := h.show(p.Person, plan.ID)
	if shown.State != plans.StateExpired || shown.OutcomeCode != plans.CodeStaleGrant {
		t.Fatalf("after the grant ended the plan is %s %s", shown.State, shown.OutcomeCode)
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
