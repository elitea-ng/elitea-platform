package repos

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
)

// #4419: a run whose terminal output the worker abandons must reach a
// terminal state without a person. These tests run a real run against a real
// database: Main refuses its terminal output for good, the worker goes away,
// and the sweep of Main settles it. Every state in which a run is legitimately
// idle is checked next to it, and each of those cases flips its one guard to
// show that the guard, and nothing else, is what keeps the run.

const abandonedHour = "2 hours"

// age moves every time of the run back, so that its claims ended long ago and
// nothing has happened since.
func (h *terminalHarness) ageRun(interval string) {
	h.t.Helper()
	h.exec(`UPDATE elitea_runtime.execution_claims
SET claimed_at = claimed_at - $2::interval, lease_expires_at = lease_expires_at - $2::interval,
    released_at = released_at - $2::interval WHERE execution_id = $1`, h.execution, interval)
	h.exec(`UPDATE elitea_runtime.execution_jobs SET admitted_at = admitted_at - $2::interval WHERE execution_id = $1`,
		h.execution, interval)
	h.exec(`UPDATE elitea_runtime.execution_replay_state SET updated_at = updated_at - $2::interval WHERE execution_id = $1`,
		h.execution, interval)
}

// sweep is one pass of the sweep, as Main runs it.
func (h *terminalHarness) sweepAbandoned() []SettledAbandonedRun {
	h.t.Helper()
	h.ensurePlatformConfig()
	repository, err := NewAbandonedRunsRepository(h.pool)
	if err != nil {
		h.t.Fatal(err)
	}
	runs, err := repository.SettleAbandonedRuns(h.t.Context(), AbandonedRunGrace, 64)
	if err != nil {
		h.t.Fatalf("sweep: %v", err)
	}
	return runs
}

// record is everything the sweep may write about the run, as text, so that
// two states can be compared whole.
func (h *terminalHarness) runRecord() string {
	h.t.Helper()
	var job, claims, answer, replay, settlements string
	if err := h.pool.QueryRow(h.t.Context(), h.sql(`
SELECT (SELECT state || '/' || desired_state || '/' || COALESCE(settled_at::text, '') FROM elitea_runtime.execution_jobs WHERE execution_id = $1),
       COALESCE((SELECT string_agg(claim_id || ':' || COALESCE(released_at::text, '') || ':' || COALESCE(release_reason, ''), ',' ORDER BY claim_id)
                 FROM elitea_runtime.execution_claims WHERE execution_id = $1), ''),
       COALESCE((SELECT is_streaming::text || meta::text FROM p_00000000000000000000000000000001.chat_message_group WHERE id = $2::uuid), 'gone'),
       (SELECT count(*)::text FROM elitea_runtime.execution_replay_events WHERE execution_id = $1),
       (SELECT count(*)::text FROM elitea_runtime.execution_settlements WHERE execution_id = $1)`),
		h.execution, h.response).Scan(&job, &claims, &answer, &replay, &settlements); err != nil {
		h.t.Fatal(err)
	}
	return strings.Join([]string{job, claims, answer, replay, settlements}, "|")
}

// answerState reads the run's answer.
func (h *terminalHarness) answerState() (streaming bool, isError bool, code, text string) {
	h.t.Helper()
	if err := h.pool.QueryRow(h.t.Context(), h.sql(`
SELECT is_streaming, COALESCE((meta->>'is_error')::boolean, false), COALESCE(meta->>'error_code', ''), COALESCE(meta->>'error', '')
FROM p_00000000000000000000000000000001.chat_message_group WHERE id = $1::uuid`), h.response).Scan(&streaming, &isError, &code, &text); err != nil {
		h.t.Fatal(err)
	}
	return streaming, isError, code, text
}

// slotsTaken is the number of runs the running-execution limit counts.
func (h *terminalHarness) slotsTaken() int64 {
	h.t.Helper()
	tx, err := h.pool.Begin(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(h.t.Context()) }()
	taken, err := countActiveExecutionsUpTo(h.t.Context(), pgxExecutor{queryer: tx}, executiondomain.AgentApplicationCapability, 100)
	if err != nil {
		h.t.Fatal(err)
	}
	return taken
}

func (h *terminalHarness) jobState() string {
	h.t.Helper()
	var state string
	if err := h.pool.QueryRow(h.t.Context(), `SELECT state FROM elitea_runtime.execution_jobs WHERE execution_id = $1`,
		h.execution).Scan(&state); err != nil {
		h.t.Fatal(err)
	}
	return state
}

