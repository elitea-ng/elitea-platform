package repos

import (
	"context"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	retentionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conversationretention"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// #4124: a run whose chat answer was deleted while it ran could never end.
// The delete left the run RUNNING, and Main refused every terminal frame of
// it ("current agent terminal response message group is unavailable"), so the
// run never settled and the worker replayed the frame on each new claim.

// terminalHarness is one running, claimed agent run with its streaming
// answer in a conversation.
type terminalHarness struct {
	*wakeHarness
	conversations *ConversationsRepo
	response      string
	execution     string
	generation    string
	fence         runtimedomain.Fence
}

func newTerminalHarness(t *testing.T) *terminalHarness {
	t.Helper()
	return newTerminalHarnessIn(t, postgresIntegrationTenantID)
}

// newTerminalHarnessIn is newTerminalHarness in another project (auditedProject
// for the tests whose code appends to the security audit chain).
func newTerminalHarnessIn(t *testing.T, project objectids.ProjectID) *terminalHarness {
	t.Helper()
	w := newWakeHarnessIn(t, project)
	h := &terminalHarness{wakeHarness: w, conversations: NewConversationsRepo(w.pool), response: w.newResponse()}
	h.execution = w.executions[h.response]
	h.generation = "11111111-2222-4333-8444-555555555555"
	h.exec(`UPDATE elitea_runtime.agent_execution_jobs
SET client_stream_id = $2, client_execution_generation = $3 WHERE execution_id = $1`, h.execution, w.conversation, h.generation)
	h.bindAnswer(h.execution, h.generation)
	claim := w.bindLiveClaim(h.response)
	h.fence = runtimedomain.Fence{
		CommandID: "command-" + h.execution, ExecutionID: h.execution, Generation: 1,
		WorkloadIdentity: claim.WorkloadIdentity, WorkloadSessionID: "session-" + h.execution,
		ProducerID: "rust-worker-1", ClaimAttempt: 1, LeaseEpoch: 1,
	}
	copy(h.fence.Token[:], claim.FenceToken)
	return h
}

// bindAnswer points the answer at an execution, as an admission does.
func (h *terminalHarness) bindAnswer(execution, generation string) {
	h.exec(`UPDATE p_00000000000000000000000000000001.chat_message_group SET task_id = $2,
meta = COALESCE(meta, '{}'::jsonb) || jsonb_build_object('execution_generation', $3::text)
WHERE uuid = $1::uuid`, h.response, execution, generation)
}

// loseAnswer removes the answer without the run being told: what a Main
// before #4124 did on a delete.
func (h *terminalHarness) loseAnswer() {
	h.exec(`DELETE FROM p_00000000000000000000000000000001.chat_message_group WHERE uuid = $1::uuid`, h.response)
}

func (h *terminalHarness) settlement(sequence uint64, outcome executionapp.SettlementOutcome, wire runtimev1.ExecutionOutcomeV1, payload runtimedomain.Digest) (executionapp.SettlementProposal, []byte) {
	h.t.Helper()
	proposal := executionapp.SettlementProposal{
		Fence: h.fence, ProposalID: h.fence.CommandID + ":settlement", Outcome: outcome,
		TerminalLogicalOutputID: "agent-execution:" + h.execution,
		TerminalEventID:         terminalEventID(h.fence, sequence), TerminalSequence: sequence,
		TerminalPayloadDigest: payload, IdempotencyKey: h.fence.CommandID + ":prepare-settlement",
	}
	encoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(&runtimev1.SettlementProposalV1{
		ProposalId: proposal.ProposalID, RequestedOutcome: wire,
		TerminalLogicalOutputId: proposal.TerminalLogicalOutputID, TerminalEventId: proposal.TerminalEventID,
		TerminalSequence: sequence, TerminalPayloadDigest: postgresDigestV1(payload),
		PrepareIdempotencyKey: proposal.IdempotencyKey,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	proposal.ProposalDigest = runtimedomain.SHA256(encoded)
	return proposal, encoded
}

func terminalEventID(fence runtimedomain.Fence, sequence uint64) string {
	return fence.CommandID + ":" + string(rune('0'+sequence))
}

// failure is the run's terminal error frame.
func (h *terminalHarness) failure() outputapp.RuntimeFailureProjection { return h.failureAt(1) }

func (h *terminalHarness) failureAt(sequence uint64) outputapp.RuntimeFailureProjection {
	h.t.Helper()
	const message = "The runtime operation failed."
	payload, err := proto.MarshalOptions{Deterministic: true}.Marshal(&runtimev1.RuntimeErrorV1{
		Code: runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_INTERNAL, SafeMessage: message,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	digest := runtimedomain.SHA256(payload)
	settlement, encoded := h.settlement(sequence, executionapp.SettlementFailed,
		runtimev1.ExecutionOutcomeV1_EXECUTION_OUTCOME_V1_FAILED, digest)
	return outputapp.RuntimeFailureProjection{
		CapabilityID: executiondomain.AgentApplicationCapability,
		BrowserData:  []byte(`{"code":"INTERNAL","safe_message":"The runtime operation failed.","retryable":false}`),
		Frame: outputapp.RuntimeFailureFrame{
			StreamID: h.execution + ":1", TenantID: h.project.String(), ResourceProjectID: h.project.String(), ProjectionProjectID: h.project.String(),
			WorkloadSessionID: h.fence.WorkloadSessionID, ProducerID: h.fence.ProducerID,
			EventID: terminalEventID(h.fence, sequence), LogicalOutputID: "agent-execution:" + h.execution, Sequence: sequence,
			OccurredAt: time.Now().UTC().Truncate(time.Millisecond), Fence: h.fence, PayloadDigest: digest,
			EncodedFailure: payload, Settlement: settlement, EncodedSettlement: encoded,
			Failure: outputapp.RuntimeFailure{Code: "INTERNAL", SafeMessage: message},
		},
	}
}

func (h *terminalHarness) projectFailure(projection outputapp.RuntimeFailureProjection) (outputapp.ProjectionOutcome, error) {
	h.t.Helper()
	repository, err := NewRuntimeFailureResultsRepository(h.pool)
	if err != nil {
		h.t.Fatal(err)
	}
	return repository.ProjectRuntimeFailure(h.t.Context(), projection)
}

// success stores the run's last node event and returns the terminal that
// names it: a completed answer, or a pause.
func (h *terminalHarness) success(state outputapp.AgentExecutionTerminalState, kind, metadata string) outputapp.AgentExecutionProjection {
	h.t.Helper()
	event := []byte(`{"type":"` + kind + `","stream_id":"` + h.conversation + `","message_id":"` + h.response +
		`","content":"done","references":[],"sio_event":"chat_predict","execution_generation":"` + h.generation +
		`","response_metadata":` + metadata + `}`)
	eventDigest := runtimedomain.SHA256(event)
	h.exec(`
WITH event AS (
  INSERT INTO elitea_runtime.execution_replay_events
    (event_id, execution_id, generation, projection_project_id, event_type, event_bytes, event_digest)
  VALUES ($2, $1, 1, '00000000-0000-0000-0000-000000000001'::uuid, $5, $3, $4) RETURNING cursor)
INSERT INTO elitea_runtime.execution_replay_state
  (execution_id, generation, projection_project_id, last_node_sequence, last_node_event_id,
   last_node_event_bytes, last_node_event_digest, last_node_cursor)
SELECT $1, 1, '00000000-0000-0000-0000-000000000001'::uuid, 1, $2, $3, $4, event.cursor FROM event`,
		h.execution, terminalEventID(h.fence, 1), event, eventDigest[:], replayEventNodeEvent)
	payload := []byte("agent-execution-result")
	digest := runtimedomain.SHA256(payload)
	settlement, encoded := h.settlement(2, executionapp.SettlementSucceeded,
		runtimev1.ExecutionOutcomeV1_EXECUTION_OUTCOME_V1_SUCCEEDED, digest)
	return outputapp.AgentExecutionProjection{
		Expected: outputapp.ExpectedAgentExecution{
			TenantID: h.project.String(), ResourceProjectID: h.project.String(), ProjectionProjectID: h.project.String(),
			CapabilityID: executiondomain.AgentApplicationCapability, CommandID: h.fence.CommandID,
			ExecutionID: h.execution, Generation: 1, LogicalOutputID: "agent-execution:" + h.execution,
			ClientStreamID: h.conversation, ClientMessageID: h.response,
			ClientExecutionGeneration: h.generation, SIOEvent: "chat_predict",
		},
		Frame: outputapp.AgentExecutionFrame{
			StreamID: h.execution + ":1", TenantID: h.project.String(), ResourceProjectID: h.project.String(), ProjectionProjectID: h.project.String(),
			WorkloadSessionID: h.fence.WorkloadSessionID, ProducerID: h.fence.ProducerID,
			EventID: terminalEventID(h.fence, 2), LogicalOutputID: "agent-execution:" + h.execution, Sequence: 2,
			OccurredAt: time.Now().UTC().Truncate(time.Millisecond), Fence: h.fence, PayloadDigest: digest,
			EncodedResult: payload, Settlement: settlement, EncodedSettlement: encoded,
			Result: outputapp.AgentExecutionResult{
				InputBundleID: "bundle-" + h.execution, InputBundleDigest: digest, RequestEntryID: "request",
				RequestImmutableVersion: "1", RequestContentDigest: digest, TerminalState: state,
				ResultArtifact: outputapp.AgentExecutionArtifactReference{
					ArtifactID: "node-event:" + h.execution + ":" + map[string]string{
						"full_message": "full-message", "agent_hitl_interrupt": "hitl-interrupt",
					}[kind],
					ImmutableVersion: "sha256:" + hex.EncodeToString(eventDigest[:]),
					MediaType:        outputapp.AgentResultMediaType, Classification: outputapp.AgentResultClassification,
					ByteLength: uint64(len(event)), Digest: eventDigest,
				},
			},
		},
	}
}

func (h *terminalHarness) projectSuccess(projection outputapp.AgentExecutionProjection) (outputapp.ProjectionOutcome, error) {
	h.t.Helper()
	repository, err := NewAgentExecutionResultsRepository(h.pool)
	if err != nil {
		h.t.Fatal(err)
	}
	return repository.ProjectAgentExecution(h.t.Context(), projection)
}

// settle runs the settlement that follows an accepted terminal and checks
// the run's record.
func (h *terminalHarness) settle(proposal executionapp.SettlementProposal, state string) {
	h.t.Helper()
	settlements, err := NewSettlementsRepository(h.pool)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := settlements.PrepareSettlement(h.t.Context(), proposal); err != nil {
		h.t.Fatalf("settle the run: %v", err)
	}
	assertPostgresCount(h.t, h.t.Context(), h.pool, 1, `SELECT count(*) FROM elitea_runtime.execution_jobs
WHERE execution_id = $1 AND state = '`+state+`' AND settled_at IS NOT NULL`, h.execution)
}

func (h *terminalHarness) inbox(want int64) {
	h.t.Helper()
	assertPostgresCount(h.t, h.t.Context(), h.pool, want,
		`SELECT count(*) FROM elitea_runtime.output_inbox WHERE execution_id = $1`, h.execution)
}

func (h *terminalHarness) noAnswer() {
	h.t.Helper()
	assertPostgresCount(h.t, h.t.Context(), h.pool, 0,
		`SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group WHERE uuid = $1::uuid`, h.response)
}

// answerDeletes are the four ways an answer is deleted.
var answerDeletes = map[string]func(*terminalHarness) error{
	"conversation": func(h *terminalHarness) error {
		_, err := h.conversations.Delete(h.t.Context(), projectOneText, h.conversation)
		return err
	},
	"all messages": func(h *terminalHarness) error {
		return h.conversations.DeleteMessages(h.t.Context(), projectOneText, h.conversation)
	},
	"one message": func(h *terminalHarness) error {
		_, err := h.conversations.DeleteMessage(h.t.Context(), projectOneText, h.response, "00000000-0000-0000-0000-000000000007")
		return err
	},
	"retention sweep": func(h *terminalHarness) error {
		var id objectids.ConversationID
		if err := h.pool.QueryRow(h.t.Context(), `SELECT id FROM p_00000000000000000000000000000001.chat_conversations WHERE id = $1::uuid`,
			h.conversation).Scan(&id); err != nil {
			return err
		}
		outcome, _, err := h.conversations.DeleteExpiredConversation(h.t.Context(), h.project, id, time.Now().Add(24*time.Hour))
		if err == nil && outcome != retentionapp.Deleted {
			err = errors.New("the sweep kept the conversation: " + string(outcome))
		}
		return err
	},
}

// Every delete that removes a running answer asks its run to stop, and the
// late terminal frame then ends the run as cancelled.
func TestDeletingARunningAnswerEndsItsRun(t *testing.T) {
	for name, remove := range answerDeletes {
		t.Run(name, func(t *testing.T) {
			h := newTerminalHarness(t)
			if err := remove(h); err != nil {
				t.Fatal(err)
			}
			frame := h.failure()
			if _, err := h.projectFailure(frame); !errors.Is(err, outputapp.ErrOutputCancelled) {
				t.Fatalf("terminal after the delete = %v, want the cancellation", err)
			}
			// The worker replays until it has the answer: nothing is written twice.
			if _, err := h.projectFailure(frame); !errors.Is(err, outputapp.ErrOutputCancelled) {
				t.Fatalf("replayed terminal = %v, want the cancellation", err)
			}
			h.inbox(1)
			assertPostgresCount(t, t.Context(), h.pool, 1, `SELECT count(*) FROM elitea_runtime.output_inbox
WHERE execution_id = $1 AND settlement_outcome = 'CANCELLED' AND projected_at IS NOT NULL`, h.execution)
			h.noAnswer()
		})
	}
}

// A delete stops only the runs of what it deletes, and leaves a settled run's
// record alone.
func TestDeletingAnAnswerLeavesOtherRunsAlone(t *testing.T) {
	h := newTerminalHarness(t)
	desired := func(execution string) (state string) {
		t.Helper()
		if err := h.pool.QueryRow(t.Context(), `SELECT desired_state FROM elitea_runtime.execution_jobs
WHERE execution_id = $1`, execution).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	other := h.newResponse()
	otherRun := h.executions[other]
	h.exec(`UPDATE p_00000000000000000000000000000001.chat_message_group SET created_at = created_at - interval '1 hour'
WHERE id NOT IN (SELECT unnest(ARRAY[id, reply_to_id]) FROM p_00000000000000000000000000000001.chat_message_group WHERE uuid = $1::uuid)`, h.response)
	h.exec(`UPDATE p_00000000000000000000000000000001.chat_message_group AS answer SET task_id = binding.execution_id,
meta = COALESCE(answer.meta, '{}'::jsonb) || jsonb_build_object('execution_generation', binding.client_execution_generation)
FROM elitea_runtime.agent_execution_jobs AS binding WHERE answer.uuid = $1::uuid AND binding.execution_id = $2`, other, otherRun)
	if _, err := h.conversations.DeleteMessage(t.Context(), projectOneText, h.response, "00000000-0000-0000-0000-000000000007"); err != nil {
		t.Fatal(err)
	}
	if got := desired(h.execution); got != "CANCELLED" {
		t.Fatalf("deleted answer's run = %s", got)
	}
	if got := desired(otherRun); got != "RUNNING" {
		t.Fatalf("another answer's run = %s", got)
	}
	h.exec(`UPDATE elitea_runtime.execution_jobs SET state = 'SUCCEEDED', settled_at = clock_timestamp()
WHERE execution_id = $1`, otherRun)
	if _, err := h.conversations.Delete(t.Context(), projectOneText, h.conversation); err != nil {
		t.Fatal(err)
	}
	if got := desired(otherRun); got != "RUNNING" {
		t.Fatalf("settled run = %s", got)
	}
}

// A run that already lost its answer (deleted by a Main before #4124, or by
// the old replica during the rollover) ends on its next terminal frame.
func TestTerminalFailureWithoutAnswerSettlesTheRun(t *testing.T) {
	h := newTerminalHarness(t)
	h.loseAnswer()
	frame := h.failure()
	first, err := h.projectFailure(frame)
	if err != nil || !first.Inserted {
		t.Fatalf("terminal failure without its answer: %+v %v", first, err)
	}
	again, err := h.projectFailure(frame)
	if err != nil || again.Inserted || again.Cursor != first.Cursor {
		t.Fatalf("redelivered terminal: %+v %v", again, err)
	}
	h.inbox(1)
	h.noAnswer()
	h.settle(frame.Frame.Settlement, "FAILED")
}

const hitlPauseMetadata = `{"thread_id":"thread-1","hitl_interrupt":{"type":"hitl","interrupt_id":"i-1","available_actions":["approve","reject"]},` +
	`"hitl_interrupts":[{"type":"hitl","interrupt_id":"i-1","available_actions":["approve","reject"]}]}`

func TestTerminalResultWithoutAnswerSettlesTheRun(t *testing.T) {
	for name, terminal := range map[string]struct {
		state          outputapp.AgentExecutionTerminalState
		kind, metadata string
	}{
		"completed": {outputapp.AgentExecutionTerminalCompleted, "full_message", `{"thread_id":"thread-1"}`},
		"paused": {outputapp.AgentExecutionTerminalPausedHITL, "agent_hitl_interrupt",
			hitlPauseMetadata},
	} {
		t.Run(name, func(t *testing.T) {
			h := newTerminalHarness(t)
			projection := h.success(terminal.state, terminal.kind, terminal.metadata)
			h.loseAnswer()
			first, err := h.projectSuccess(projection)
			if err != nil || !first.Inserted {
				t.Fatalf("terminal without its answer: %+v %v", first, err)
			}
			again, err := h.projectSuccess(projection)
			if err != nil || again.Inserted {
				t.Fatalf("redelivered terminal: %+v %v", again, err)
			}
			h.inbox(1)
			h.noAnswer()
			h.settle(projection.Frame.Settlement, "SUCCEEDED")
		})
	}
}

// An answer that exists but is not this run's is never written. When a newer
// run or generation of the same conversation has taken it, the run ends
// without a message (#3945: its worker would otherwise replay a refused frame
// for ever and the run would stay RUNNING). An answer whose conversation is
// not the run's is a damaged binding, and the frame stays refused.
func TestTerminalForAnAnswerTakenByANewerRunSettlesTheRunAndWritesNothing(t *testing.T) {
	for name, change := range map[string]func(*terminalHarness){
		"answer taken by a newer run": func(h *terminalHarness) { h.bindAnswer("newer-execution", h.generation) },
		"newer generation":            func(h *terminalHarness) { h.bindAnswer(h.execution, "newer-generation") },
	} {
		t.Run("failure/"+name, func(t *testing.T) {
			h := newTerminalHarness(t)
			change(h)
			before := h.answer()
			frame := h.failure()
			first, err := h.projectFailure(frame)
			if err != nil || !first.Inserted {
				t.Fatalf("terminal failure for a superseded run: %+v %v", first, err)
			}
			again, err := h.projectFailure(frame)
			if err != nil || again.Inserted || again.Cursor != first.Cursor {
				t.Fatalf("redelivered terminal: %+v %v", again, err)
			}
			h.inbox(1)
			if after := h.answer(); after != before {
				t.Fatalf("the newer run's answer changed:\n%s\n%s", before, after)
			}
			h.settle(frame.Frame.Settlement, "FAILED")
		})
		t.Run("result/"+name, func(t *testing.T) {
			h := newTerminalHarness(t)
			projection := h.success(outputapp.AgentExecutionTerminalCompleted, "full_message", `{"thread_id":"thread-1"}`)
			change(h)
			before := h.answer()
			first, err := h.projectSuccess(projection)
			if err != nil || !first.Inserted {
				t.Fatalf("terminal result for a superseded run: %+v %v", first, err)
			}
			again, err := h.projectSuccess(projection)
			if err != nil || again.Inserted {
				t.Fatalf("redelivered terminal: %+v %v", again, err)
			}
			h.inbox(1)
			if after := h.answer(); after != before {
				t.Fatalf("the newer run's answer changed:\n%s\n%s", before, after)
			}
			h.settle(projection.Frame.Settlement, "SUCCEEDED")
		})
	}
}

// A run that is already terminal is not touched by a late superseded frame:
// the fence refuses it before the answer is looked at.
func TestTerminalForASupersededRunThatAlreadySettledIsRefused(t *testing.T) {
	h := newTerminalHarness(t)
	h.bindAnswer("newer-execution", h.generation)
	frame := h.failure()
	if _, err := h.projectFailure(frame); err != nil {
		t.Fatal(err)
	}
	h.settle(frame.Frame.Settlement, "FAILED")
	late := h.failureAt(3)
	if _, err := h.projectFailure(late); err == nil {
		t.Fatal("a frame after the run settled was accepted")
	}
	assertPostgresCount(t, t.Context(), h.pool, 1, `SELECT count(*) FROM elitea_runtime.execution_jobs
WHERE execution_id = $1 AND state = 'FAILED' AND settled_at IS NOT NULL`, h.execution)
}

func TestTerminalForAnAnswerOfAnotherConversationIsRefused(t *testing.T) {
	h := newTerminalHarness(t)
	h.exec(`UPDATE elitea_runtime.agent_execution_jobs SET client_stream_id = 'another' WHERE execution_id = $1`, h.execution)
	before := h.answer()
	if _, err := h.projectFailure(h.failure()); err == nil ||
		err.Error() != "current agent terminal response message group is unavailable" {
		t.Fatalf("failure for another conversation's answer = %v", err)
	}
	h.inbox(0)
	if after := h.answer(); after != before {
		t.Fatalf("the answer changed:\n%s\n%s", before, after)
	}
}

func (h *terminalHarness) answer() (snapshot string) {
	h.t.Helper()
	if err := h.pool.QueryRow(h.t.Context(), h.sql(`SELECT meta::text || is_streaming::text || task_id
FROM p_00000000000000000000000000000001.chat_message_group WHERE uuid = $1::uuid`), h.response).Scan(&snapshot); err != nil {
		h.t.Fatal(err)
	}
	return snapshot
}

// The claim fence still decides first: a superseded attempt cannot end a run
// because its answer is gone.
func TestTerminalWithoutAnswerFromASupersededClaimIsRefused(t *testing.T) {
	h := newTerminalHarness(t)
	h.loseAnswer()
	h.exec(`UPDATE elitea_runtime.execution_claims SET released_at = clock_timestamp(), release_reason = 'LEASE_EXPIRED'
WHERE execution_id = $1`, h.execution)
	if _, err := h.projectFailure(h.failure()); !errors.Is(err, runtimedomain.ErrStaleFence) {
		t.Fatalf("superseded terminal = %v, want the stale fence", err)
	}
	h.inbox(0)
}

// With its answer in place, an interrupted run ends visibly with its own
// reason, once.
func TestTerminalFailureShowsOnItsAnswerOnce(t *testing.T) {
	h := newTerminalHarness(t)
	frame := h.failure()
	if _, err := h.projectFailure(frame); err != nil {
		t.Fatal(err)
	}
	shown := h.answer()
	if replay, err := h.projectFailure(frame); err != nil || replay.Inserted {
		t.Fatalf("redelivered terminal: %+v %v", replay, err)
	}
	if after := h.answer(); after != shown {
		t.Fatalf("the replay wrote the answer again:\n%s\n%s", shown, after)
	}
	assertPostgresCount(t, t.Context(), h.pool, 1, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group
WHERE task_id = $1 AND NOT is_streaming AND meta @> '{"is_error": true, "error": "The runtime operation failed.", "error_code": "INTERNAL"}'`,
		h.execution)
	h.settle(frame.Frame.Settlement, "FAILED")
}

// A sweep that keeps the conversation keeps its run too.
func TestARetentionSweepThatKeepsTheConversationKeepsItsRun(t *testing.T) {
	h := newTerminalHarness(t)
	var id objectids.ConversationID
	if err := h.pool.QueryRow(t.Context(), `SELECT id FROM p_00000000000000000000000000000001.chat_conversations WHERE id = $1::uuid`,
		h.conversation).Scan(&id); err != nil {
		t.Fatal(err)
	}
	outcome, _, err := h.conversations.DeleteExpiredConversation(t.Context(), h.project, id, time.Now().Add(-24*time.Hour))
	if err != nil || outcome != retentionapp.Active {
		t.Fatalf("sweep of an active conversation = %q %v", outcome, err)
	}
	assertPostgresCount(t, t.Context(), h.pool, 1, `SELECT count(*) FROM elitea_runtime.execution_jobs
WHERE execution_id = $1 AND desired_state = 'RUNNING'`, h.execution)
}

// overlap runs first until its write of the table reaches a trigger that
// waits for an advisory lock the test holds, starts second and waits until it
// is blocked, then releases first. Both must finish. The wait conditions make
// the overlap certain; nothing depends on timing.
func (h *terminalHarness) overlap(table string, first, second func() error) {
	h.t.Helper()
	if firstErr, secondErr := h.overlapResults(table, first, second); firstErr != nil || secondErr != nil {
		h.t.Fatalf("first = %v, second = %v", firstErr, secondErr)
	}
}

// overlapResults is overlap for writers of which one may be refused.
func (h *terminalHarness) overlapResults(table string, first, second func() error) (error, error) {
	h.t.Helper()
	const gate = "4124"
	h.openSyncThrottle()
	h.exec(`CREATE FUNCTION p_00000000000000000000000000000001.test_gate() RETURNS trigger LANGUAGE plpgsql AS
$$BEGIN PERFORM pg_advisory_xact_lock_shared(` + gate + `); RETURN NEW; END$$`)
	h.exec(`CREATE TRIGGER a_test_gate BEFORE UPDATE ON ` + table + ` FOR EACH ROW EXECUTE FUNCTION p_00000000000000000000000000000001.test_gate()`)
	holder, err := h.pool.Begin(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	// The lock ends with the transaction, on a failure too.
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(h.t.Context(), `SELECT pg_advisory_xact_lock(`+gate+`)`); err != nil {
		h.t.Fatal(err)
	}
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() { firstDone <- first() }()
	h.waitUntilBlocked("the first writer at the gate", `wait_event = 'advisory'`, firstDone)
	go func() { secondDone <- second() }()
	h.waitUntilBlocked("the second writer behind the first", `wait_event <> 'advisory'`, secondDone)
	if err := holder.Rollback(h.t.Context()); err != nil {
		h.t.Fatal(err)
	}
	return <-firstDone, <-secondDone
}

// A delete and a terminal frame that overlap both finish: they take the job,
// the answer and the conversation in one order.
func TestADeleteAndATerminalFrameThatOverlapBothFinish(t *testing.T) {
	frames := map[string]func(*terminalHarness) func() error{
		"error": func(h *terminalHarness) func() error {
			frame := h.failure()
			return func() error { _, err := h.projectFailure(frame); return err }
		},
		"result": func(h *terminalHarness) func() error {
			frame := h.success(outputapp.AgentExecutionTerminalCompleted, "full_message", `{"thread_id":"thread-1"}`)
			return func() error { _, err := h.projectSuccess(frame); return err }
		},
		"paused": func(h *terminalHarness) func() error {
			frame := h.success(outputapp.AgentExecutionTerminalPausedHITL, "agent_hitl_interrupt", hitlPauseMetadata)
			return func() error { _, err := h.projectSuccess(frame); return err }
		},
	}
	for deleteName, remove := range answerDeletes {
		for frameName, prepare := range frames {
			t.Run(deleteName+"/"+frameName, func(t *testing.T) {
				h := newTerminalHarness(t)
				h.overlap("p_00000000000000000000000000000001.chat_message_group", prepare(h), func() error { return remove(h) })
				h.inbox(1)
				h.noAnswer()
			})
		}
	}
}

// A decision on a card of a live run holds the answer and then references the
// job; a delete that overlaps it holds the job and waits for the answer.
func TestADeleteAndADecisionThatOverlapBothFinish(t *testing.T) {
	for name, remove := range answerDeletes {
		t.Run(name, func(t *testing.T) {
			h := newTerminalHarness(t)
			key := h.raise(h.response, "fanout-interrupt-card-v1.json")
			h.overlap("elitea_runtime.execution_interrupts", func() error {
				_, err := h.decide(interruptOwner, h.response, key, "overlap", "approve", "")
				return err
			}, func() error { return remove(h) })
			h.noAnswer()
			if got := h.cardState(h.response, key); got != "CANCELLED" {
				t.Fatalf("the deleted answer's card = %s", got)
			}
		})
	}
}

// The timeout of an unattended wait stops a live run after it locks the
// answer, so it takes the job first too.
func TestADeleteAndAnApprovalTimeoutThatOverlapBothFinish(t *testing.T) {
	h := newTerminalHarness(t)
	h.makeUnattended(h.response, "webhook")
	h.setRunPolicy("notify_and_wait")
	h.raiseLedgered(h.response)
	h.exec(`UPDATE elitea_runtime.unattended_approval_actions SET expires_at = clock_timestamp() - interval '1 second'
WHERE execution_id = $1`, h.execution)
	store, err := NewUnattendedApprovalsRepository(h.pool)
	if err != nil {
		t.Fatal(err)
	}
	h.overlap("elitea_runtime.unattended_approval_actions", func() error {
		_, err := store.ExpireUnattendedWaits(t.Context(), 16)
		return err
	}, func() error { return answerDeletes["conversation"](h) })
	h.noAnswer()
}

// A paused run is settled, so only the delete can end what its answer still
// waits for: the open cards with their park, and the root approval pause.
func TestDeletingAPausedAnswerEndsItsWaits(t *testing.T) {
	for name, remove := range answerDeletes {
		t.Run(name, func(t *testing.T) {
			h := newTerminalHarness(t)
			key := h.raise(h.response, "fanout-interrupt-card-v1.json")
			h.pauseRootResponse(h.response)
			if _, err := h.park(h.response, 0); err != nil {
				t.Fatal(err)
			}
			h.settleJob(h.response, "SUCCEEDED")
			if err := remove(h); err != nil {
				t.Fatal(err)
			}
			h.noAnswer()
			if got := h.cardState(h.response, key); got != "CANCELLED" {
				t.Fatalf("card = %s", got)
			}
			assertPostgresCount(t, t.Context(), h.pool, 0, `SELECT count(*) FROM elitea_runtime.execution_interrupt_responses
WHERE root_response_id = $1::uuid AND parked_execution_id IS NOT NULL`, h.response)
			assertPostgresCount(t, t.Context(), h.pool, 0, `SELECT count(*) FROM elitea_runtime.approval_ledger AS pause
WHERE pause.response_message_id = $1 AND pause.phase = 'pause' AND NOT EXISTS (
  SELECT 1 FROM elitea_runtime.approval_ledger AS decided WHERE decided.execution_id = pause.execution_id
    AND decided.interrupt_id = pause.interrupt_id AND decided.phase = 'decision')`, h.response)
		})
	}
}

// openSyncThrottle ages the sync stamps, so the answer's next write updates
// the conversation row (tenant 0144 skips it within one second).
func (h *terminalHarness) openSyncThrottle() {
	h.t.Helper()
	tx, err := h.pool.Begin(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, statement := range []string{
		`SET LOCAL session_replication_role = replica`,
		`UPDATE p_00000000000000000000000000000001.chat_conversations SET sync_at = sync_at - interval '1 hour'`,
		`UPDATE p_00000000000000000000000000000001.chat_message_group SET sync_at = sync_at - interval '1 hour'`,
	} {
		if _, err := tx.Exec(h.t.Context(), h.sql(statement)); err != nil {
			h.t.Fatal(err)
		}
	}
	if err := tx.Commit(h.t.Context()); err != nil {
		h.t.Fatal(err)
	}
}

// waitUntilBlocked returns once a session of this database waits for a
// matching lock. It fails when the operation ends without waiting.
func (h *terminalHarness) waitUntilBlocked(what, match string, ended chan error) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(h.t.Context(), 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		if err := h.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
WHERE datname = current_database() AND wait_event_type = 'Lock' AND `+match+`)`).Scan(&waiting); err != nil {
			h.t.Fatalf("%s: %v", what, err)
		}
		if waiting {
			return
		}
		select {
		case err := <-ended:
			h.t.Fatalf("%s: it ended without waiting: %v", what, err)
		case <-ticker.C:
		}
	}
}
