package plans_test

// The approval of a critical plan from a client, over a database (ADR-0064
// section 5, "The approval page of a critical plan" and "Rules for the critical
// apply from the client"; issues 3836 and 3837). Each refusal of the list of
// verification 6 has a test of its own that checks the refusal, the row of the
// audit and the signal, and that the step never ran.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/approvals"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
)

// isApprovalRefusal reports whether err is the refusal of the reason.
func isApprovalRefusal(err error, reason string) bool {
	var refusal *plans.ApprovalError
	return errors.As(err, &refusal) && refusal.Reason == reason
}

var browserSession = freshauth.SessionDigest("the-session-cookie-of-the-page")

// criticalOn makes `critical_in_client` the value of on.
func (h *harness) criticalOn(on bool) {
	h.set(func(s *agenticadmin.State) { s.CriticalInClient = on })
}

// critical makes a critical plan of one step for the person.
func (h *harness) critical(p person, label string) plans.Plan {
	h.t.Helper()
	plan := h.create(p, stepSpec{label: label, critical: true})
	if plan.Level != plans.LevelCritical || plan.ConsoleOnly {
		h.t.Fatalf("the plan is %s, console only %t", plan.Level, plan.ConsoleOnly)
	}
	return plan
}

// request asks for the approval of the plan, as the page does, and answers the
// flow the sign-in waits for.
func (h *harness) request(p person, plan plans.Plan) (plans.Flow, error) {
	h.t.Helper()
	return h.svc.StartApproval(context.Background(), plans.StartApprovalInput{
		Person: inBrowser(p), PlanID: plan.ID, Digest: plan.Digest, TypedName: targetName, Reason: maintenance, SessionDigest: browserSession,
		Begin: func(context.Context, plans.Plan) (plans.Flow, error) {
			id := uuid.NewString()
			return plans.Flow{ID: id, ExpiresAt: time.Now().Add(10 * time.Minute), URL: "/auth/oidc/fresh?flow=" + id}, nil
		},
	})
}

// complete is the return of the person from the sign-in at the instant.
func (h *harness) complete(p person, plan plans.Plan, flow plans.Flow, at time.Time) (plans.Plan, error) {
	h.t.Helper()
	return h.svc.CompleteApproval(context.Background(), plans.CompleteApprovalInput{
		Person: inBrowser(p), PlanID: plan.ID, SessionDigest: browserSession, Flow: flow.ID,
		Authenticated: func(context.Context) (time.Time, error) { return at, nil },
	})
}

// approve is request and complete, with a sign-in that happened now.
func (h *harness) approve(p person, plan plans.Plan) plans.Plan {
	h.t.Helper()
	flow, err := h.request(p, plan)
	if err != nil {
		h.t.Fatalf("request the approval: %v", err)
	}
	approved, err := h.complete(p, plan, flow, time.Now().Add(-time.Second))
	if err != nil {
		h.t.Fatalf("complete the approval: %v", err)
	}
	return approved
}

// refusedRows are the audit rows of the plan that record a refusal with the
// reason.
func (h *harness) refusedRows(planID, reason string) int {
	n := 0
	for _, row := range h.audit.withPlan(planID) {
		if row.IsError && strings.Contains(row.Action, reason) {
			n++
		}
	}
	return n
}

func (h *harness) signalCount(kind accesssignal.Kind, reason string) int {
	h.signals.mu.Lock()
	defer h.signals.mu.Unlock()
	n := 0
	for _, r := range h.signals.refusals {
		if r.Kind == kind && r.Reason == reason {
			n++
		}
	}
	return n
}

// refusedApply applies the plan as its client, and checks that it was refused for
// the reason, with a row and a signal, and that no step ran.
func (h *harness) refusedApply(p person, plan plans.Plan, reason string, label string) {
	h.t.Helper()
	rows, signals := h.refusedRows(plan.ID, reason), h.signalCount(accesssignal.KindAgentAdminRefused, reason)
	if _, err := h.apply(p, plan.ID); !isApprovalRefusal(err, reason) {
		h.t.Fatalf("%s: want the refusal %s, got %v", reason, reason, err)
	}
	if got := h.refusedRows(plan.ID, reason); got != rows+1 {
		h.t.Fatalf("%s: %d audit rows of the refusal, want %d", reason, got, rows+1)
	}
	if got := h.signalCount(accesssignal.KindAgentAdminRefused, reason); got != signals+1 {
		h.t.Fatalf("%s: %d signals, want %d", reason, got, signals+1)
	}
	if h.effects(label) != 0 {
		h.t.Fatalf("%s: the step ran", reason)
	}
}