// refusals are permanent refusals of a terminal output whose cause nothing in
// Main knows: each leaves the run open for ever, and the worker abandons it.
var abandonedRefusals = map[string]func(*terminalHarness) func() error{
	// The frame carries a fence that no claim of the run ever held.
	"the frame names a fence the run never held": func(h *terminalHarness) func() error {
		frame := h.failure()
		frame.Frame.Fence.Token[0] ^= 0xff
		return func() error { _, err := h.projectFailure(frame); return err }
	},
	// The frame does not match the node event it names.
	"the frame does not match its event": func(h *terminalHarness) func() error {
		frame := h.success(outputapp.AgentExecutionTerminalCompleted, "full_message", `{"thread_id":"thread-1"}`)
		frame.Frame.Result.ResultArtifact.ByteLength++
		return func() error { _, err := h.projectSuccess(frame); return err }
	},
}

func TestAbandonedRunAfterAPermanentRefusalEndsInExactlyOneTerminalState(t *testing.T) {
	for name, refuse := range abandonedRefusals {
		t.Run(name, func(t *testing.T) {
			h := newTerminalHarness(t)
			// Main refuses the terminal output, every time.
			deliver := refuse(h)
			for attempt := range 3 {
				if err := deliver(); err == nil {
					t.Fatalf("attempt %d: the terminal output was accepted; the case does not refuse it", attempt)
				}
			}
			if got := h.jobState(); got != "RUNNING" {
				t.Fatalf("after the refusals the run is %s, want RUNNING (the problem of #4419)", got)
			}
			if h.slotsTaken() != 1 {
				t.Fatal("the open run does not take a slot of the running-execution limit")
			}

			// The worker abandons the command and goes away: its claim ends.
			h.ageRun(abandonedHour)
			settled := h.sweepAbandoned()
			if len(settled) != 1 || settled[0].ExecutionID != h.execution || settled[0].Outcome != executionapp.SettlementFailed ||
				settled[0].Cause != AbandonedNoTerminal {
				t.Fatalf("settled = %+v, want the run, failed, no terminal", settled)
			}

			// One terminal state, with its record.
			if got := h.jobState(); got != "FAILED" {
				t.Fatalf("run = %s, want FAILED", got)
			}
			assertPostgresCount(t, t.Context(), h.pool, 1, `SELECT count(*) FROM elitea_runtime.execution_jobs
WHERE execution_id = $1 AND state = 'FAILED' AND settled_at IS NOT NULL`, h.execution)
			assertPostgresCount(t, t.Context(), h.pool, 1,
				`SELECT count(*) FROM elitea_runtime.execution_settlements WHERE execution_id = $1 AND disposition = 'FAILED'`, h.execution)
			assertPostgresCount(t, t.Context(), h.pool, 0,
				`SELECT count(*) FROM elitea_runtime.execution_claims WHERE execution_id = $1 AND released_at IS NULL`, h.execution)
			assertPostgresCount(t, t.Context(), h.pool, 1, `SELECT count(*) FROM elitea_runtime.execution_replay_events
WHERE execution_id = $1 AND event_type = 'execution.failed' AND convert_from(event_bytes, 'UTF8')::jsonb ->> 'code' = $2`,
				h.execution, string(faults.RunAbandoned))
			// The slot is free.
			if h.slotsTaken() != 0 {
				t.Fatal("the settled run still takes a slot of the running-execution limit")
			}
			// One clear reason in the chat, and the answer no longer streams.
			streaming, isError, code, text := h.answerState()
			if streaming || !isError || code != string(faults.RunAbandoned) || text != faults.RunAbandoned.Sentence() {
				t.Fatalf("answer = streaming %v error %v code %q text %q", streaming, isError, code, text)
			}

			// A second pass, and the worker's late frame, change nothing.
			before := h.runRecord()
			if again := h.sweepAbandoned(); len(again) != 0 {
				t.Fatalf("a second pass settled %+v", again)
			}
			if _, err := h.projectFailure(h.failure()); err == nil {
				t.Fatal("a late terminal frame of the abandoned run was accepted")
			}
			if after := h.runRecord(); after != before {
				t.Fatalf("a repeated pass or a late frame changed the record:\nbefore %s\nafter  %s", before, after)
			}
		})
	}
}

