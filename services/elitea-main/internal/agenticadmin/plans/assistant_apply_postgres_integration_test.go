package plans_test

// What a plan of the console assistant asks before it is applied (ADR-0064
// section 4, issue 3831). Its credential is the run's, so only its person's
// browser session can apply it, in the console; and it asks the same as the same
// plan from an MCP client, or more.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
)

// (a) Nobody but the browser session of the plan's own person applies it, and
// nothing the run holds reaches apply, confirm or discard.
func TestOnlyTheBrowserSessionOfThePersonAppliesAPlanOfTheAssistant(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p, _ := h.assistantPerson(adminaccess.RoleLLMManager)
	plan := h.show(p.Person, h.make(p, "a").ID)
	untouched := func(what string) {
		t.Helper()
		if h.state0(plan.ID) != "ready" || h.effects("a") != 0 {
			t.Fatalf("%s left the plan %s, effects %d", what, h.state0(plan.ID), h.effects("a"))
		}
	}

	// The run's own credential (the grant): apply, confirm, discard, and the
	// console path.
	if _, err := h.apply(p, plan.ID); err == nil {
		t.Fatal("the run credential applied its own plan")
	}
	untouched("apply by the run credential")
	in := h.consoleApply(p, plan)
	in.Person = p.Person
	if _, err := h.svc.ApplyInConsole(ctx, in); !errors.Is(err, plans.ErrNotConfirmable) {
		t.Fatalf("the run credential through the console path: %v", err)
	}
	untouched("the console path by the run credential")
	confirm := h.confirmation(p, plan)
	confirm.Person = p.Person
	if _, err := h.svc.Confirm(ctx, confirm); err == nil {
		t.Fatal("the run credential confirmed its own plan")
	}
	untouched("confirm by the run credential")
	if _, err := h.svc.Discard(ctx, p.Person, plan.ID); !errors.Is(err, plans.ErrNotConfirmable) {
		t.Fatalf("the run credential discarded its own plan: %v", err)
	}
	untouched("discard by the run credential")

	// A second administrator's browser session finds no such plan.
	stranger := h.newPerson(adminaccess.RoleLLMManager)
	in = h.consoleApply(p, plan)
	in.Person = inBrowser(stranger)
	if _, err := h.svc.ApplyInConsole(ctx, in); !errors.Is(err, plans.ErrNotFound) {
		t.Fatalf("another administrator: %v", err)
	}
	untouched("apply by another administrator")
	if _, err := h.svc.Discard(ctx, inBrowser(stranger), plan.ID); !errors.Is(err, plans.ErrNotFound) {
		t.Fatalf("another administrator discarded the plan: %v", err)
	}
	untouched("discard by another administrator")

	// Its own person's browser session does.
	done, err := h.svc.ApplyInConsole(ctx, h.consoleApply(p, plan))
	if err != nil || done.State != plans.StateApplied || h.effects("a") != 1 {
		t.Fatalf("the person's own apply: %v %s", err, done.State)
	}
}

// class is what a refusal is, apart from its text.
func class(err error) string {
	var refused *steprunner.Refused
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, plans.ErrNameMismatch):
		return "name"
	case errors.Is(err, plans.ErrChanged):
		return "changed"
	case errors.Is(err, plans.ErrNotConfirmable):
		return "not confirmable"
	case errors.As(err, &refused):
		return "refused:" + refused.Code
	}
	return err.Error()
}

