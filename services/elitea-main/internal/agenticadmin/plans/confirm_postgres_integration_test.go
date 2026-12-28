package plans_test

// The confirmation of a plan and the apply from the console (ADR-0064 section 5;
// story M1.2, issue 3821), over a real store, resolver and step runner.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

var maintenance = adminaccess.ReasonInput{Code: adminaccess.ReasonMaintenance, Text: "the quarterly clean-up"}

// inBrowser is the same person on the plan page.
func inBrowser(p person) steprunner.Person {
	return steprunner.Person{UserID: p.UserID, Email: p.Email, Kind: auth.CredentialKindForm, BrowserSessionRef: 7}
}

func (h *harness) create(p person, steps ...stepSpec) plans.Plan {
	h.t.Helper()
	return h.createWith(p, nil, steps...)
}

func (h *harness) createWith(p person, change func(*plans.NewPlan), steps ...stepSpec) plans.Plan {
	h.t.Helper()
	in := h.newPlan(p, steps...)
	if change != nil {
		change(&in)
	}
	made, _, err := h.svc.Create(context.Background(), in)
	if err != nil {
		h.t.Fatalf("create: %v", err)
	}
	return h.show(inBrowser(p), made.ID)
}

func (h *harness) show(p steprunner.Person, id string) plans.Plan {
	h.t.Helper()
	plan, err := h.svc.Show(context.Background(), p, id)
	if err != nil {
		h.t.Fatalf("show: %v", err)
	}
	return plan
}

func grantsAccess(in *plans.NewPlan) { in.Steps[0].GrantsAccess = true }

func (h *harness) confirmation(p person, plan plans.Plan) plans.ConfirmInput {
	return plans.ConfirmInput{
		Person: inBrowser(p), PlanID: plan.ID, Method: plans.ConfirmedOnPage, Digest: plan.Digest, TypedName: targetName, Reason: maintenance,
	}
}