// A run whose terminal output reached the chat and whose settlement is
// missing settles as that output said, and its answer is left as it shows.
func TestAbandonedRunWithAProjectedTerminalKeepsItsAnswer(t *testing.T) {
	h := newTerminalHarness(t)
	frame := h.success(outputapp.AgentExecutionTerminalCompleted, "full_message", `{"thread_id":"thread-1"}`)
	if _, err := h.projectSuccess(frame); err != nil {
		t.Fatal(err)
	}
	streaming, _, _, _ := h.answerState()
	if streaming {
		t.Fatal("the projected answer still streams")
	}
	answer := h.runRecord()
	h.ageRun(abandonedHour)
	settled := h.sweepAbandoned()
	if len(settled) != 1 || settled[0].Outcome != executionapp.SettlementSucceeded || settled[0].Cause != AbandonedTerminalProjected {
		t.Fatalf("settled = %+v, want succeeded from the projected terminal", settled)
	}
	if got := h.jobState(); got != "SUCCEEDED" {
		t.Fatalf("run = %s, want SUCCEEDED", got)
	}
	// The worker's own settlement proposal is the record, and nothing was
	// written to the chat or the replay log.
	assertPostgresCount(t, t.Context(), h.pool, 1, `SELECT count(*) FROM elitea_runtime.execution_settlements
WHERE execution_id = $1 AND proposal_id = $2`, h.execution, frame.Frame.Settlement.ProposalID)
	assertPostgresCount(t, t.Context(), h.pool, 0,
		`SELECT count(*) FROM elitea_runtime.execution_replay_events WHERE execution_id = $1 AND event_id LIKE 'abandoned:%'`, h.execution)
	_, isError, _, _ := h.answerState()
	if isError {
		t.Fatal("a completed answer was marked as an error")
	}
	if h.slotsTaken() != 0 {
		t.Fatal("the slot is still taken")
	}
	_ = answer
}

// A run already asked to stop settles as cancelled. A stop with a reason of
// its own shows that reason, as the worker's cancellation would.
func TestAbandonedRunAskedToStopSettlesAsCancelled(t *testing.T) {
	t.Run("a person's stop", func(t *testing.T) {
		h := newTerminalHarness(t)
		h.exec(`UPDATE elitea_runtime.execution_jobs SET desired_state = 'CANCELLED' WHERE execution_id = $1`, h.execution)
		h.ageRun(abandonedHour)
		settled := h.sweepAbandoned()
		if len(settled) != 1 || settled[0].Outcome != executionapp.SettlementCancelled || settled[0].Cause != AbandonedCancelled {
			t.Fatalf("settled = %+v", settled)
		}
		if got := h.jobState(); got != "CANCELLED" {
			t.Fatalf("run = %s", got)
		}
		streaming, isError, _, _ := h.answerState()
		if streaming || isError {
			t.Fatalf("a stopped answer: streaming %v error %v, want a quiet stop", streaming, isError)
		}
		if h.slotsTaken() != 0 {
			t.Fatal("the slot is still taken")
		}
	})
	t.Run("a stop at a run cap", func(t *testing.T) {
		h := newTerminalHarness(t)
		h.exec(`UPDATE elitea_runtime.execution_jobs SET desired_state = 'CANCELLED', cancel_reason = 'cap_reached',
cancel_cap = 'max_wall_seconds' WHERE execution_id = $1`, h.execution)
		h.ageRun(abandonedHour)
		if settled := h.sweepAbandoned(); len(settled) != 1 || settled[0].Outcome != executionapp.SettlementCancelled {
			t.Fatalf("settled = %+v", settled)
		}
		streaming, isError, code, _ := h.answerState()
		if streaming || !isError || code != CapReachedCode {
			t.Fatalf("answer = streaming %v error %v code %q, want the cap's reason", streaming, isError, code)
		}
	})
}

