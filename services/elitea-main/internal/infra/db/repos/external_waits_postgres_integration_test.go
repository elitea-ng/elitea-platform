package repos

// Waits for an external condition against a real PostgreSQL (ADR-0045
// Amendment 1, issues 4120 and 4121): the condition card, the decision and
// its one condition_resume wake, the resume admission rows, the shared poll
// targets, the project cap, Stop and suspensions, and the chain link count.
// Requires ELITEA_TEST_DATABASE_URL; every test skips without it.

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conditionwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
)

const waitSHA = "0123456789abcdef0123456789abcdef01234567"

type waitHarness struct {
	*interruptHarness
	waits        *ExternalWaitRepository
	conversation string
}

func newWaitHarness(t *testing.T) *waitHarness {
	t.Helper()
	h := newInterruptHarnessIn(t, auditedProject)
	waits, err := NewExternalWaitRepository(h.pool, h.repo)
	if err != nil {
		t.Fatal(err)
	}
	var conversation string
	if err := h.pool.QueryRow(t.Context(), h.sql(`SELECT id::text FROM p_00000000000000000000000000000001.chat_conversations WHERE id = $1::uuid`),
		h.conversationID).Scan(&conversation); err != nil {
		t.Fatal(err)
	}
	return &waitHarness{interruptHarness: h, waits: waits, conversation: conversation}
}

func (h *waitHarness) run(response string) conditionwait.RunContext {
	return conditionwait.RunContext{ExecutionID: h.executions[response], Generation: 1, ProjectID: h.project, ActorUserID: objectids.UserIDFromTestNumber(8),
		ConversationUUID: h.conversation, ResponseMessageID: response}
}