func TestAnApprovedCriticalPlanIsAppliedByItsClientOnceAndRaisesTheSignal(t *testing.T) {
	h := newHarness(t)
	h.criticalOn(true)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.critical(p, "a")
	if plan.Approval == nil || !plan.Approval.Available || plan.Approval.Status != plans.ApprovalNone || plan.Approval.ClientName == "" {
		t.Fatalf("the approval of a new plan: %+v", plan.Approval)
	}
	// Opening the page approves nothing, however often.
	for range 3 {
		h.show(inBrowser(p), plan.ID)
	}
	if n := h.scalar(`SELECT count(*) FROM elitea_auth.plan_approvals`); n != 0 {
		t.Fatalf("opening the page recorded %d approvals", n)
	}
	h.refusedApply(p, plan, approvals.ReasonRequired, "a")

	approved := h.approve(p, plan)
	if approved.Approval == nil || approved.Approval.Status != plans.ApprovalApproved {
		t.Fatalf("approved: %+v", approved.Approval)
	}
	done, err := h.apply(p, plan.ID)
	if err != nil || done.State != plans.StateApplied || h.effects("a") != 1 {
		t.Fatalf("apply: %v %s", err, done.State)
	}
	var approvalID string
	rows := 0
	for _, row := range h.audit.withPlan(plan.ID) {
		if row.CriticalApply == "" {
			continue
		}
		rows++
		approvalID = row.ApprovalID
		if row.CriticalApply != audit.CriticalApplyClient || row.MCPClient != clientID || row.ReasonCode != maintenance.Code || row.Via != audit.ViaMCP {
			t.Fatalf("the row of a client critical step: %+v", row)
		}
	}
	if rows != 1 || approvalID == "" {
		t.Fatalf("%d critical rows, approval %q", rows, approvalID)
	}
	if h.text(`SELECT id::text FROM elitea_auth.plan_approvals WHERE plan_id = $1 AND consumed_at IS NOT NULL`, plan.ID) != approvalID {
		t.Fatal("the audit row does not name the approval that was consumed")
	}
	if got := h.signals.count(accesssignal.KindAgentAdminCriticalApplied); got != 1 {
		t.Fatalf("%d critical applied signals", got)
	}
	// An apply of an applied plan answers the first result and raises nothing.
	if again, err := h.apply(p, plan.ID); err != nil || again.State != plans.StateApplied || h.signals.count(accesssignal.KindAgentAdminCriticalApplied) != 1 {
		t.Fatalf("a second apply: %v", err)
	}
}

// V6: an approval older than five minutes.
func TestAnApprovalOlderThanFiveMinutesIsRefused(t *testing.T) {
	h := newHarness(t)
	h.criticalOn(true)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.critical(p, "a")
	h.approve(p, plan)
	h.exec(`UPDATE elitea_auth.plan_approvals
	           SET requested_at = now() - interval '12 minutes', authenticated_at = now() - interval '11 minutes',
	               expires_at = now() - interval '6 minutes' WHERE plan_id = $1`, plan.ID)
	h.refusedApply(p, plan, approvals.ReasonExpired, "a")
}

// V6: a second use of one approval.
func TestAnApprovalCountsOnce(t *testing.T) {
	h := newHarness(t)
	h.criticalOn(true)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.critical(p, "a")
	h.approve(p, plan)
	binding := approvals.Binding{PlanID: plan.ID, PersonID: plan.PersonID, ClientID: plan.ClientID, TokenID: plan.TokenID, PlanDigest: plan.Digest}
	if _, err := approvals.Consume(context.Background(), h.pool, binding); err != nil {
		t.Fatalf("the first use: %v", err)
	}
	h.refusedApply(p, plan, approvals.ReasonUsed, "a")
}