// Several Main replicas sweep at once: every run is settled once.
func TestAbandonedRunsAreSettledOnceAcrossReplicas(t *testing.T) {
	h := newTerminalHarness(t)
	const runs = 6
	executions := []string{h.execution}
	for range runs - 1 {
		response := h.newResponse()
		execution := h.executions[response]
		generation := fmt.Sprintf("11111111-2222-4333-8444-%012d", len(executions))
		h.exec(`UPDATE elitea_runtime.agent_execution_jobs SET client_stream_id = $2, client_execution_generation = $3
WHERE execution_id = $1`, execution, h.conversation, generation)
		h.exec(tq(`UPDATE p_00000000000000000000000000000001.chat_message_group SET task_id = $2, meta = COALESCE(meta, '{}'::jsonb) ||
jsonb_build_object('execution_generation', $3::text) WHERE id = $1::uuid`), response, execution, generation)
		h.bindLiveClaim(response)
		executions = append(executions, execution)
	}
	h.exec(`UPDATE elitea_runtime.execution_claims SET claimed_at = claimed_at - interval '2 hours',
lease_expires_at = lease_expires_at - interval '2 hours'`)
	h.exec(`UPDATE elitea_runtime.execution_jobs SET admitted_at = admitted_at - interval '2 hours'`)

	h.ensurePlatformConfig()
	repository, err := NewAbandonedRunsRepository(h.pool)
	if err != nil {
		t.Fatal(err)
	}
	var (
		wait  sync.WaitGroup
		mutex sync.Mutex
		seen  = map[string]int{}
	)
	for range 4 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			settled, err := repository.SettleAbandonedRuns(t.Context(), AbandonedRunGrace, 2)
			if err != nil {
				t.Errorf("sweep: %v", err)
			}
			mutex.Lock()
			defer mutex.Unlock()
			for _, run := range settled {
				seen[run.ExecutionID]++
			}
		}()
	}
	wait.Wait()
	// Batches of two over four replicas may leave runs for the next pass.
	for pass := 0; len(seen) < runs && pass < 10; pass++ {
		for _, run := range h.sweepAbandoned() {
			seen[run.ExecutionID]++
		}
	}
	if len(seen) != runs {
		t.Fatalf("settled %d runs, want %d: %v", len(seen), runs, seen)
	}
	for execution, times := range seen {
		if times != 1 {
			t.Errorf("run %s settled %d times", execution, times)
		}
	}
	assertPostgresCount(t, t.Context(), h.pool, runs, `SELECT count(*) FROM elitea_runtime.execution_settlements`)
	assertPostgresCount(t, t.Context(), h.pool, runs, `SELECT count(*) FROM elitea_runtime.execution_jobs WHERE state = 'FAILED'`)
	assertPostgresCount(t, t.Context(), h.pool, runs, `SELECT count(*) FROM elitea_runtime.execution_replay_events WHERE event_type = 'execution.failed'`)
}

// A run that Main settled answers a late redelivery of its command with the
// receipt, so the worker retires the command instead of running it again.
func TestAbandonedRunAnswersALateRedeliveryWithItsSettlement(t *testing.T) {
	h := newTerminalHarness(t)
	h.ageRun(abandonedHour)
	if settled := h.sweepAbandoned(); len(settled) != 1 {
		t.Fatalf("settled = %+v", settled)
	}
	claims, err := NewClaimsRepository(h.pool)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("envelope-" + h.execution))
	decision, err := claims.ClaimValidation(t.Context(), executionapp.ClaimRequest{
		CommandID: h.fence.CommandID, OutboxID: "outbox-" + h.execution, ExecutionID: h.execution, Generation: 1,
		CapabilityID: executiondomain.AgentApplicationCapability, SignedEnvelopeDigest: runtimedomain.Digest(digest),
		WorkloadIdentity: h.fence.WorkloadIdentity, WorkloadSessionID: h.fence.WorkloadSessionID, ProducerID: h.fence.ProducerID,
	}, executionapp.MaxClaimLeaseTTLMillis)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Disposition != executionapp.ClaimRecoverSettlement || decision.SettlementRecovery == nil ||
		decision.SettlementRecovery.Receipt == nil || decision.SettlementRecovery.Receipt.Outcome != executionapp.SettlementFailed {
		t.Fatalf("redelivery = %+v, want the failed settlement's receipt", decision)
	}
	if got := h.jobState(); got != "FAILED" {
		t.Fatalf("the redelivery changed the run to %s", got)
	}
}

