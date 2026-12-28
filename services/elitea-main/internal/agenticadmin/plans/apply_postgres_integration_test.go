package plans_test

// Priority 1: no step runs twice. A lost lease, a crash between a committed
// step and its receipt, two servers, a retry, two concurrent applies.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
)

// A plan applies its steps in order, once, and leaves a receipt for each.
func TestAPlanAppliesEachStepOnceAndLeavesReceipts(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.make(p, "a", "b", "c")
	if plan.State != plans.StateReady || plan.Level != plans.LevelNone {
		t.Fatalf("state %s level %s", plan.State, plan.Level)
	}
	done, err := h.apply(p, plan.ID)
	if err != nil || done.State != plans.StateApplied {
		t.Fatalf("apply: %v, %+v", err, done)
	}
	for _, label := range []string{"a", "b", "c"} {
		if h.effects(label) != 1 {
			t.Fatalf("step %s ran %d times", label, h.effects(label))
		}
	}
	if len(done.Receipts) != 3 || done.Result == nil || len(done.Result.Steps) != 3 || done.Result.Steps[1].ID != "made-b" {
		t.Fatalf("receipts %+v result %+v", done.Receipts, done.Result)
	}
	if got := h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_payloads WHERE plan_id = $1`, plan.ID); got != 0 {
		t.Fatalf("the payload of an applied plan stays (%d rows)", got)
	}
	// Each step left an audit row that names the plan.
	if rows := h.audit.withPlan(plan.ID); len(rows) != 3 {
		t.Fatalf("%d audit rows name the plan, want 3", len(rows))
	}
	if !strings.HasPrefix(done.ConsoleURL, "https://console.test/console/plans/pl_") {
		t.Fatalf("console url %q", done.ConsoleURL)
	}
}

// V9: a lost lease while applying: the next apply skips the steps that have a
// receipt, and no committed step runs twice. The server died between two steps.
func TestALostLeaseResumesAtTheNextStepAndNoCommittedStepRunsTwice(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.make(p, "a", "b", "c")
	// The server dies when it reads the state of step c just before running it,
	// after b committed. The first read of c is the check before the first step.
	var reads atomic.Int32
	h.hook("c:state", func(context.Context) error {
		if reads.Add(1) == 2 {
			panic("the server died")
		}
		return nil
	})
	if !crash(func() { _, _ = h.apply(p, plan.ID) }) {
		t.Fatal("the crash did not happen")
	}
	if h.state0(plan.ID) != "applying" || h.effects("a") != 1 || h.effects("b") != 1 || h.effects("c") != 0 {
		t.Fatalf("after the crash: %s a=%d b=%d c=%d", h.state0(plan.ID), h.effects("a"), h.effects("b"), h.effects("c"))
	}
	// While the lease lives, no other apply takes the plan over.
	if _, err := h.apply(p, plan.ID); !errors.Is(err, plans.ErrApplying) {
		t.Fatalf("a live lease: %v", err)
	}
	h.endLease(plan.ID)
	done, err := h.apply(p, plan.ID)
	if err != nil || done.State != plans.StateApplied {
		t.Fatalf("resume: %v, %+v", err, done)
	}
	for _, label := range []string{"a", "b", "c"} {
		if h.effects(label) != 1 {
			t.Fatalf("step %s ran %d times, want exactly once", label, h.effects(label))
		}
	}
	if attempts := h.scalar(`SELECT apply_attempts FROM elitea_auth.admin_plans WHERE id = $1`, plan.ID); attempts != 2 {
		t.Fatalf("attempts = %d", attempts)
	}
}

// A crash between a committed step and its receipt: the step's effect is in,
// its receipt says only `started`. The next apply cannot know whether the step
// ran to its end, so it does not run it again and it does not run what follows:
// the plan ends `partially_applied` with the code plan_outcome_unknown. At most
// once, never twice.
func TestACrashBetweenACommittedStepAndItsReceiptNeverRunsTheStepAgain(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.make(p, "a", "b", "c")
	var died atomic.Bool
	h.hook("b:after", func(context.Context) error {
		if died.CompareAndSwap(false, true) {
			panic("the server died after the effect, before the receipt")
		}
		return nil
	})
	if !crash(func() { _, _ = h.apply(p, plan.ID) }) {
		t.Fatal("the crash did not happen")
	}
	if h.effects("b") != 1 {
		t.Fatalf("b = %d", h.effects("b"))
	}
	h.endLease(plan.ID)
	done, err := h.apply(p, plan.ID)
	if err != nil {
		t.Fatalf("apply after the crash: %v", err)
	}
	if done.State != plans.StatePartiallyApplied || done.OutcomeCode != "admin_mcp.plan_outcome_unknown" {
		t.Fatalf("state %s code %s", done.State, done.OutcomeCode)
	}
	if h.effects("a") != 1 || h.effects("b") != 1 || h.effects("c") != 0 {
		t.Fatalf("a=%d b=%d c=%d", h.effects("a"), h.effects("b"), h.effects("c"))
	}
	if done.Result == nil || done.Result.Steps[1].Status != plans.StepUnknown || done.Result.Steps[2].Status != plans.StepNotRun {
		t.Fatalf("result %+v", done.Result)
	}
	// The plan is over: nothing applies it again.
	if _, err := h.apply(p, plan.ID); !errors.Is(err, plans.ErrTerminal) {
		t.Fatalf("a second apply of a partially applied plan: %v", err)
	}
	if h.effects("b") != 1 || h.effects("c") != 0 {
		t.Fatal("a refused apply ran a step")
	}
}

// Two applies of one plan at once, from two servers: every step runs once.
func TestTwoAppliesAtOnceFromTwoServersRunEachStepOnce(t *testing.T) {
	h := newHarness(t)
	second := h.secondServer()
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.make(p, "a", "b")
	h.hook("a:before", func(context.Context) error { time.Sleep(300 * time.Millisecond); return nil })
	var wg sync.WaitGroup
	var applied, refused, other atomic.Int32
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			svc := h.svc
			if i%2 == 1 {
				svc = second
			}
			done, err := h.applyOn(svc, p, plan.ID)
			switch {
			case errors.Is(err, plans.ErrApplying):
				refused.Add(1)
			case err == nil && done.State == plans.StateApplied:
				applied.Add(1)
			default:
				other.Add(1)
				t.Errorf("unexpected: %v %+v", err, done.State)
			}
		}()
	}
	wg.Wait()
	if h.effects("a") != 1 || h.effects("b") != 1 {
		t.Fatalf("a=%d b=%d, want one run each", h.effects("a"), h.effects("b"))
	}
	if applied.Load() < 1 || other.Load() != 0 {
		t.Fatalf("applied %d refused %d other %d", applied.Load(), refused.Load(), other.Load())
	}
	// Every apply that did not hold the lease was refused or answered the first
	// result: the plan has one attempt.
	if attempts := h.scalar(`SELECT apply_attempts FROM elitea_auth.admin_plans WHERE id = $1`, plan.ID); attempts != 1 {
		t.Fatalf("attempts = %d", attempts)
	}
}

// A second apply of an applied plan returns the first result and changes
// nothing. A retry of the whole call is safe.
func TestASecondApplyOfAnAppliedPlanReturnsTheFirstResultAndChangesNothing(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.make(p, "a")
	first, err := h.apply(p, plan.ID)
	if err != nil || first.State != plans.StateApplied {
		t.Fatalf("first: %v", err)
	}
	rows := h.scalar(`SELECT count(*) FROM public.test_plan_effects`)
	events := len(h.audit.withPlan(plan.ID))
	second, err := h.apply(p, plan.ID)
	if err != nil || second.State != plans.StateApplied {
		t.Fatalf("second: %v", err)
	}
	if second.Result == nil || first.Result == nil || second.Result.Steps[0].ID != first.Result.Steps[0].ID {
		t.Fatalf("results differ: %+v %+v", first.Result, second.Result)
	}
	if h.scalar(`SELECT count(*) FROM public.test_plan_effects`) != rows || len(h.audit.withPlan(plan.ID)) != events {
		t.Fatal("the second apply changed something")
	}
}

// V9: an apply of a partially applied or failed plan is refused, and so is the
// apply of a discarded or expired one. A failing step ends the plan with a
// registered code; the text of its error is neither stored nor returned nor
// logged.
func TestAFailedStepEndsThePlanAndNoFurtherApplyIsAccepted(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.make(p, "a", "b", "c")
	const leak = "dial tcp 10.1.2.3: password=hunter2-leak refused"
	h.hook("b:before", func(context.Context) error { return errors.New(leak) })
	done, err := h.apply(p, plan.ID)
	if err != nil || done.State != plans.StatePartiallyApplied || done.OutcomeCode != "admin_mcp.plan_step_failed" {
		t.Fatalf("apply: %v %+v", err, done.State)
	}
	if h.effects("a") != 1 || h.effects("b") != 0 || h.effects("c") != 0 {
		t.Fatalf("a=%d b=%d c=%d", h.effects("a"), h.effects("b"), h.effects("c"))
	}
	if _, err := h.apply(p, plan.ID); !errors.Is(err, plans.ErrTerminal) {
		t.Fatalf("partially_applied: %v", err)
	}
	// A plan whose first step fails is `failed`.
	h.hook("x:before", func(context.Context) error { return errors.New(leak) })
	failed := h.make(p, "x", "y")
	if done, err := h.apply(p, failed.ID); err != nil || done.State != plans.StateFailed {
		t.Fatalf("failed: %v %+v", err, done.State)
	}
	if _, err := h.apply(p, failed.ID); !errors.Is(err, plans.ErrTerminal) {
		t.Fatalf("failed: %v", err)
	}
	// The cause is nowhere.
	for _, table := range []string{"admin_plans", "admin_plan_payloads", "admin_plan_receipts"} {
		if h.scalar(`SELECT count(*) FROM elitea_auth.`+table+` t WHERE t::text LIKE '%hunter2%'`) != 0 {
			t.Fatalf("the error text is in %s", table)
		}
	}
	for name, text := range map[string]string{"audit": h.audit.text(), "signals": h.signals.text(), "logs": h.logs.String()} {
		if strings.Contains(text, "hunter2") || strings.Contains(text, "10.1.2.3") {
			t.Fatalf("the error text is in the %s", name)
		}
	}
	if !strings.Contains(h.logs.String(), "a plan step failed") {
		t.Fatal("the failure was not logged at all")
	}
}

// An apply made under another client's grant is refused, and a plan that needs
// the person's confirmation is not applied by a client.
func TestAClientAppliesOnlyItsOwnPlanAndOnlyWhenNoConfirmationIsNeeded(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.make(p, "a")
	other := h.sessionFor(p.UserID, p.Email, "another.client")
	if _, err := h.apply(other, plan.ID); !errors.Is(err, plans.ErrOtherClient) {
		t.Fatalf("another client: %v", err)
	}
	stranger := h.newPerson(adminaccess.RoleLLMManager)
	if _, err := h.apply(stranger, plan.ID); !errors.Is(err, plans.ErrNotFound) {
		t.Fatalf("another person: %v", err)
	}
	if h.effects("a") != 0 {
		t.Fatal("a refused apply ran the step")
	}
	// A plan with a step that grants access needs the console.
	spec := h.newPlan(p, stepSpec{label: "g"})
	spec.Steps[0].GrantsAccess = true
	spec.Input = []byte(`{"g":1}`)
	granting, _, err := h.svc.Create(context.Background(), spec)
	if err != nil || granting.Level != plans.LevelAccess {
		t.Fatalf("create: %v level %s", err, granting.Level)
	}
	if _, err := h.apply(p, granting.ID); !errors.Is(err, plans.ErrConfirmationRequired) {
		t.Fatalf("a plan that grants access: %v", err)
	}
	if h.effects("g") != 0 {
		t.Fatal("the step ran without the confirmation")
	}
}

// A lease that another server took over while a step is running ends the first
// apply: its step may have run, so the server that took over reads the receipt
// as an outcome nobody knows and does not run the step again. The first apply
// cannot finish a receipt that is not under its lease any more, so the record
// and the answer say the same thing.
func TestALeaseTakenOverWhileAStepRunsEndsTheOldApplyAndTheStepRunsOnce(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.make(p, "a", "b")
	inStep, release := make(chan struct{}), make(chan struct{})
	h.hook("a:after", func(context.Context) error {
		close(inStep)
		<-release
		return nil
	})
	firstDone := make(chan error, 1)
	go func() {
		_, err := h.apply(p, plan.ID)
		firstDone <- err
	}()
	<-inStep
	// Another server holds the lease now (the first one's ran out, as when it
	// was paused for a long time).
	h.exec(`UPDATE elitea_auth.admin_plans SET lease_id = gen_random_uuid(), lease_until = now() - interval '1 second' WHERE id = $1`, plan.ID)
	second := h.secondServer()
	done, err := h.applyOn(second, p, plan.ID)
	if err != nil || done.State != plans.StatePartiallyApplied || done.OutcomeCode != "admin_mcp.plan_outcome_unknown" {
		t.Fatalf("takeover: %v %s %s", err, done.State, done.OutcomeCode)
	}
	close(release)
	if err := <-firstDone; !errors.Is(err, plans.ErrApplying) {
		t.Fatalf("the apply that lost its lease: %v", err)
	}
	if h.effects("a") != 1 || h.effects("b") != 0 {
		t.Fatalf("a=%d b=%d", h.effects("a"), h.effects("b"))
	}
	if status := h.text(`SELECT status FROM elitea_auth.admin_plan_receipts WHERE plan_id = $1 AND step_index = 0`, plan.ID); status != "started" {
		t.Fatalf("the receipt of the step is %q, want started", status)
	}
	if h.state0(plan.ID) != "partially_applied" {
		t.Fatalf("state %s", h.state0(plan.ID))
	}
}