// V6: an approval for another plan.
func TestTheApprovalOfAnotherPlanDoesNotCount(t *testing.T) {
	h := newHarness(t)
	h.criticalOn(true)
	p := h.newPerson(adminaccess.RoleLLMManager)
	first, second := h.critical(p, "a"), h.critical(p, "b")
	h.approve(p, first)
	h.refusedApply(p, second, approvals.ReasonRequired, "b")
	if n := h.scalar(`SELECT count(*) FROM elitea_auth.plan_approvals WHERE consumed_at IS NOT NULL`); n != 0 {
		t.Fatalf("%d approvals were consumed", n)
	}
}

// Any later change of what the person saw voids the approval.
func TestAChangeAfterTheApprovalVoidsIt(t *testing.T) {
	h := newHarness(t)
	h.criticalOn(true)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.critical(p, "a")
	h.approve(p, plan)
	// A slot fingerprint, the server's diff or the state hash of a step changes the digest.
	h.exec(`UPDATE elitea_auth.admin_plan_payloads SET target_name = 'Team Red' WHERE plan_id = $1`, plan.ID)
	h.refusedApply(p, plan, approvals.ReasonChanged, "a")
	if shown := h.show(inBrowser(p), plan.ID); shown.Approval.Status == plans.ApprovalApproved {
		t.Fatal("the page still shows the plan as approved")
	}
}