// abandonedKeeps are the states in which a run has no live claim and is still
// not abandoned. Each holds the run, and its release lets the sweep settle it.
var abandonedKeeps = []struct {
	name    string
	hold    func(*terminalHarness)
	release func(*terminalHarness)
}{
	{
		name: "still working: the worker keeps its claim",
		hold: func(h *terminalHarness) {
			h.exec(`UPDATE elitea_runtime.execution_jobs SET admitted_at = admitted_at - interval '5 hours' WHERE execution_id = $1`, h.execution)
		},
		release: func(h *terminalHarness) { h.ageRun(abandonedHour) },
	},
	{
		name: "a worker restarting: the claim ended minutes ago",
		hold: func(h *terminalHarness) {
			h.exec(`UPDATE elitea_runtime.execution_claims SET claimed_at = clock_timestamp() - interval '20 minutes',
lease_expires_at = clock_timestamp() - interval '5 minutes' WHERE execution_id = $1`, h.execution)
			h.exec(`UPDATE elitea_runtime.execution_jobs SET admitted_at = admitted_at - interval '5 hours' WHERE execution_id = $1`, h.execution)
		},
		release: func(h *terminalHarness) { h.ageRun(abandonedHour) },
	},
	{
		name: "a worker handing the command back: the claim was released minutes ago",
		hold: func(h *terminalHarness) {
			h.exec(`UPDATE elitea_runtime.execution_claims SET claimed_at = clock_timestamp() - interval '20 minutes',
released_at = clock_timestamp() - interval '10 minutes', release_reason = 'WORKER_RELEASED' WHERE execution_id = $1`, h.execution)
			h.exec(`UPDATE elitea_runtime.execution_jobs SET admitted_at = admitted_at - interval '5 hours' WHERE execution_id = $1`, h.execution)
		},
		release: func(h *terminalHarness) { h.ageRun(abandonedHour) },
	},
	{
		name: "waiting for a person's decision on a step that may have started",
		hold: func(h *terminalHarness) {
			h.ageRun(abandonedHour)
			h.exec(`UPDATE elitea_runtime.execution_jobs SET desired_state = 'SUSPENDED', invocation_state = 'MAY_HAVE_STARTED'
WHERE execution_id = $1`, h.execution)
			h.addVisit("SUSPENDED")
		},
		release: func(h *terminalHarness) {
			h.exec(`UPDATE elitea_runtime.execution_jobs SET desired_state = 'RUNNING' WHERE execution_id = $1`, h.execution)
			h.exec(`UPDATE elitea_runtime.node_recovery_visits SET status = 'RESUMED' WHERE execution_id = $1`, h.execution)
		},
	},
	{
		name: "a person authorised the retry and the run waits for a worker",
		hold: func(h *terminalHarness) {
			h.ageRun(abandonedHour)
			h.addVisit("AUTHORIZED")
		},
		release: func(h *terminalHarness) {
			h.exec(`UPDATE elitea_runtime.node_recovery_visits SET status = 'RESUMED' WHERE execution_id = $1`, h.execution)
		},
	},
	{
		name: "draining: a worker is handing the run over",
		hold: func(h *terminalHarness) {
			h.ageRun(abandonedHour)
			h.exec(`UPDATE elitea_runtime.execution_jobs SET desired_state = 'DRAINING' WHERE execution_id = $1`, h.execution)
		},
		release: func(h *terminalHarness) {
			h.exec(`UPDATE elitea_runtime.execution_jobs SET desired_state = 'RUNNING' WHERE execution_id = $1`, h.execution)
		},
	},
	{
		name: "paused by maintenance",
		hold: func(h *terminalHarness) {
			h.ageRun(abandonedHour)
			h.setMaintenance(true, "now()")
		},
		release: func(h *terminalHarness) { h.setMaintenance(false, "now() - interval '2 hours'") },
	},
	{
		name: "a maintenance window that ended minutes ago",
		hold: func(h *terminalHarness) {
			h.ageRun(abandonedHour)
			h.setMaintenance(false, "now() - interval '10 minutes'")
		},
		release: func(h *terminalHarness) { h.setMaintenance(false, "now() - interval '2 hours'") },
	},
	{
		name: "waiting for an approval: the paused turn settled",
		hold: func(h *terminalHarness) {
			frame := h.success(outputapp.AgentExecutionTerminalPausedHITL, "agent_hitl_interrupt", hitlPauseMetadata)
			if _, err := h.projectSuccess(frame); err != nil {
				h.t.Fatal(err)
			}
			h.settle(frame.Frame.Settlement, "SUCCEEDED")
			h.ageRun(abandonedHour)
		},
		// A pause that settled never reaches the sweep. If its job were open
		// the sweep would settle it as the paused turn said, and leave the answer.
		release: func(h *terminalHarness) {
			h.exec(`UPDATE elitea_runtime.execution_jobs SET state = 'RUNNING', settled_at = NULL WHERE execution_id = $1`, h.execution)
			h.exec(`DELETE FROM elitea_runtime.execution_settlements WHERE execution_id = $1`, h.execution)
		},
	},
	{
		name: "parked on an external condition: the parked turn settled",
		hold: func(h *terminalHarness) {
			h.parkClaimed(h.response)
			h.exec(`UPDATE elitea_runtime.execution_jobs SET state = 'SUCCEEDED', settled_at = clock_timestamp() WHERE execution_id = $1`, h.execution)
			h.ageRun(abandonedHour)
		},
		release: func(h *terminalHarness) {
			h.exec(`UPDATE elitea_runtime.execution_jobs SET state = 'RUNNING', settled_at = NULL WHERE execution_id = $1`, h.execution)
		},
	},
	{
		name: "handed off to a laptop: the cloud turn keeps its claim and the thread has a local turn",
		hold: func(h *terminalHarness) {
			h.exec(`UPDATE elitea_runtime.execution_jobs SET admitted_at = admitted_at - interval '5 hours' WHERE execution_id = $1`, h.execution)
			h.exec(`INSERT INTO elitea_runtime.workspace_handoffs (project_id, conversation_uuid, handoff_id, state, epoch, owner_user_id,
    running_execution_id, has_upstream)
VALUES ('00000000-0000-0000-0000-000000000001', $1::uuid, gen_random_uuid(), 'CLOUD_RUNNING', 1, '00000000-0000-0000-0000-000000000007', $2, false)`, h.conversation, h.execution)
			h.exec(`INSERT INTO elitea_runtime.local_turn_executions (execution_id, project_id, actor_id, token_id, native_client_id,
    conversation_uuid, question_id, response_message_id, target_participant_id, memories_used, expires_at)
VALUES ('bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000007', '00000000-0000-0000-0000-000000000091', 'ai.elitea.desktop', $1::uuid, gen_random_uuid(),
        gen_random_uuid(), '00000000-0000-0000-0000-000000000001', 0, clock_timestamp() + interval '1 hour')`, h.conversation)
		},
		release: func(h *terminalHarness) { h.ageRun(abandonedHour) },
	},
	{
		name: "a run that never started: no claim yet",
		hold: func(h *terminalHarness) {
			h.ageRun(abandonedHour)
			h.exec(`UPDATE elitea_runtime.execution_jobs SET state = 'PENDING' WHERE execution_id = $1`, h.execution)
		},
		release: func(h *terminalHarness) {
			h.exec(`UPDATE elitea_runtime.execution_jobs SET state = 'RUNNING' WHERE execution_id = $1`, h.execution)
		},
	},
	{
		name: "a settlement whose outcome is unknown",
		hold: func(h *terminalHarness) {
			h.ageRun(abandonedHour)
			h.exec(`UPDATE elitea_runtime.execution_jobs SET state = 'SETTLING' WHERE execution_id = $1`, h.execution)
		},
		release: func(h *terminalHarness) {
			h.exec(`UPDATE elitea_runtime.execution_jobs SET state = 'RUNNING' WHERE execution_id = $1`, h.execution)
		},
	},
}

