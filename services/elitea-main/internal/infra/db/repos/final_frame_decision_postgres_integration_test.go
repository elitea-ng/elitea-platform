package repos

import (
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"strings"
	"testing"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	recoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/noderecovery"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
)

// A final frame locks the job and then the answer. A decision on a card of
// the same live run locks the answer, and then its replay event references
// the job. The two must not deadlock, in either order.

// finalFrame is one way a live run ends. parked: the run waits for its cards.
type finalFrame struct {
	name       string
	parked     bool
	settlement string
	prepare    func(h *terminalHarness, key string) (func() error, executionapp.SettlementProposal)
}

var finalFrames = []finalFrame{
	{name: "error", settlement: "FAILED",
		prepare: func(h *terminalHarness, _ string) (func() error, executionapp.SettlementProposal) {
			frame := h.failure()
			return func() error { _, err := h.projectFailure(frame); return err }, frame.Frame.Settlement
		}},
	{name: "result", settlement: "SUCCEEDED",
		prepare: func(h *terminalHarness, _ string) (func() error, executionapp.SettlementProposal) {
			frame := h.success(outputapp.AgentExecutionTerminalCompleted, "full_message", `{"thread_id":"thread-1"}`)
			return func() error { _, err := h.projectSuccess(frame); return err }, frame.Frame.Settlement
		}},
	{name: "paused", parked: true, settlement: "SUCCEEDED",
		prepare: func(h *terminalHarness, key string) (func() error, executionapp.SettlementProposal) {
			payload := parkedPayload(0, [2]string{key, h.interruptID(h.response, key)})
			frame := h.success(outputapp.AgentExecutionTerminalPausedHITL, "agent_hitl_interrupt",
				`{"thread_id":"thread-1","fanout_parked_v1":`+string(payload)+`}`)
			return func() error { _, err := h.projectSuccess(frame); return err }, frame.Frame.Settlement
		}},
}

// cardDecision is one way a person decides a card.
type cardDecision struct{ name, fixture, action, value string }

var cardDecisions = []cardDecision{
	{"approve", "fanout-interrupt-card-v1.json", "approve", ""},
	{"reject", "fanout-interrupt-card-v1.json", "reject", ""},
	{"answer", "fanout-interrupt-card-v1.map-ask-user.json", "answer", "yes"},
}

func (h *terminalHarness) decision(key string, d cardDecision) func() error {
	return func() error {
		_, err := h.decide(interruptOwner, h.response, key, "overlap", d.action, d.value)
		return err
	}
}

// transitions counts the audit rows of a transition of the card.
func (h *terminalHarness) transitions(key, transition string) (n int) {
	h.t.Helper()
	for _, row := range h.audit(h.response, key) {
		if strings.HasPrefix(row, transition+":") {
			n++
		}
	}
	return n
}

func forEachFrameAndDecision(t *testing.T, run func(*testing.T, *terminalHarness, finalFrame, cardDecision)) {
	for _, frame := range finalFrames {
		for _, d := range cardDecisions {
			t.Run(frame.name+"/"+d.name, func(t *testing.T) { run(t, newTerminalHarness(t), frame, d) })
		}
	}
}

// The decision wins: it is stored once, and the final frame is accepted. A
// parked run gets its one wake; any other run ended, so the card closes.
func TestADecisionThatAFinalFrameOverlapsIsKeptOnce(t *testing.T) {
	forEachFrameAndDecision(t, func(t *testing.T, h *terminalHarness, frame finalFrame, d cardDecision) {
		key := h.raise(h.response, d.fixture)
		project, settlement := frame.prepare(h, key)
		h.overlap("elitea_runtime.execution_interrupts", h.decision(key, d), project)
		h.inbox(1)
		if state, n := h.cardState(h.response, key), h.transitions(key, "DECIDED"); state != "DECIDED" || n != 1 {
			t.Fatalf("card = %s after %d decisions", state, n)
		}
		h.settle(settlement, frame.settlement)
		if _, err := h.repo.CloseStrandedCards(t.Context()); err != nil {
			t.Fatal(err)
		}
		state, wakes := h.cardState(h.response, key), h.wakes(h.response)
		if frame.parked {
			if state != "DECIDED" || len(wakes) != 1 || !strings.HasPrefix(wakes[0], "QUEUED:1:") {
				t.Fatalf("parked: card = %s, wakes = %v", state, wakes)
			}
		} else if state != "SUPERSEDED" || len(wakes) != 0 {
			t.Fatalf("ended: card = %s, wakes = %v", state, wakes)
		}
	})
}