// V6: one authentication instant for two plans.
func TestOneSignInApprovesOnePlan(t *testing.T) {
	h := newHarness(t)
	h.criticalOn(true)
	p := h.newPerson(adminaccess.RoleLLMManager)
	first, second := h.critical(p, "a"), h.critical(p, "b")
	at := time.Now().Add(-2 * time.Second).Truncate(time.Microsecond)
	flowA, err := h.request(p, first)
	if err != nil {
		t.Fatal(err)
	}
	flowB, err := h.request(p, second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.complete(p, first, flowA, at); err != nil {
		t.Fatalf("the first plan: %v", err)
	}
	reused := h.signalCount(accesssignal.KindAgentAdminRefused, plans.ReasonSignInReused)
	_, err = h.complete(p, second, flowB, at)
	if !isApprovalRefusal(err, plans.ReasonSignInReused) {
		t.Fatalf("the same instant for a second plan: %v", err)
	}
	if h.signalCount(accesssignal.KindAgentAdminRefused, plans.ReasonSignInReused) != reused+1 {
		t.Fatal("no signal for the reused sign-in")
	}
	// The database refuses it too, whatever the code does.
	if _, err := h.pool.Exec(context.Background(), `
		INSERT INTO elitea_auth.plan_approvals (id, plan_id, person_id, client_id, token_id, session_digest, plan_digest, flow_id,
		                                        reason_code, requested_at, authenticated_at, expires_at)
		SELECT gen_random_uuid(), $2, person_id, client_id, token_id, session_digest, plan_digest, gen_random_uuid(),
		       reason_code, requested_at, authenticated_at, expires_at
		  FROM elitea_auth.plan_approvals WHERE plan_id = $1`, first.ID, second.ID); err == nil {
		t.Fatal("two approvals of one instant were stored")
	}
}

// V6: an authentication instant earlier than the request less sixty seconds
// (an SSO session reused without a new sign-in answers its old instant).
func TestAnOldSignInInstantIsRefused(t *testing.T) {
	h := newHarness(t)
	h.criticalOn(true)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.critical(p, "a")
	flow, err := h.request(p, plan)
	if err != nil {
		t.Fatal(err)
	}
	before := h.signalCount(accesssignal.KindAgentAdminRefused, plans.ReasonSignIn)
	if _, err := h.complete(p, plan, flow, time.Now().Add(-2*time.Minute)); !isApprovalRefusal(err, plans.ReasonSignIn) {
		t.Fatalf("an old instant: %v", err)
	}
	if h.signalCount(accesssignal.KindAgentAdminRefused, plans.ReasonSignIn) != before+1 {
		t.Fatal("no signal for the old instant")
	}
	h.refusedApply(p, plan, approvals.ReasonRequired, "a")
	if h.scalar(`SELECT count(*) FROM elitea_auth.plan_approvals WHERE authenticated_at IS NOT NULL`) != 0 {
		t.Fatal("an old instant approved the plan")
	}
	// Sixty seconds before the request counts, as the clocks of two machines differ.
	flow, err = h.request(p, plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.complete(p, plan, flow, time.Now().Add(-30*time.Second)); err != nil {
		t.Fatalf("an instant within the skew: %v", err)
	}
}

// V6: another person on the page, and the Form session under refuse_form_admin.
func TestAnotherPersonOnThePageAndARefusedFormAreRefusedAndRaised(t *testing.T) {
	h := newHarness(t)
	h.criticalOn(true)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.critical(p, "a")
	stranger := h.newPerson(adminaccess.RoleLLMManager)
	before := h.signalCount(accesssignal.KindAgentAdminRefused, plans.ReasonOtherPerson)
	if _, err := h.request(stranger, plan); !isApprovalRefusal(err, plans.ReasonOtherPerson) {
		t.Fatalf("another person: %v", err)
	}
	if h.signalCount(accesssignal.KindAgentAdminRefused, plans.ReasonOtherPerson) != before+1 {
		t.Fatal("no signal for another person")
	}
	_, err := h.svc.StartApproval(context.Background(), plans.StartApprovalInput{
		Person: inBrowser(p), PlanID: plan.ID, Digest: plan.Digest, TypedName: targetName, Reason: maintenance, SessionDigest: browserSession,
		Begin: func(context.Context, plans.Plan) (plans.Flow, error) {
			return plans.Flow{}, plans.ApprovalRefusal(plans.ReasonFormRefused)
		},
	})
	if !isApprovalRefusal(err, plans.ReasonFormRefused) || h.signalCount(accesssignal.KindAgentAdminRefused, plans.ReasonFormRefused) != 1 {
		t.Fatalf("a refused Form session: %v", err)
	}
	// Nothing was recorded by either.
	if n := h.scalar(`SELECT count(*) FROM elitea_auth.plan_approvals`); n != 0 {
		t.Fatalf("%d approvals", n)
	}
}

// The page asks for the name of the target and a reason, and approves the content
// the person saw.
func TestTheApprovalPageAsksForTheNameTheReasonAndTheContentSeen(t *testing.T) {
	h := newHarness(t)
	h.criticalOn(true)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.critical(p, "a")
	begin := func(context.Context, plans.Plan) (plans.Flow, error) {
		return plans.Flow{ID: uuid.NewString(), ExpiresAt: time.Now().Add(time.Minute)}, nil
	}
	for name, change := range map[string]func(*plans.StartApprovalInput){
		"name":    func(in *plans.StartApprovalInput) { in.TypedName = "other" },
		"reason":  func(in *plans.StartApprovalInput) { in.Reason = adminaccess.ReasonInput{} },
		"digest":  func(in *plans.StartApprovalInput) { in.Digest = strings.Repeat("0", 64) },
		"browser": func(in *plans.StartApprovalInput) { in.Person = p.Person },
	} {
		in := plans.StartApprovalInput{
			Person: inBrowser(p), PlanID: plan.ID, Digest: plan.Digest, TypedName: targetName, Reason: maintenance, SessionDigest: browserSession, Begin: begin,
		}
		change(&in)
		if _, err := h.svc.StartApproval(context.Background(), in); err == nil {
			t.Fatalf("%s: the approval was asked", name)
		}
	}
	if n := h.scalar(`SELECT count(*) FROM elitea_auth.plan_approvals`); n != 0 {
		t.Fatalf("%d requests", n)
	}
}

// V6: critical_in_client off, at the approval and at the consume.
func TestCriticalInClientOffRefusesTheApprovalAndTheConsume(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.critical(p, "a")
	// The default is off: the page offers no approval and none is recorded.
	if plan.Approval == nil || plan.Approval.Available {
		t.Fatalf("approval offered with the setting off: %+v", plan.Approval)
	}
	before := h.signalCount(accesssignal.KindAgentAdminRefused, plans.ReasonApprovalOff)
	if _, err := h.request(p, plan); !isApprovalRefusal(err, plans.ReasonApprovalOff) {
		t.Fatalf("the approval with the setting off: %v", err)
	}
	if h.signalCount(accesssignal.KindAgentAdminRefused, plans.ReasonApprovalOff) != before+1 {
		t.Fatal("no signal at the approval")
	}
	h.refusedApply(p, plan, plans.ReasonApprovalOff, "a")
	// Approved while on, then turned off: the consume refuses.
	h.criticalOn(true)
	h.approve(p, plan)
	h.criticalOn(false)
	h.refusedApply(p, plan, plans.ReasonApprovalOff, "a")
	if n := h.scalar(`SELECT count(*) FROM elitea_auth.plan_approvals WHERE consumed_at IS NOT NULL`); n != 0 {
		t.Fatalf("%d approvals consumed with the setting off", n)
	}
	// And back on, the approval still stands and applies.
	h.criticalOn(true)
	if done, err := h.apply(p, plan.ID); err != nil || done.State != plans.StateApplied {
		t.Fatalf("apply with the setting on again: %v", err)
	}
}

// The grant, the person and the roles are asked again at the consume.
func TestARevokedGrantASuspendedPersonOrARoleChangeRefuseTheApply(t *testing.T) {
	for name, change := range map[string]func(h *harness, p person){
		"revoked session": func(h *harness, p person) {
			h.exec(`UPDATE elitea_auth.native_sessions SET revoked_at = now(), revoke_reason = 'user' WHERE client_id = $1 AND user_id = $2`, clientID, p.UserID)
		},
		"suspended person": func(h *harness, p person) {
			h.exec(`UPDATE public.auth_core__user SET suspended = true WHERE id = $1`, p.UserID)
		},
		"role change": func(h *harness, p person) {
			h.exec(`DELETE FROM public.auth_core__user_role WHERE user_id = $1`, p.UserID)
		},
		"disabled client": func(h *harness, p person) {
			h.exec(`INSERT INTO elitea_auth.native_clients (client_id, display_name, redirect_uris, enabled, kind)
			        VALUES ($1, 'Test', ARRAY['https://example.test/cb'], false, 'mcp')
			        ON CONFLICT (client_id) DO UPDATE SET enabled = false`, clientID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.criticalOn(true)
			p := h.newPerson(adminaccess.RoleLLMManager)
			plan := h.critical(p, "a")
			h.approve(p, plan)
			change(h, p)
			h.refusedApply(p, plan, plans.ReasonStale, "a")
			if n := h.scalar(`SELECT count(*) FROM elitea_auth.plan_approvals WHERE consumed_at IS NOT NULL`); n != 0 {
				t.Fatalf("%d approvals consumed", n)
			}
		})
	}
}

// Another grant of the same person, with the approval of the first one.
func TestAnotherGrantOfTheSamePersonCannotUseTheApproval(t *testing.T) {
	h := newHarness(t)
	h.criticalOn(true)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.critical(p, "a")
	h.approve(p, plan)
	other := h.sessionFor(p.UserID, p.Email, "other.client")
	if _, err := h.apply(other, plan.ID); !errors.Is(err, plans.ErrOtherClient) {
		t.Fatalf("another grant: %v", err)
	}
	// The same client, a second sign-in of it: another token.
	again := h.sessionFor(p.UserID, p.Email, clientID)
	if _, err := h.apply(again, plan.ID); !errors.Is(err, plans.ErrOtherClient) {
		t.Fatalf("another session of the same client: %v", err)
	}
	if h.effects("a") != 0 || h.scalar(`SELECT count(*) FROM elitea_auth.plan_approvals WHERE consumed_at IS NOT NULL`) != 0 {
		t.Fatal("the other grant used the approval")
	}
	// The binding of the consume names the grant, too: a row for another token is
	// not found by the grant that holds the plan.
	h.exec(`UPDATE elitea_auth.plan_approvals SET token_id = token_id || '0' WHERE plan_id = $1`, plan.ID)
	h.refusedApply(p, plan, approvals.ReasonOtherGrant, "a")
}

// V6: a console_only step, whatever approval stands.
func TestAConsoleOnlyStepIsRefusedOnEveryClientPath(t *testing.T) {
	h := newHarness(t)
	h.criticalOn(true)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.create(p, stepSpec{label: "a", critical: true})
	h.exec(`UPDATE elitea_auth.admin_plans SET console_only = true WHERE id = $1`, plan.ID)
	h.refusedApply(p, plan, plans.ReasonConsoleOnlyStep, "a")
	if _, err := h.request(p, h.show(inBrowser(p), plan.ID)); !isApprovalRefusal(err, plans.ReasonConsoleOnlyStep) {
		t.Fatalf("an approval of a console only plan: %v", err)
	}
}

// The consume is one statement: of many applies, one wins.
func TestOfManyConcurrentConsumesOneWins(t *testing.T) {
	h := newHarness(t)
	h.criticalOn(true)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.critical(p, "a")
	h.approve(p, plan)
	binding := approvals.Binding{PlanID: plan.ID, PersonID: plan.PersonID, ClientID: plan.ClientID, TokenID: plan.TokenID, PlanDigest: plan.Digest}
	var won, refused atomic.Int32
	var wait sync.WaitGroup
	for range 12 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			tx, err := h.pool.Begin(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			consumed, err := approvals.Consume(context.Background(), tx, binding)
			var no *approvals.RefusedError
			switch {
			case err == nil && consumed.Valid():
				if err := tx.Commit(context.Background()); err == nil {
					won.Add(1)
				}
			case errors.As(err, &no):
				refused.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	wait.Wait()
	if won.Load() != 1 || refused.Load() != 11 {
		t.Fatalf("%d won, %d refused", won.Load(), refused.Load())
	}
	// And through two servers applying at once: one applies, once.
	second := h.secondServer()
	h.exec(`UPDATE elitea_auth.plan_approvals SET consumed_at = NULL WHERE plan_id = $1`, plan.ID)
	results := make(chan error, 2)
	for _, svc := range []*plans.Service{h.svc, second} {
		go func() { _, err := h.applyOn(svc, p, plan.ID); results <- err }()
	}
	if first, other := <-results, <-results; first != nil && other != nil {
		t.Fatalf("neither server applied the plan: %v, %v", first, other)
	}
	if h.effects("a") != 1 {
		t.Fatalf("the step ran %d times", h.effects("a"))
	}
}

// A lease that ran out is taken over by the same grant without a second approval.
func TestAnApplyThatLostItsLeaseResumesOnTheApprovalItConsumed(t *testing.T) {
	h := newHarness(t)
	h.criticalOn(true)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.critical(p, "a")
	h.approve(p, plan)
	binding := approvals.Binding{PlanID: plan.ID, PersonID: plan.PersonID, ClientID: plan.ClientID, TokenID: plan.TokenID, PlanDigest: plan.Digest}
	consumed, err := approvals.Consume(context.Background(), h.pool, binding)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := approvals.Resume(context.Background(), h.pool, binding); err != nil || again.ID() != consumed.ID() {
		t.Fatalf("resume: %v", err)
	}
	other := binding
	other.PlanDigest = strings.Repeat("0", 64)
	var refused *approvals.RefusedError
	if _, err := approvals.Resume(context.Background(), h.pool, other); !errors.As(err, &refused) {
		t.Fatalf("resume on other content: %v", err)
	}
}

// The rows go with the person and with time.
func TestApprovalsAreErasedWithThePersonAndKeptForAudit(t *testing.T) {
	h := newHarness(t)
	h.criticalOn(true)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.critical(p, "a")
	h.approve(p, plan)
	ctx := context.Background()
	if removed, err := approvals.Housekeep(ctx, h.pool); err != nil || removed != 0 {
		t.Fatalf("housekeeping removed %d of a live approval: %v", removed, err)
	}
	h.exec(`UPDATE elitea_auth.plan_approvals
	           SET requested_at = now() - interval '3 days', authenticated_at = now() - interval '3 days',
	               expires_at = now() - interval '3 days' + interval '5 minutes' WHERE plan_id = $1`, plan.ID)
	if removed, err := approvals.Housekeep(ctx, h.pool); err != nil || removed != 1 {
		t.Fatalf("housekeeping removed %d of an unused approval: %v", removed, err)
	}
	other := h.critical(h.newPerson(adminaccess.RoleLLMManager), "b")
	_ = other
	q := h.newPerson(adminaccess.RoleLLMManager)
	plan = h.critical(q, "c")
	h.approve(q, plan)
	if removed, err := approvals.EraseUsers(ctx, h.pool, []objectids.UserID{q.UserID}); err != nil || removed != 1 {
		t.Fatalf("erase: %d %v", removed, err)
	}
}
