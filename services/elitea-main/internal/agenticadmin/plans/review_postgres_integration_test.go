package plans_test

// Findings of the review of the plan store: what a plan says it did when the
// context of an apply is cut off, what a switch-off says of a plan that was
// half applied, and that the fingerprint kept in the record is keyed.

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
)

// A client that goes away while a step runs cuts the step's context. The error
// the step then returns says nothing about whether its own commit got through,
// so the plan must not say `failed` (nothing changed) for it: the receipt stays
// `started` and the plan ends `partially_applied` with the unknown-outcome code.
func TestAStepCutOffByItsContextIsAnOutcomeNobodyKnowsAndNotAFailure(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.make(p, "a", "b")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.hook("a:after", func(ctx context.Context) error {
		cancel() // the effect is in; the client is gone before the step returns
		<-ctx.Done()
		return ctx.Err()
	})
	done, err := h.svc.Apply(ctx, plans.ApplyInput{Person: p.Person, PlanID: plan.ID})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if done.State != plans.StatePartiallyApplied || done.OutcomeCode != "admin_mcp.plan_outcome_unknown" {
		t.Fatalf("state %s code %s, want partially_applied and the unknown outcome", done.State, done.OutcomeCode)
	}
	if status := h.text(`SELECT status FROM elitea_auth.admin_plan_receipts WHERE plan_id = $1 AND step_index = 0`, plan.ID); status != "started" {
		t.Fatalf("the receipt of a cut-off step is %q, want started", status)
	}
	if h.effects("a") != 1 || h.effects("b") != 0 {
		t.Fatalf("a=%d b=%d", h.effects("a"), h.effects("b"))
	}
}

// A switch-off that finds an applying plan whose lease ran out (its server
// died) closes it as the sweep and the next apply would: a step that committed
// or may have run makes it `partially_applied`, never `expired`, which says that
// nothing ran.
func TestASwitchOffNeverCallsAHalfAppliedPlanExpired(t *testing.T) {
	for name, tc := range map[string]struct{ hook, code string }{
		"a step committed":      {"c:state", plans.CodeKillSwitch},
		"a step never finished": {"b:after", "admin_mcp.plan_outcome_unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			p := h.newPerson(adminaccess.RoleLLMManager)
			plan := h.make(p, "a", "b", "c")
			var reads atomic.Int32
			h.hook(tc.hook, func(context.Context) error {
				if tc.hook == "c:state" && reads.Add(1) < 2 {
					return nil
				}
				panic("the server died")
			})
			if !crash(func() { _, _ = h.apply(p, plan.ID) }) {
				t.Fatal("the crash did not happen")
			}
			h.endLease(plan.ID)
			hook := plans.ExpireOnSwitchOff(h.pool, nil)
			if err := hook(context.Background(), agenticadmin.Narrowing{EnabledOff: true}); err != nil {
				t.Fatal(err)
			}
			if h.state0(plan.ID) != "partially_applied" {
				t.Fatalf("state %s, want partially_applied", h.state0(plan.ID))
			}
			if code := h.text(`SELECT outcome_code FROM elitea_auth.admin_plans WHERE id = $1`, plan.ID); code != tc.code {
				t.Fatalf("code %q, want %q", code, tc.code)
			}
			if h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_payloads WHERE plan_id = $1`, plan.ID) != 0 {
				t.Fatal("the payload outlived the switch-off")
			}
			if _, err := h.apply(p, plan.ID); !errors.Is(err, plans.ErrTerminal) {
				t.Fatalf("apply after the switch-off: %v", err)
			}
		})
	}
}

// The fingerprint stays in the record after the payload is gone, and a plan's
// input can hold an address: it is keyed, so a copy of the table cannot be used
// to test a guess. Servers that do not share the key do not find each other's
// plan, and servers that do, do.
func TestThePlanFingerprintIsKeyed(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	same := h.serviceKeyed(h.pool, []byte("a-fingerprint-key-that-every-server-shares"))
	other := h.serviceKeyed(h.pool, []byte("another deployment's key, not this one's"))
	first, _, err := h.svc.Create(context.Background(), h.newPlan(p, stepSpec{label: "k"}))
	if err != nil {
		t.Fatal(err)
	}
	again, created, err := same.Create(context.Background(), h.newPlan(p, stepSpec{label: "k"}))
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("the same key: %v created=%v %s vs %s", err, created, again.ID, first.ID)
	}
	elsewhere, created, err := other.Create(context.Background(), h.newPlan(p, stepSpec{label: "k"}))
	if err != nil || !created || elsewhere.ID == first.ID {
		t.Fatalf("another key found the plan: %v created=%v", err, created)
	}
	a := h.text(`SELECT fingerprint FROM elitea_auth.admin_plans WHERE id = $1`, first.ID)
	b := h.text(`SELECT fingerprint FROM elitea_auth.admin_plans WHERE id = $1`, elsewhere.ID)
	if a == b || len(a) != 64 {
		t.Fatalf("the fingerprint does not depend on the key: %s %s", a, b)
	}
}