// (b) A plan of the assistant asks for what the same plan of an MCP client asks
// for, or more: its typed name, its reason, its digest, a recent sign-in and no
// running elevation.
func TestAPlanOfTheAssistantAsksWhatThePlanOfAClientAsks(t *testing.T) {
	shapes := map[string]struct {
		change func(*plans.NewPlan)
		spec   stepSpec
		// A client confirms these before it applies; it applies the others in
		// the console only.
		clientConfirms bool
	}{
		"dangerous": {nil, stepSpec{label: "a", dangerous: true}, true},
		"access":    {grantsAccess, stepSpec{label: "a", dangerous: true}, true},
		"critical":  {nil, stepSpec{label: "a", critical: true}, false},
	}
	for name, shape := range shapes {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			ctx := context.Background()
			client := h.newPerson(adminaccess.RoleLLMManager)
			clientPlan := h.createWith(client, shape.change, shape.spec)
			assistant, _ := h.assistantPerson(adminaccess.RoleLLMManager)
			mine := h.show(assistant.Person, h.createWith(assistant, shape.change, shape.spec).ID)
			if mine.Level != clientPlan.Level || mine.Target.Name != clientPlan.Target.Name {
				t.Fatalf("the plans differ: %+v and %+v", mine, clientPlan)
			}

			// The same weakened answers, asked of each.
			weaken := map[string]func(*plans.ConfirmInput, *plans.ConsoleApplyInput){
				"a wrong name": func(c *plans.ConfirmInput, a *plans.ConsoleApplyInput) {
					c.TypedName, a.TypedName = "not the name", "not the name"
				},
				"no reason": func(c *plans.ConfirmInput, a *plans.ConsoleApplyInput) {
					c.Reason, a.Reason = adminaccess.ReasonInput{}, adminaccess.ReasonInput{}
				},
				"another digest": func(c *plans.ConfirmInput, a *plans.ConsoleApplyInput) {
					c.Digest, a.Digest = strings.Repeat("0", 64), strings.Repeat("0", 64)
				},
			}
			for what, change := range weaken {
				confirm := h.confirmation(client, clientPlan)
				apply := h.consoleApply(assistant, mine)
				change(&confirm, &apply)
				_, assistantErr := h.svc.ApplyInConsole(ctx, apply)
				if class(assistantErr) == "ok" || class(assistantErr) == "not confirmable" {
					t.Fatalf("%s: the assistant's plan was applied or not asked: %v", what, assistantErr)
				}
				if shape.clientConfirms {
					_, clientErr := h.svc.Confirm(ctx, confirm)
					if class(clientErr) != class(assistantErr) {
						t.Fatalf("%s: the client's plan answers %q, the assistant's %q", what, class(clientErr), class(assistantErr))
					}
				} else {
					clientApply := h.consoleApply(client, clientPlan)
					apply2 := clientApply
					change(&confirm, &apply2)
					if _, err := h.svc.ApplyInConsole(ctx, apply2); class(err) != class(assistantErr) {
						t.Fatalf("%s: the client's plan answers %q, the assistant's %q", what, class(err), class(assistantErr))
					}
				}
			}
			// A sign-in that is not recent, and a running elevation, refuse the
			// assistant's plan as they refuse a critical plan of a client.
			apply := h.consoleApply(assistant, mine)
			apply.SignedInRecently = false
			if _, err := h.svc.ApplyInConsole(ctx, apply); class(err) != "refused:"+adminaccess.CodeReauthenticationRequired {
				t.Fatalf("no recent sign-in: %v", err)
			}
			h.elevated.Store(true)
			var refused *steprunner.Refused
			if _, err := h.svc.ApplyInConsole(ctx, h.consoleApply(assistant, mine)); !errors.As(err, &refused) || refused.Reason != steprunner.ReasonElevationActive {
				t.Fatalf("a running elevation: %v", err)
			}
			h.elevated.Store(false)
			if h.state0(mine.ID) != "ready" {
				t.Fatalf("a refused apply left the plan %s", h.state0(mine.ID))
			}
		})
	}
}

// A plan of the assistant with no target and no level is the one plan that asks
// no typed name; it still asks its person to apply it in the console, which a
// client's plan of that shape never does.
func TestAPlanOfTheAssistantWithNoTargetStillWaitsForItsPerson(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p, _ := h.assistantPerson(adminaccess.RoleLLMManager)
	in := h.newPlan(p, stepSpec{label: "a"})
	in.Target = plans.Target{}
	made, _, err := h.svc.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	plan := h.show(p.Person, made.ID)
	if !plan.ConsoleApply() || plan.Level != plans.LevelNone {
		t.Fatalf("the plan is %+v", plan)
	}
	if _, err := h.apply(p, plan.ID); err == nil || h.effects("a") != 0 {
		t.Fatalf("the run applied its plan: %v", err)
	}
	apply := h.consoleApply(p, plan)
	apply.TypedName = ""
	apply.Reason = adminaccess.ReasonInput{}
	if _, err := h.svc.ApplyInConsole(ctx, apply); class(err) != "refused:"+adminaccess.CodeReasonRequired {
		t.Fatalf("no reason: %v", err)
	}
	apply.Reason = maintenance
	if done, err := h.svc.ApplyInConsole(ctx, apply); err != nil || done.State != plans.StateApplied {
		t.Fatalf("the person's apply: %v", err)
	}
}