func (h *waitHarness) insert(response, credentialKey string, maxPerProject int) (string, string) {
	h.t.Helper()
	waitID := uuid.NewString()
	refusal, err := h.waits.InsertWait(h.t.Context(), conditionwait.NewWait{
		WaitID: waitID, Run: h.run(response), ToolkitID: objectids.ToolkitIDFromTestNumber(5), ToolkitType: "github", ToolCallID: "call-" + response[:8],
		ConditionType: externalwait.ConditionCIChecksCompleted, Spec: externalwait.Spec{Repository: "owner/name", PRNumber: 7},
		WaitUntil: time.Now().Add(3 * time.Hour), MaxPerProject: maxPerProject,
		Target: conditionwait.NewTarget{Provider: "github", Host: "api.github.com", Repository: "owner/name", SHA: waitSHA,
			CredentialKey: credentialKey, NextPollAt: time.Now().Add(-time.Second)},
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return waitID, refusal
}

// arm settles the response's run on its wait, as the PAUSED_HITL terminal does.
func (h *waitHarness) arm(response, waitID string) {
	h.t.Helper()
	h.bindLiveClaim(response)
	err := h.repo.projects.WithinProjectTx(h.t.Context(), h.project, interruptWriteTx, func(tx sqlExecutor) error {
		return armExternalWait(h.t.Context(), tx, executionIdentity{ExecutionID: h.executions[response], Generation: 1,
			ResponseMessageID: response}, "thread-1", externalConditionPause{WaitID: waitID, InterruptID: "wait-" + response[:8],
			ToolCallID: "call-" + response[:8], ToolName: "wait_for_ci", ToolkitName: "GitHub", ToolkitID: objectids.ToolkitIDFromTestNumber(5),
			Guardrail: "external_condition"}, []byte(`{"tool_calls":4,"model_turns":2,"records_read":10}`))
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *waitHarness) waitState(waitID string) (state, reason string) {
	h.t.Helper()
	var end *string
	if err := h.pool.QueryRow(h.t.Context(), `SELECT state, end_reason FROM elitea_runtime.external_waits WHERE wait_id = $1::uuid`,
		waitID).Scan(&state, &end); err != nil {
		h.t.Fatal(err)
	}
	if end != nil {
		reason = *end
	}
	return state, reason
}

func (h *waitHarness) cardOf(response string) (key, state string, system bool) {
	h.t.Helper()
	if err := h.pool.QueryRow(h.t.Context(), `
SELECT interrupt_key, state, decided_by_system FROM elitea_runtime.execution_interrupts
WHERE root_response_id = $1::uuid AND kind = 'external_condition'`, response).Scan(&key, &state, &system); err != nil {
		h.t.Fatal(err)
	}
	return key, state, system
}

func (h *waitHarness) count(query string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.pool.QueryRow(h.t.Context(), query, args...).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// TestPostgresConditionWaitDecidesOnceAndResumesOnce: the card is raised at
// the pause, a person cannot decide it, Main decides it once and queues one
// condition_resume wake, a replayed decision queues nothing, the admission
// rows move once, and the resumed run's claim consumes the card.
func TestPostgresConditionWaitDecidesOnceAndResumesOnce(t *testing.T) {
	h := newWaitHarness(t)
	ctx := t.Context()
	response := h.newResponse()
	waitID, refusal := h.insert(response, "toolkit:1:5", 25)
	if refusal != "" {
		t.Fatalf("refused %q", refusal)
	}
	h.arm(response, waitID)
	key, state, _ := h.cardOf(response)
	if state != "PENDING" || h.count(`SELECT count(*) FROM elitea_runtime.execution_interrupt_responses
WHERE root_response_id = $1::uuid AND parked_execution_id IS NOT NULL`, response) != 1 {
		t.Fatalf("card %s, response not parked", state)
	}
	if audit := h.audit(response, key); len(audit) != 1 || !strings.HasPrefix(audit[0], "RAISED") {
		t.Fatalf("audit = %v", audit)
	}
	var caps string
	if err := h.pool.QueryRow(ctx, `SELECT run_caps_carried::text FROM elitea_runtime.external_waits WHERE wait_id = $1::uuid`,
		waitID).Scan(&caps); err != nil || !strings.Contains(caps, `"tool_calls": 4`) {
		t.Fatalf("caps = %s %v", caps, err)
	}
	// A1.1: no person decides it through the decision API.
	if _, err := h.decide(interruptOwner, response, key, "r1", "continue", `{"status":"completed"}`); !errors.Is(err, domain.ErrActionNotAllowed) {
		t.Fatalf("person decision = %v", err)
	}
	result := []byte(`{"status":"completed","outcome":"success","repository":"owner/name","waited_minutes":3}`)
	decided, err := h.waits.Decide(ctx, conditionwait.Decision{WaitID: waitID, Result: result, Status: "completed",
		ResumedBy: externalwait.ResumedByCondition})
	if err != nil || !decided {
		t.Fatalf("decide = %v %v", decided, err)
	}
	if _, state, system := h.cardOf(response); state != "DECIDED" || !system {
		t.Fatalf("card %s system %v", state, system)
	}
	if again, err := h.waits.Decide(ctx, conditionwait.Decision{WaitID: waitID, Result: result, Status: "completed",
		ResumedBy: externalwait.ResumedByCondition}); err != nil || again {
		t.Fatalf("replayed decide = %v %v", again, err)
	}
	if n := h.count(`SELECT count(*) FROM elitea_runtime.execution_interrupt_wakes WHERE root_response_id = $1::uuid
AND kind = 'condition_resume' AND idempotency_key = $2`, response,
		agentexecutionapp.ConditionResumeIdempotencyKey(response, waitID)); n != 1 {
		t.Fatalf("%d wake rows", n)
	}
	// The fan-out admitter never claims it; the condition admitter does, once.
	if fanout, err := h.repo.ClaimFanoutWakes(ctx, 16, time.Minute, 20); err != nil || len(fanout) != 0 {
		t.Fatalf("fan-out claim = %d %v", len(fanout), err)
	}
	targets, err := h.waits.ClaimConditionWakes(ctx, 16, time.Minute, 20)
	if err != nil || len(targets) != 1 || targets[0].Result != string(result) || targets[0].ActorUserID != objectids.UserIDFromTestNumber(8) ||
		targets[0].Turn.RunCaps.GetToolCalls() != 4 || targets[0].Turn.ResumedBy != "condition" {
		t.Fatalf("claim = %+v %v", targets, err)
	}
	if again, err := h.waits.ClaimConditionWakes(ctx, 16, time.Minute, 20); err != nil || len(again) != 0 {
		t.Fatalf("leased wake claimed again: %d %v", len(again), err)
	}
	// The admission transaction's rows: once, then never again.
	resumed := h.newResponse()
	h.bindLiveClaim(resumed)
	resumedExecution := h.executions[resumed]
	turn := agentexecutionapp.CurrentContinueTurn{ProjectID: h.project, ActorUserID: objectids.UserIDFromTestNumber(8), ResponseMessageID: response,
		ConditionResume: &agentexecutionapp.ConditionResumeTurn{WaitID: waitID, DecisionRevision: 1, ResumedBy: "condition"}}
	admitOnce := func() error {
		return h.repo.projects.WithinProjectTx(ctx, h.project, interruptWriteTx, func(tx sqlExecutor) error {
			return admitConditionResumeRows(ctx, tx, resumedExecution, turn)
		})
	}
	if err := admitOnce(); err != nil {
		t.Fatal(err)
	}
	if err := admitOnce(); !errors.Is(err, agentexecutionapp.ErrFanoutWakeNotQueued) {
		t.Fatalf("second admission = %v", err)
	}
	if state, _ := h.waitState(waitID); state != "RESUMED" {
		t.Fatalf("wait %s", state)
	}
	var conditionJob, fanoutJob bool
	err = h.repo.projects.WithinProjectTx(ctx, h.project, interruptWriteTx, func(tx sqlExecutor) error {
		if conditionJob, err = isConditionResumeExecution(ctx, tx, resumedExecution); err != nil {
			return err
		}
		fanoutJob, err = isFanoutWakeExecution(ctx, tx, resumedExecution)
		return err
	})
	if err != nil || !conditionJob || fanoutJob {
		t.Fatalf("claim gate: condition %v fanout %v %v", conditionJob, fanoutJob, err)
	}
	// The resumed run settles: its claim consumes the card.
	if err := h.repo.projects.WithinProjectTx(ctx, h.project, interruptWriteTx, func(tx sqlExecutor) error {
		return consumeConditionCards(ctx, tx, resumedExecution, 1)
	}); err != nil {
		t.Fatal(err)
	}
	if _, state, _ := h.cardOf(response); state != "CONSUMED" {
		t.Fatalf("card %s after the resumed run settled", state)
	}
}

// TestPostgresTargetsAreSharedPerCredentialAndCapped: one target per
// repository, commit and credential; the project cap and one wait per
// response.
func TestPostgresTargetsAreSharedPerCredentialAndCapped(t *testing.T) {
	h := newWaitHarness(t)
	ctx := t.Context()
	var waitIDs []string
	var responses []string
	for i := 0; i < 3; i++ {
		response := h.newResponse()
		key := "toolkit:1:5"
		if i == 2 {
			key = "toolkit:1:6"
		}
		waitID, refusal := h.insert(response, key, 3)
		if refusal != "" {
			t.Fatalf("wait %d refused %q", i, refusal)
		}
		waitIDs, responses = append(waitIDs, waitID), append(responses, response)
	}
	if n := h.count(`SELECT count(*) FROM elitea_runtime.external_condition_targets`); n != 2 {
		t.Fatalf("%d targets for two credentials", n)
	}
	if _, refusal := h.insert(responses[0], "toolkit:1:5", 25); refusal != externalwait.RefusalOneWaitPerResponse {
		t.Fatalf("second wait of a response = %q", refusal)
	}
	if _, refusal := h.insert(h.newResponse(), "toolkit:1:5", 3); refusal != externalwait.RefusalTooManyWaits {
		t.Fatalf("fourth wait under a cap of 3 = %q", refusal)
	}
	// Unarmed waits are not polled; armed ones are, one target per key.
	if targets, err := h.waits.ClaimTargets(ctx, time.Now(), 32, time.Minute); err != nil || len(targets) != 0 {
		t.Fatalf("unarmed targets claimed: %d %v", len(targets), err)
	}
	for i, response := range responses {
		h.arm(response, waitIDs[i])
	}
	targets, err := h.waits.ClaimTargets(ctx, time.Now(), 32, time.Minute)
	if err != nil || len(targets) != 2 {
		t.Fatalf("claimed %d targets: %v", len(targets), err)
	}
	waitsByKey := map[string]int{}
	for _, target := range targets {
		waitsByKey[target.CredentialKey] = len(target.Waits)
	}
	if waitsByKey["toolkit:1:5"] != 2 || waitsByKey["toolkit:1:6"] != 1 {
		t.Fatalf("waits per target = %v", waitsByKey)
	}
	// A leased target is skipped by another replica's pass.
	if again, err := h.waits.ClaimTargets(ctx, time.Now(), 32, time.Minute); err != nil || len(again) != 0 {
		t.Fatalf("leased targets claimed again: %d %v", len(again), err)
	}
	for _, target := range targets {
		if err := h.waits.RecordPoll(ctx, conditionwait.PollRecord{TargetID: target.ID, CredentialKey: target.CredentialKey,
			Polled: true, NextPollAt: time.Now().Add(time.Minute), Budget: externalwait.Budget{}.Charge(time.Now())}); err != nil {
			t.Fatal(err)
		}
	}
	if again, err := h.waits.ClaimTargets(ctx, time.Now(), 32, time.Minute); err != nil || len(again) != 0 {
		t.Fatalf("a target was due before its next poll: %d %v", len(again), err)
	}
	if n := h.count(`SELECT poll_count FROM elitea_runtime.external_waits WHERE wait_id = $1::uuid`, waitIDs[0]); n != 2 {
		t.Fatalf("poll count %d", n)
	}
}

// TestPostgresStopAndSuspensionEndWaitsForGood (A1.6).
func TestPostgresStopAndSuspensionEndWaitsForGood(t *testing.T) {
	h := newWaitHarness(t)
	ctx := t.Context()
	stopped := h.newResponse()
	stoppedWait, _ := h.insert(stopped, "toolkit:1:5", 25)
	h.arm(stopped, stoppedWait)
	if err := h.repo.projects.WithinProjectTx(ctx, h.project, interruptWriteTx, func(tx sqlExecutor) error {
		_, err := h.repo.CancelAllForResponse(ctx, tx, stopped, domain.Closer{ActorUserID: interruptOwner})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if state, reason := h.waitState(stoppedWait); state != "CANCELLED" || reason != externalwait.EndStopped {
		t.Fatalf("stopped wait %s %s", state, reason)
	}
	suspended := h.newResponse()
	suspendedWait, _ := h.insert(suspended, "toolkit:1:5", 25)
	h.arm(suspended, suspendedWait)
	if _, err := h.waits.Decide(ctx, conditionwait.Decision{WaitID: suspendedWait, Result: []byte(`{"status":"completed"}`),
		Status: "completed", ResumedBy: externalwait.ResumedByCondition}); err != nil {
		t.Fatal(err)
	}
	// A project suspension commits while the resume is queued.
	if err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		_, err := cancelWaitsForSuspension(ctx, tx, "project", "", h.project, objectids.ApplicationID{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if state, reason := h.waitState(suspendedWait); state != "CANCELLED" || reason != externalwait.EndSuspended {
		t.Fatalf("suspended wait %s %s", state, reason)
	}
	if targets, err := h.waits.ClaimConditionWakes(ctx, 16, time.Minute, 20); err != nil || len(targets) != 0 {
		t.Fatalf("a suspended wait's wake was claimed: %d %v", len(targets), err)
	}
	// The sweep closes its card; lifting the suspension resumes nothing.
	if _, err := h.waits.Sweep(ctx, time.Now(), 16); err != nil {
		t.Fatal(err)
	}
	if _, state, _ := h.cardOf(suspended); state != "CANCELLED" && state != "SUPERSEDED" {
		t.Fatalf("suspended wait's card %s", state)
	}
	if n := h.count(`SELECT count(*) FROM elitea_runtime.external_waits WHERE state IN ('WAITING', 'DECIDED')`); n != 0 {
		t.Fatalf("%d waits still open", n)
	}
}

// TestPostgresConditionLinksSplitPositionFromCount: an automatic resume
// raises continuations, a person's Continue now does not, and
// max_continuations = 1 refuses the second automatic resume.
func TestPostgresConditionLinksSplitPositionFromCount(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := t.Context()
	root := strings.Repeat("c1", 16)
	grant := uuid.NewString()
	conversation := "8a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return startRunChain(ctx, tx, unattended.ChainStart{
			RootExecutionID: root, ProjectID: objectids.ProjectIDFromTestNumber(1), OwnerUserID: objectids.UserIDFromTestNumber(4711), ConversationUUID: conversation,
			Origin: unattended.OriginCloud, TriggerOrigin: "manual",
			Grant:  unattended.Grant{GrantID: grant, ContinueStepLimit: true},
			Limits: unattended.Limits{MaxContinuations: 1, Deadline: time.Hour},
		})
	}); err != nil {
		t.Fatal(err)
	}
	link := func(execution string, uncounted bool) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := continueRunChain(ctx, tx, unattended.ChainContinue{RootExecutionID: root, ExecutionID: execution,
				Kind: unattended.LinkConditionResume, OwnerUserID: objectids.UserIDFromTestNumber(4711), GrantID: grant, ProjectID: objectids.ProjectIDFromTestNumber(1),
				ConversationUUID: conversation, Uncounted: uncounted})
			return err
		})
	}
	if err := link(strings.Repeat("d1", 16), false); err != nil {
		t.Fatalf("automatic resume: %v", err)
	}
	if err := link(strings.Repeat("d2", 16), true); err != nil {
		t.Fatalf("person's resume at the limit: %v", err)
	}
	var limit *unattended.ChainLimitError
	if err := link(strings.Repeat("d3", 16), false); !errors.As(err, &limit) || limit.Limit != unattended.LimitContinuations {
		t.Fatalf("second automatic resume = %v", err)
	}
	var continuations, links, uncounted int
	if err := pool.QueryRow(ctx, `
SELECT c.continuations, (SELECT count(*) FROM elitea_runtime.run_chain_links WHERE root_execution_id = $1),
       (SELECT count(*) FROM elitea_runtime.run_chain_links WHERE root_execution_id = $1 AND NOT counted
          AND continuation_index = 2)
FROM elitea_runtime.run_chains c WHERE c.root_execution_id = $1`, root).Scan(&continuations, &links, &uncounted); err != nil {
		t.Fatal(err)
	}
	if continuations != 1 || links != 3 || uncounted != 1 {
		t.Fatalf("continuations %d links %d uncounted-at-2 %d", continuations, links, uncounted)
	}
	_ = context.Background()
}

// TestPostgresPollerSwitchedOffRefusesWaits: an operator who switches the
// poller routine off on Schedules & Tasks stops new waits (the admission
// refuses poller_unavailable); before the routine registers it counts as on.
func TestPostgresPollerSwitchedOffRefusesWaits(t *testing.T) {
	h := newWaitHarness(t)
	ctx := t.Context()
	if running, err := h.waits.PollerRunning(ctx); err != nil || !running {
		t.Fatalf("unregistered routine = %v %v", running, err)
	}
	h.exec(`INSERT INTO elitea_runtime.platform_routines (id, owner, default_schedule, enabled)
VALUES ($1, 'main', '* * * * *', false)`, conditionwait.JobID)
	if running, err := h.waits.PollerRunning(ctx); err != nil || running {
		t.Fatalf("switched-off routine = %v %v", running, err)
	}
}

// TestPostgresRateBudgetMergesAcrossTargets: two targets of one credential
// write their polls relative to the stored row: the count adds up, and a
// block one set is never cleared by the other's stale copy (code review on
// #4126).
func TestPostgresRateBudgetMergesAcrossTargets(t *testing.T) {
	h := newWaitHarness(t)
	ctx := t.Context()
	key := "toolkit:1:5"
	until := time.Now().Add(20 * time.Minute).UTC().Truncate(time.Second)
	write := func(budget externalwait.Budget, charged int) {
		if err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
			return mergeRateBudget(ctx, tx, key, budget, charged)
		}); err != nil {
			t.Fatal(err)
		}
	}
	write(externalwait.Budget{}.Block(until), 1)
	write(externalwait.Budget{}, 1) // a stale copy with no block
	write(externalwait.Budget{}.Observe(5000, 4000, until), 1)
	budget, err := h.waits.ReadBudget(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if budget.PollsUsed != 3 || !budget.BlockedUntil.Equal(until) || budget.Limit != 5000 || budget.Remaining != 4000 {
		t.Fatalf("budget = %+v", budget)
	}
}

// TestPostgresGovernedTargetsAreTheirRunsOwnAndShareTheCredentialsBudget
// (#4127): two governed runs that use one credential reference are two
// targets and draw on one hourly budget, and the cheap limits answer before
// anything is written.
func TestPostgresGovernedTargetsAreTheirRunsOwnAndShareTheCredentialsBudget(t *testing.T) {
	h := newWaitHarness(t)
	ctx := t.Context()
	first, second := h.newResponse(), h.newResponse()
	reference := "reference:1:0192f0aa-0000-7000-8000-000000000004"
	_, refusal := h.insert(first, reference+":run:"+h.executions[first], 25)
	if refusal != "" {
		t.Fatalf("first refused %q", refusal)
	}
	if _, refusal = h.insert(second, reference+":run:"+h.executions[second], 25); refusal != "" {
		t.Fatalf("second refused %q", refusal)
	}
	if n := h.count(`SELECT count(*) FROM elitea_runtime.external_condition_targets`); n != 2 {
		t.Fatalf("%d targets for two runs", n)
	}
	if n := h.count(`SELECT count(*) FROM elitea_runtime.external_condition_rate_budgets`); n != 1 {
		t.Fatalf("%d budget rows for one credential reference", n)
	}
	budget, err := h.waits.ReadBudget(ctx, reference)
	if err != nil || budget.PollsUsed != 2 {
		t.Fatalf("budget %+v %v", budget, err)
	}
	// The cheap limits are answered without a write.
	if got, err := h.waits.WaitLimitRefusal(ctx, h.run(first), 25); err != nil || got != externalwait.RefusalOneWaitPerResponse {
		t.Fatalf("a response with a wait = %q %v", got, err)
	}
	if got, err := h.waits.WaitLimitRefusal(ctx, h.run(h.newResponse()), 2); err != nil || got != externalwait.RefusalTooManyWaits {
		t.Fatalf("a project at its cap = %q %v", got, err)
	}
	if got, err := h.waits.WaitLimitRefusal(ctx, h.run(h.newResponse()), 25); err != nil || got != "" {
		t.Fatalf("a free response = %q %v", got, err)
	}
}