// The final frame wins: the run can no longer apply a decision, so the person
// is told that nothing waits, and nothing is stored. Only a parked run still
// takes the decision, with its one wake.
func TestADecisionAfterTheFinalFrameIsRefused(t *testing.T) {
	forEachFrameAndDecision(t, func(t *testing.T, h *terminalHarness, frame finalFrame, d cardDecision) {
		key := h.raise(h.response, d.fixture)
		project, settlement := frame.prepare(h, key)
		frameErr, decisionErr := h.overlapResults("p_00000000000000000000000000000001.chat_message_group", project, h.decision(key, d))
		if frameErr != nil {
			t.Fatalf("final frame = %v", frameErr)
		}
		h.inbox(1)
		if frame.parked {
			if decisionErr != nil {
				t.Fatalf("decision on a parked run = %v", decisionErr)
			}
			if wakes := h.wakes(h.response); len(wakes) != 1 || h.transitions(key, "DECIDED") != 1 {
				t.Fatalf("parked run's wakes = %v", wakes)
			}
			h.settle(settlement, frame.settlement)
			return
		}
		if !errors.Is(decisionErr, domain.ErrAlreadyResolved) {
			t.Fatalf("decision after the final frame = %v, want already resolved", decisionErr)
		}
		// Before and after the settlement, a retry gets the same answer.
		if err := h.decision(key, d)(); !errors.Is(err, domain.ErrAlreadyResolved) {
			t.Fatalf("retry before the settlement = %v", err)
		}
		h.settle(settlement, frame.settlement)
		if err := h.decision(key, d)(); !errors.Is(err, domain.ErrAlreadyResolved) {
			t.Fatalf("retry after the settlement = %v", err)
		}
		if state := h.cardState(h.response, key); state != "CANCELLED" || h.transitions(key, "DECIDED") != 0 {
			t.Fatalf("card = %s, audit = %v", state, h.audit(h.response, key))
		}
	})
}

// expiredApproval raises an approval card of an unattended run whose wait is
// over, and returns the sweep that times it out.
func (h *terminalHarness) expiredApproval() (string, func() error) {
	h.t.Helper()
	h.makeUnattended(h.response, "webhook")
	h.setRunPolicy("notify_and_wait")
	key, _ := h.raiseLedgered(h.response)
	h.exec(`UPDATE elitea_runtime.unattended_approval_actions SET expires_at = clock_timestamp() - interval '1 second'
WHERE execution_id = $1`, h.execution)
	store, err := NewUnattendedApprovalsRepository(h.pool)
	if err != nil {
		h.t.Fatal(err)
	}
	return key, func() error { _, err := store.ExpireUnattendedWaits(h.t.Context(), 16); return err }
}

// The timeout wins: the run is cancelled, so its late final frame is too.
func TestAFinalFrameThatOverlapsAnApprovalTimeoutIsCancelled(t *testing.T) {
	for _, frame := range finalFrames {
		t.Run(frame.name, func(t *testing.T) {
			h := newTerminalHarness(t)
			key, expire := h.expiredApproval()
			project, _ := frame.prepare(h, key)
			timeoutErr, frameErr := h.overlapResults("elitea_runtime.unattended_approval_actions", expire, project)
			if timeoutErr != nil || !errors.Is(frameErr, outputapp.ErrOutputCancelled) {
				t.Fatalf("timeout = %v, frame = %v", timeoutErr, frameErr)
			}
			if state := h.cardState(h.response, key); state != "CANCELLED" {
				t.Fatalf("card = %s", state)
			}
			if !strings.Contains(h.answer(), ApprovalTimedOutCode) {
				t.Fatalf("answer = %s", h.answer())
			}
		})
	}
}