// Every state of a terminal job is left alone, whatever its claims show.
func init() {
	for _, terminal := range []string{"SUCCEEDED", "FAILED", "CANCELLED", "QUARANTINED"} {
		abandonedKeeps = append(abandonedKeeps, struct {
			name    string
			hold    func(*terminalHarness)
			release func(*terminalHarness)
		}{
			name: "already terminal: " + terminal,
			hold: func(h *terminalHarness) {
				h.ageRun(abandonedHour)
				h.exec(`UPDATE elitea_runtime.execution_jobs SET state = $2, settled_at = clock_timestamp() WHERE execution_id = $1`,
					h.execution, terminal)
			},
			release: func(h *terminalHarness) {
				h.exec(`UPDATE elitea_runtime.execution_jobs SET state = 'RUNNING', settled_at = NULL WHERE execution_id = $1`, h.execution)
			},
		})
	}
}

// visit records a node recovery visit of the run in a status.
func (h *terminalHarness) addVisit(status string) {
	h.t.Helper()
	h.exec(`INSERT INTO elitea_runtime.node_recovery_visits (execution_id, generation, activation_id, journal_revision, node_id,
    graph_thread, step, attempt, receipt_json, receipt_digest, source_event_id, source_claim_id, status)
VALUES ($1, 1, repeat('a', 64), 1, 'node', 'thread', 1, 1, '{}'::bytea, decode(repeat('ab', 32), 'hex'), $2, $3, $4)`,
		h.execution, "visit-"+h.execution, "claim-"+h.execution, status)
}