func (h *harness) confirmed(id string) int {
	return h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_confirmations WHERE plan_id = $1`, id)
}

func TestAConfirmedPlanIsAppliedByItsClientWithTheReasonOfThePerson(t *testing.T) {
	for name, change := range map[string]func(*plans.NewPlan){"dangerous": nil, "access": grantsAccess} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			p := h.newPerson(adminaccess.RoleLLMManager)
			plan := h.createWith(p, change, stepSpec{label: "a", dangerous: name == "dangerous"})
			if string(plan.Level) != name || plan.Digest == "" || plan.Target.Name != targetName || plan.Confirmation != nil {
				t.Fatalf("the plan is shown as %+v", plan)
			}
			if _, err := h.apply(p, plan.ID); !errors.Is(err, plans.ErrConfirmationRequired) {
				t.Fatalf("applied without a confirmation: %v", err)
			}
			shown, err := h.svc.Confirm(context.Background(), h.confirmation(p, plan))
			if err != nil || shown.Confirmation == nil || shown.State != plans.StateReady {
				t.Fatalf("confirm: %v %+v", err, shown)
			}
			if h.effects("a") != 0 {
				t.Fatal("the confirmation applied the plan")
			}
			done, err := h.apply(p, plan.ID)
			if err != nil || done.State != plans.StateApplied || h.effects("a") != 1 {
				t.Fatalf("apply after the confirmation: %v %s", err, done.State)
			}
			rows := h.audit.withPlan(plan.ID)
			row := rows[len(rows)-1]
			if row.ReasonCode != maintenance.Code || row.Reason != maintenance.Text || row.CredentialKind != string(auth.CredentialKindMCP) {
				t.Fatalf("the row of the step: %+v", row)
			}
			if h.confirmed(plan.ID) != 0 {
				t.Fatal("the confirmation outlived its plan")
			}
		})
	}
}

func TestTheConfirmationHoldsForItsPersonClientTokenAndContentOnly(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.create(p, stepSpec{label: "a", dangerous: true})

	stranger := h.newPerson(adminaccess.RoleLLMManager)
	in := h.confirmation(p, plan)
	in.Person = inBrowser(stranger)
	if _, err := h.svc.Confirm(ctx, in); !errors.Is(err, plans.ErrNotFound) {
		t.Fatalf("another person confirmed: %v", err)
	}
	in = h.confirmation(p, plan)
	in.Digest = strings.Repeat("0", 64)
	if _, err := h.svc.Confirm(ctx, in); !errors.Is(err, plans.ErrChanged) {
		t.Fatalf("a digest of other content: %v", err)
	}
	// A client never confirms by the method of the page, and the page not by the
	// method of a form.
	in = h.confirmation(p, plan)
	in.Person = p.Person
	if _, err := h.svc.Confirm(ctx, in); !errors.Is(err, plans.ErrNotConfirmable) {
		t.Fatalf("a client confirmed as the page: %v", err)
	}
	in = h.confirmation(p, plan)
	in.Method = plans.ConfirmedInForm
	if _, err := h.svc.Confirm(ctx, in); !errors.Is(err, plans.ErrNotConfirmable) {
		t.Fatalf("the page confirmed as a form: %v", err)
	}
	if h.confirmed(plan.ID) != 0 {
		t.Fatal("a refused confirmation was recorded")
	}

	if _, err := h.svc.Confirm(ctx, h.confirmation(p, plan)); err != nil {
		t.Fatal(err)
	}
	// Another sign-in of the same person and the same client.
	again := h.sessionFor(p.UserID, p.Email, clientID)
	if _, err := h.apply(again, plan.ID); !errors.Is(err, plans.ErrOtherClient) {
		t.Fatalf("another token: %v", err)
	}
	for column, value := range map[string]string{"client_id": "other.client", "token_id": "999999", "person_id": "00000000-0000-0000-0000-000000999999"} {
		h.exec(`UPDATE elitea_auth.admin_plan_confirmations SET ` + column + ` = '` + value + `'`)
		if _, err := h.apply(p, plan.ID); !errors.Is(err, plans.ErrConfirmationRequired) {
			t.Fatalf("a confirmation of another %s: %v", column, err)
		}
		if _, err := h.svc.Confirm(ctx, h.confirmation(p, plan)); err != nil {
			t.Fatal(err)
		}
	}
	// The content changed after the person confirmed it.
	h.exec(`UPDATE elitea_auth.admin_plans SET fingerprints = '{"0":"changed"}' WHERE id = $1`, plan.ID)
	if _, err := h.apply(p, plan.ID); !errors.Is(err, plans.ErrConfirmationRequired) {
		t.Fatalf("a confirmation of other content: %v", err)
	}
	if h.effects("a") != 0 {
		t.Fatal("the step ran")
	}
}

func TestAFormNeverConfirmsAPlanThatGrantsAccess(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	access := h.createWith(p, grantsAccess, stepSpec{label: "a", dangerous: true})
	in := h.confirmation(p, access)
	in.Person, in.Method = p.Person, plans.ConfirmedInForm
	if _, err := h.svc.Confirm(context.Background(), in); !errors.Is(err, plans.ErrNotConfirmable) {
		t.Fatalf("a form confirmed an access plan: %v", err)
	}
	// Even a row that says so does not count.
	if _, err := h.svc.Confirm(context.Background(), h.confirmation(p, access)); err != nil {
		t.Fatal(err)
	}
	h.exec(`UPDATE elitea_auth.admin_plan_confirmations SET method = 'form'`)
	if _, err := h.apply(p, access.ID); !errors.Is(err, plans.ErrConfirmationRequired) {
		t.Fatalf("applied on the answer of a form: %v", err)
	}

	dangerous := h.create(p, stepSpec{label: "b", dangerous: true})
	in = h.confirmation(p, dangerous)
	in.Person, in.Method = p.Person, plans.ConfirmedInForm
	if _, err := h.svc.Confirm(context.Background(), in); err != nil {
		t.Fatalf("a form for a dangerous plan: %v", err)
	}
	if done, err := h.apply(p, dangerous.ID); err != nil || done.State != plans.StateApplied {
		t.Fatalf("apply: %v", err)
	}
}

func TestAWrongTypedNameIsRefusedAndRaised(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.create(p, stepSpec{label: "a", dangerous: true})
	critical := h.create(p, stepSpec{label: "c", critical: true})
	for i, typed := range []string{"", "team blue", "Team Blue 2"} {
		in := h.confirmation(p, plan)
		in.TypedName = typed
		if _, err := h.svc.Confirm(ctx, in); !errors.Is(err, plans.ErrNameMismatch) {
			t.Fatalf("typed %q: %v", typed, err)
		}
		apply := h.consoleApply(p, critical)
		apply.TypedName = typed
		if _, err := h.svc.ApplyInConsole(ctx, apply); !errors.Is(err, plans.ErrNameMismatch) {
			t.Fatalf("console, typed %q: %v", typed, err)
		}
		if n := h.signals.count(accesssignal.KindAgentAdminRefused); n != 2*(i+1) {
			t.Fatalf("%d refusal signals: %s", n, h.signals.text())
		}
	}
	if !strings.Contains(h.signals.text(), plans.ReasonNameMismatch) {
		t.Fatalf("the signal does not say why: %s", h.signals.text())
	}
	if h.confirmed(plan.ID) != 0 || h.effects("c") != 0 || h.state0(critical.ID) != "ready" {
		t.Fatal("a wrong name did something")
	}
}

func TestAConfirmationNeedsAReasonAndWorkingWrites(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.create(p, stepSpec{label: "a", dangerous: true})
	in := h.confirmation(p, plan)
	in.Reason = adminaccess.ReasonInput{}
	var refused *steprunner.Refused
	if _, err := h.svc.Confirm(ctx, in); !errors.As(err, &refused) || refused.Code != adminaccess.CodeReasonRequired {
		t.Fatalf("no reason: %v", err)
	}
	h.elevated.Store(true)
	if _, err := h.svc.Confirm(ctx, h.confirmation(p, plan)); !errors.As(err, &refused) || refused.Reason != steprunner.ReasonElevationActive {
		t.Fatalf("under an elevation: %v", err)
	}
	h.elevated.Store(false)
	h.set(func(s *agenticadmin.State) { s.WritesEnabled = false })
	if _, err := h.svc.Confirm(ctx, h.confirmation(p, plan)); !errors.Is(err, plans.ErrWritesDisabled) {
		t.Fatalf("with writes off: %v", err)
	}
	if h.confirmed(plan.ID) != 0 {
		t.Fatal("a refused confirmation was recorded")
	}
}

func (h *harness) consoleApply(p person, plan plans.Plan) plans.ConsoleApplyInput {
	return plans.ConsoleApplyInput{
		Person: inBrowser(p), PlanID: plan.ID, Digest: plan.Digest, TypedName: targetName, Reason: maintenance, SignedInRecently: true,
	}
}

func TestACriticalPlanIsAppliedInTheConsoleWithARecentSignIn(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.create(p, stepSpec{label: "a", critical: true}, stepSpec{label: "b"})
	if !plan.ConsoleApply() || plan.NeedsConfirmation() {
		t.Fatalf("the plan is %+v", plan)
	}
	// Nothing a client does applies it, whatever the store holds.
	if _, err := h.svc.Confirm(ctx, h.confirmation(p, plan)); !errors.Is(err, plans.ErrNotConfirmable) {
		t.Fatalf("a critical plan was confirmed: %v", err)
	}
	h.exec(`INSERT INTO elitea_auth.admin_plan_confirmations (plan_id, person_id, client_id, token_id, method, plan_digest, reason_code)
	        VALUES ($1, $2, $3, $4, 'page', $5, 'maintenance')`, plan.ID, plan.PersonID, plan.ClientID, plan.TokenID, plan.Digest)
	if _, err := h.apply(p, plan.ID); !isApprovalRefusal(err, plans.ReasonApprovalOff) {
		t.Fatalf("a client applied a critical plan: %v", err)
	}

	var refused *steprunner.Refused
	for name, change := range map[string]func(*plans.ConsoleApplyInput){
		adminaccess.CodeReauthenticationRequired: func(in *plans.ConsoleApplyInput) { in.SignedInRecently = false },
		adminaccess.CodeReasonRequired:           func(in *plans.ConsoleApplyInput) { in.Reason = adminaccess.ReasonInput{} },
	} {
		in := h.consoleApply(p, plan)
		change(&in)
		if _, err := h.svc.ApplyInConsole(ctx, in); !errors.As(err, &refused) || refused.Code != name {
			t.Fatalf("%s: %v", name, err)
		}
	}
	h.elevated.Store(true)
	if _, err := h.svc.ApplyInConsole(ctx, h.consoleApply(p, plan)); !errors.As(err, &refused) || refused.Reason != steprunner.ReasonElevationActive {
		t.Fatalf("applied by an elevated person: %v", err)
	}
	h.elevated.Store(false)
	in := h.consoleApply(p, plan)
	in.Digest = strings.Repeat("0", 64)
	if _, err := h.svc.ApplyInConsole(ctx, in); !errors.Is(err, plans.ErrChanged) {
		t.Fatalf("other content than the page showed: %v", err)
	}
	stranger := h.newPerson(adminaccess.RoleLLMManager)
	in = h.consoleApply(p, plan)
	in.Person = inBrowser(stranger)
	if _, err := h.svc.ApplyInConsole(ctx, in); !errors.Is(err, plans.ErrNotFound) {
		t.Fatalf("another person: %v", err)
	}
	in = h.consoleApply(p, plan)
	in.Person = p.Person
	if _, err := h.svc.ApplyInConsole(ctx, in); !errors.Is(err, plans.ErrNotConfirmable) {
		t.Fatalf("a client through the console path: %v", err)
	}
	if h.state0(plan.ID) != "ready" || h.effects("a") != 0 {
		t.Fatalf("a refused apply left the plan %s", h.state0(plan.ID))
	}

	before := len(h.audit.withPlan(plan.ID))
	done, err := h.svc.ApplyInConsole(ctx, h.consoleApply(p, plan))
	if err != nil || done.State != plans.StateApplied || h.effects("a") != 1 || h.effects("b") != 1 {
		t.Fatalf("console apply: %v %s", err, done.State)
	}
	rows := h.audit.withPlan(plan.ID)[before:]
	if len(rows) != 2 {
		t.Fatalf("%d rows for two steps", len(rows))
	}
	for _, row := range rows {
		if row.CredentialKind != string(auth.CredentialKindForm) || row.Via != audit.ViaMCP || row.CriticalApply != audit.CriticalApplyConsole ||
			row.MCPClient != clientID || row.ReasonCode != maintenance.Code {
			t.Fatalf("the row of a console step: %+v", row)
		}
	}
	// A second press answers the first result.
	if again, err := h.svc.ApplyInConsole(ctx, h.consoleApply(p, plan)); err != nil || again.State != plans.StateApplied || h.effects("a") != 1 {
		t.Fatalf("a second apply: %v", err)
	}
}

func TestThePlanPageAppliesOnlyWhatOnlyTheConsoleApplies(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	for _, plan := range []plans.Plan{h.create(p, stepSpec{label: "a"}), h.create(p, stepSpec{label: "b", dangerous: true})} {
		if _, err := h.svc.ApplyInConsole(context.Background(), h.consoleApply(p, plan)); !errors.Is(err, plans.ErrNotConfirmable) {
			t.Fatalf("%s: %v", plan.Level, err)
		}
	}
	if h.effects("a")+h.effects("b") != 0 {
		t.Fatal("a step ran")
	}
}

func TestADeclinedPlanIsDiscardedAndRaised(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p := h.newPerson(adminaccess.RoleLLMManager)
	harmless := h.create(p, stepSpec{label: "n"})
	if _, err := h.svc.Decline(ctx, inBrowser(p), harmless.ID); err != nil {
		t.Fatal(err)
	}
	if n := h.signals.count(accesssignal.KindAgentAdminConfirmationDeclined); n != 0 {
		t.Fatal("a plan that waited for nobody was declined")
	}
	for i, step := range []stepSpec{{label: "a", dangerous: true}, {label: "b", critical: true}} {
		plan := h.create(p, step)
		stranger := h.newPerson(adminaccess.RoleLLMManager)
		if _, err := h.svc.Decline(ctx, inBrowser(stranger), plan.ID); !errors.Is(err, plans.ErrNotFound) {
			t.Fatalf("another person: %v", err)
		}
		if step.dangerous {
			if _, err := h.svc.Confirm(ctx, h.confirmation(p, plan)); err != nil {
				t.Fatal(err)
			}
		}
		done, err := h.svc.Decline(ctx, inBrowser(p), plan.ID)
		if err != nil || done.State != plans.StateDiscarded || h.confirmed(plan.ID) != 0 {
			t.Fatalf("decline: %v %s", err, done.State)
		}
		if n := h.signals.count(accesssignal.KindAgentAdminConfirmationDeclined); n != i+1 {
			t.Fatalf("%d decline signals: %s", n, h.signals.text())
		}
		// Twice is one no.
		if _, err := h.svc.Decline(ctx, inBrowser(p), plan.ID); err != nil {
			t.Fatal(err)
		}
		if n := h.signals.count(accesssignal.KindAgentAdminConfirmationDeclined); n != i+1 {
			t.Fatal("a second discard raised it again")
		}
		if _, err := h.apply(p, plan.ID); !errors.Is(err, plans.ErrTerminal) && !errors.Is(err, plans.ErrConfirmationRequired) {
			t.Fatalf("apply after the decline: %v", err)
		}
	}
}

func TestAPlanThatNeedsItsPersonNamesItsTarget(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	in := h.newPlan(p, stepSpec{label: "a", dangerous: true})
	in.Target.Name = ""
	if _, _, err := h.svc.Create(context.Background(), in); !errors.Is(err, plans.ErrInvalid) {
		t.Fatalf("a dangerous plan with nothing to type: %v", err)
	}
}