// The final frame wins: the timeout closes the approval once, but the answer
// and the outcome of a run that ended stay. A parked run still waits for the
// approval, so its timeout is what the answer shows.
func TestAnApprovalTimeoutAfterTheFinalFrameKeepsTheAnswer(t *testing.T) {
	for _, frame := range finalFrames {
		t.Run(frame.name, func(t *testing.T) {
			h := newTerminalHarness(t)
			key, expire := h.expiredApproval()
			project, settlement := frame.prepare(h, key)
			h.overlap("p_00000000000000000000000000000001.chat_message_group", project, expire)
			h.inbox(1)
			if timedOut := strings.Contains(h.answer(), ApprovalTimedOutCode); timedOut != frame.parked {
				t.Fatalf("answer = %s", h.answer())
			}
			if state := h.cardState(h.response, key); state != "CANCELLED" {
				t.Fatalf("card = %s", state)
			}
			outcomes := ledgerOutcomes(readApprovalLedger(t, h.pool, h.execution))
			want := "decision:cancelled"
			if frame.parked {
				want = "decision:timed_out"
			}
			if !slices.Equal(outcomes, []string{"pause:paused", "notice:unattended_waiting", want}) {
				t.Fatalf("approval ledger = %v", outcomes)
			}
			h.settle(settlement, frame.settlement)
		})
	}
}

// A progress frame takes the same locks as a final frame: the second card of
// a fan-out run can arrive while the person decides the first.
func TestADecisionAndAProgressFrameThatOverlapBothFinish(t *testing.T) {
	h := newTerminalHarness(t)
	first := h.raise(h.response, "fanout-interrupt-card-v1.json")
	second, raw := h.card("fanout-interrupt-card-v1.map-ask-user.json", nil)
	h.overlap("elitea_runtime.execution_interrupts", h.decision(first, cardDecisions[0]), func() error {
		return h.repo.shared.WithinTx(t.Context(), interruptWriteTx, func(tx sqlExecutor) error {
			frame := outputapp.NodeEventFrame{TenantID: objectids.ProjectIDFromTestNumber(1).String(), Fence: h.fence}
			if ok, err := lockNodeEventAuthority(t.Context(), tx, frame, objectids.ProjectIDFromTestNumber(1), objectids.ProjectIDFromTestNumber(1)); err != nil || !ok {
				return errors.Join(err, errors.New("the progress frame lost its claim"))
			}
			_, err := raiseExecutionInterrupt(t.Context(), tx, h.raiseInput(h.response, raw))
			return err
		})
	})
	if got := h.cardState(h.response, first) + " " + h.cardState(h.response, second); got != "DECIDED PENDING" {
		t.Fatalf("cards = %s", got)
	}
}

// The worker's acknowledgement locks the job and then the card. A new turn
// closes the same card and then references the job.
func TestAnAcknowledgementAndANewTurnThatOverlapBothFinish(t *testing.T) {
	h := newTerminalHarness(t)
	key := h.raise(h.response, "fanout-interrupt-card-v1.json")
	if err := h.decision(key, cardDecisions[0])(); err != nil {
		t.Fatal(err)
	}
	next := h.newResponse()
	var claimID string
	if err := h.pool.QueryRow(t.Context(), `SELECT claim_id FROM elitea_runtime.execution_claims WHERE execution_id = $1`,
		h.execution).Scan(&claimID); err != nil {
		t.Fatal(err)
	}
	fence := domain.ClaimFence{ClaimID: claimID, ExecutionID: h.execution, Generation: 1,
		WorkloadIdentity: h.fence.WorkloadIdentity, FenceToken: h.fence.Token[:]}
	fetched, err := h.repo.FetchDecided(t.Context(), fence)
	if err != nil || len(fetched.Decisions) != 1 {
		t.Fatalf("fetch = %+v %v", fetched, err)
	}
	decided := fetched.Decisions[0]
	turnErr, ackErr := h.overlapResults("elitea_runtime.execution_interrupts", func() error {
		return h.repo.projects.WithinProjectTx(t.Context(), objectids.ProjectIDFromTestNumber(1), interruptWriteTx, func(tx sqlExecutor) error {
			_, err := supersedeEarlierTurnInterrupts(t.Context(), tx, objectids.ProjectIDFromTestNumber(1), h.conversation, next, interruptOwner)
			return err
		})
	}, func() error {
		_, err := h.ack(fence, domain.Ack{InterruptKey: key, RequestID: decided.RequestID,
			Revision: decided.Revision, DecisionSHA256: decided.DecisionSHA256, Outcome: domain.AckStale})
		return err
	})
	if turnErr != nil || !errors.Is(ackErr, domain.ErrAckConflict) {
		t.Fatalf("new turn = %v, acknowledgement = %v", turnErr, ackErr)
	}
	if state := h.cardState(h.response, key); state != "SUPERSEDED" {
		t.Fatalf("card = %s", state)
	}
}