// maintenance sets the maintenance switch and when it last changed.
func (h *terminalHarness) setMaintenance(enabled bool, changed string) {
	h.t.Helper()
	h.ensurePlatformConfig()
	h.exec(`INSERT INTO centry.platform_config (section, key, value, updated_at, updated_by)
VALUES ('maintenance', 'maintenance_enabled', $1::boolean::text::jsonb, (`+changed+`) AT TIME ZONE 'UTC', 'test')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`, enabled)
}

func TestAbandonedRunSweepLeavesEveryIdleStateAlone(t *testing.T) {
	for _, keep := range abandonedKeeps {
		t.Run(keep.name, func(t *testing.T) {
			h := newTerminalHarness(t)
			keep.hold(h)
			before := h.runRecord()
			if settled := h.sweepAbandoned(); len(settled) != 0 {
				t.Fatalf("the sweep settled %+v, want nothing", settled)
			}
			if after := h.runRecord(); after != before {
				t.Fatalf("the sweep changed a run it must leave alone:\nbefore %s\nafter  %s", before, after)
			}
			if strings.Contains(keep.name, "handed off to a laptop") {
				assertPostgresCount(t, t.Context(), h.pool, 1, `SELECT count(*) FROM elitea_runtime.workspace_handoffs
WHERE state = 'CLOUD_RUNNING' AND running_execution_id = $1`, h.execution)
				assertPostgresCount(t, t.Context(), h.pool, 1, `SELECT count(*) FROM elitea_runtime.local_turn_executions
WHERE execution_id = 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb' AND committed_at IS NULL`)
			}

			// Without its one guard the same run is abandoned: the case holds
			// what it says, and nothing else.
			keep.release(h)
			settled := h.sweepAbandoned()
			if len(settled) != 1 || settled[0].ExecutionID != h.execution {
				t.Fatalf("after the release the sweep settled %+v, want the run", settled)
			}
			if h.jobState() == "RUNNING" {
				t.Fatal("the released run is still running")
			}
		})
	}
}

// The answer a person already sees is not rewritten: a stopped or paused
// answer that no longer streams stays as it is when its run is settled.
func TestAbandonedRunDoesNotRewriteAnAnswerThatNoLongerStreams(t *testing.T) {
	h := newTerminalHarness(t)
	h.exec(tq(`UPDATE p_00000000000000000000000000000001.chat_message_group SET is_streaming = FALSE,
meta = meta || '{"hitl_interrupt":{"type":"hitl"}}'::jsonb WHERE id = $1::uuid`), h.response)
	_, _, _, _ = h.answerState()
	answer := ""
	if err := h.pool.QueryRow(t.Context(), tq(`SELECT meta::text FROM p_00000000000000000000000000000001.chat_message_group WHERE id = $1::uuid`), h.response).Scan(&answer); err != nil {
		t.Fatal(err)
	}
	h.ageRun(abandonedHour)
	if settled := h.sweepAbandoned(); len(settled) != 1 {
		t.Fatalf("settled = %+v", settled)
	}
	var after string
	if err := h.pool.QueryRow(t.Context(), tq(`SELECT meta::text FROM p_00000000000000000000000000000001.chat_message_group WHERE id = $1::uuid`), h.response).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != answer {
		t.Fatalf("the answer changed:\nbefore %s\nafter  %s", answer, after)
	}
}

// The grace is a floor: a sweep asked for less than a minute is refused.
func TestAbandonedRunsRefuseAGraceBelowAMinute(t *testing.T) {
	h := newTerminalHarness(t)
	repository, err := NewAbandonedRunsRepository(h.pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.SettleAbandonedRuns(t.Context(), time.Second, 1); err == nil {
		t.Fatal("a grace of one second was accepted")
	}
}

// ensurePlatformConfig creates the platform settings table, which the
// bootstrap of a real database owns, for a test database that has none.
func (h *terminalHarness) ensurePlatformConfig() {
	h.t.Helper()
	h.exec(`CREATE TABLE IF NOT EXISTS centry.platform_config (
    section VARCHAR(64) NOT NULL, key VARCHAR(128) NOT NULL, value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(), updated_by VARCHAR(255), PRIMARY KEY (section, key))`)
}