// A recovery read locks the job and the answer in one statement.
func TestADecisionAndARecoveryReadThatOverlapBothFinish(t *testing.T) {
	h := newTerminalHarness(t)
	key := h.raise(h.response, "fanout-interrupt-card-v1.json")
	h.overlap("elitea_runtime.execution_interrupts", h.decision(key, cardDecisions[0]), func() error {
		return h.repo.projects.WithinProjectTx(t.Context(), objectids.ProjectIDFromTestNumber(1), interruptWriteTx, func(tx sqlExecutor) error {
			_, err := lockPublicRecoveryScope(t.Context(), tx, recoveryapp.Selector{
				ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: interruptAsker, ResponseMessageID: h.response})
			return err
		})
	})
}

// newTurn writes the question of a new turn, which locks the conversation,
// and then closes the open cards of the earlier answer, as an admission does.
func (h *terminalHarness) newTurn(next string) func() error {
	return func() error {
		return h.repo.projects.WithinProjectTx(h.t.Context(), objectids.ProjectIDFromTestNumber(1), interruptWriteTx, func(tx sqlExecutor) error {
			if _, err := tx.Exec(h.t.Context(), `
INSERT INTO chat_message_group (uuid, author_participant_id, conversation_id, created_at)
SELECT gen_random_uuid(), question.author_participant_id, question.conversation_id, now() AT TIME ZONE 'UTC'
FROM chat_message_group answer JOIN chat_message_group question ON question.id = answer.reply_to_id
WHERE answer.uuid = $1::uuid`, next); err != nil {
				return err
			}
			_, err := supersedeEarlierTurnInterrupts(h.t.Context(), tx, objectids.ProjectIDFromTestNumber(1), h.conversation, next, interruptAsker)
			return err
		})
	}
}

// The worker's steering call locks the job, and its injected message then
// locks the conversation. A new turn takes the two in the other order.
func TestASteeringMessageAndANewTurnThatOverlapBothFinish(t *testing.T) {
	h := newTerminalHarness(t)
	key := h.raise(h.response, "fanout-interrupt-card-v1.json")
	next := h.newResponse()
	const steering = "22222222-3333-4444-8555-666666666666"
	h.exec(`INSERT INTO elitea_runtime.execution_steering_messages (
    steering_id, execution_id, generation, project_id, response_message_id, author_user_id, idempotency_key,
    content, state, claim_lease_epoch)
VALUES ($1::uuid, $2, 1, 1, $3::uuid, 8, 'steer', 'use the staging database', 'claimed', 1)`, steering, h.execution, h.response)
	repository, err := NewSteeringRepository(h.pool)
	if err != nil {
		t.Fatal(err)
	}
	h.overlap("elitea_runtime.execution_interrupts", h.newTurn(next), func() error {
		_, _, err := repository.ClaimSteering(t.Context(), agentexecutionapp.SteeringClaimRequest{
			Fence: h.fence, Acknowledged: []string{steering}, AcknowledgeOnly: true})
		return err
	})
	assertPostgresCount(t, t.Context(), h.pool, 1, `SELECT count(*) FROM elitea_runtime.execution_steering_messages
WHERE steering_id = $1::uuid AND state = 'injected'`, steering)
	if state := h.cardState(h.response, key); state != "SUPERSEDED" {
		t.Fatalf("card = %s", state)
	}
}

// The worker parks a run that has open cards, so a root pause leaves nobody to
// read their decision. The decision gets one answer, before the settlement and
// after it, and the root pause stays on the answer.
func TestARootPauseKeepsItsPauseAndRefusesACard(t *testing.T) {
	h := newTerminalHarness(t)
	key := h.raise(h.response, "fanout-interrupt-card-v1.json")
	frame := h.success(outputapp.AgentExecutionTerminalPausedHITL, "agent_hitl_interrupt", hitlPauseMetadata)
	if _, err := h.projectSuccess(frame); err != nil {
		t.Fatal(err)
	}
	for _, when := range []string{"before", "after"} {
		if err := h.decision(key, cardDecisions[0])(); !errors.Is(err, domain.ErrAlreadyResolved) {
			t.Fatalf("decision %s the settlement = %v", when, err)
		}
		if when == "before" {
			h.settle(frame.Frame.Settlement, "SUCCEEDED")
		}
	}
	if answer := h.answer(); !strings.Contains(answer, "hitl_interrupts") || h.transitions(key, "DECIDED") != 0 {
		t.Fatalf("answer = %s", answer)
	}
}
