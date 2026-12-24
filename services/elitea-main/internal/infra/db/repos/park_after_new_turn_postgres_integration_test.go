package repos

import (
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
)

// A new turn closes the cards of a live run. The worker does not know this,
// so the run can still park on a closed card.

const mapCard = "fanout-interrupt-card-v1.map-ask-user.json"

func (f *turnFixture) parkedFrame(keys ...string) outputapp.AgentExecutionProjection {
	f.t.Helper()
	cards := make([][2]string, 0, len(keys))
	for _, key := range keys {
		cards = append(cards, [2]string{key, f.interruptID(f.response, key)})
	}
	return f.success(outputapp.AgentExecutionTerminalPausedHITL, "agent_hitl_interrupt",
		`{"thread_id":"thread-1","fanout_parked_v1":`+string(parkedPayload(0, cards...))+`}`)
}

func (f *turnFixture) askNext() turn {
	f.t.Helper()
	ids := f.newTurnIDs()
	if _, err := f.askAgent(ids); err != nil {
		f.t.Fatal(err)
	}
	return ids
}

// superseded fails unless the earlier answer is ended, with a reason that the
// person sees, and nothing waits for a decision.
func (f *turnFixture) superseded(keys ...string) {
	f.t.Helper()
	assertPostgresCount(f.t, f.t.Context(), f.pool, 1, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group
WHERE uuid = $1::uuid AND NOT is_streaming AND NOT meta ? 'fanout_parked_v1'
  AND meta @> jsonb_build_object('is_error', TRUE, 'error', $2::text, 'error_code', 'CANCELLED')`,
		f.response, parkSupersededMessage)
	assertPostgresCount(f.t, f.t.Context(), f.pool, 0, `SELECT count(*) FROM elitea_runtime.execution_interrupt_responses
WHERE root_response_id = $1::uuid AND parked_execution_id IS NOT NULL`, f.response)
	for _, key := range keys {
		if state := f.cardState(f.response, key); state != "SUPERSEDED" {
			f.t.Fatalf("card = %s", state)
		}
		if n := f.transitions(key, "DECIDED"); n != 0 {
			f.t.Fatalf("%d decisions were invented", n)
		}
	}
	if wakes := f.wakes(f.response); len(wakes) != 0 {
		f.t.Fatalf("wakes = %v", wakes)
	}
}

// turnRunning fails unless the new turn is untouched.
func (f *turnFixture) turnRunning(ids turn) {
	f.t.Helper()
	f.turnsInOrder(ids)
	assertPostgresCount(f.t, f.t.Context(), f.pool, 1, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group answer
JOIN elitea_runtime.execution_jobs job ON job.execution_id = answer.task_id
WHERE answer.uuid = $1::uuid AND answer.is_streaming AND job.state = 'PENDING' AND job.desired_state = 'RUNNING'`, ids.response)
}

func TestARunThatParksOnACardANewTurnClosedEndsWithAReason(t *testing.T) {
	f := newTurnFixture(t)
	f.answeredLater()
	ids := f.askNext()
	frame := f.parkedFrame(f.key)
	first, err := f.projectSuccess(frame)
	if err != nil || !first.Inserted {
		t.Fatalf("paused frame = %+v, %v", first, err)
	}
	f.superseded(f.key)
	shown := f.answer()
	if again, err := f.projectSuccess(frame); err != nil || again.Inserted {
		t.Fatalf("redelivered frame = %+v, %v", again, err)
	}
	if after := f.answer(); after != shown {
		t.Fatalf("the replay wrote the answer again:\n%s\n%s", shown, after)
	}
	f.inbox(1)
	f.settle(frame.Frame.Settlement, "SUCCEEDED")
	f.turnRunning(ids)
	// The readers of a finished run see that it stopped: not done, not waiting.
	facts, err := readResponseFacts(t.Context(), f.pool, objectids.ProjectIDFromTestNumber(1), f.response, f.execution)
	if err != nil || !facts.Cancelled || facts.Paused {
		t.Fatalf("facts = %+v, %v", facts, err)
	}
	if created := f.sweep(); created != 0 {
		t.Fatalf("the ended run was continued: %d", created)
	}
}

// The run raised one more card after the new turn: it waits for that card
// only, and a later new turn ends it.
func TestARunThatParksOnAClosedAndAnOpenCardWaitsForTheOpenOne(t *testing.T) {
	f := newTurnFixture(t)
	f.answeredLater()
	ids := f.askNext()
	open := f.raise(f.response, mapCard)
	frame := f.parkedFrame(f.key, open)
	if _, err := f.projectSuccess(frame); err != nil {
		t.Fatal(err)
	}
	assertPostgresCount(t, t.Context(), f.pool, 1, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group
WHERE uuid = $1::uuid AND NOT is_streaming AND meta -> 'is_error' = 'false'::jsonb
  AND jsonb_array_length(meta -> 'fanout_parked_v1' -> 'pending') = 1
  AND meta -> 'fanout_parked_v1' -> 'pending' -> 0 ->> 'interrupt_key' = $2`, f.response, open)
	assertPostgresCount(t, t.Context(), f.pool, 1, `SELECT count(*) FROM elitea_runtime.execution_interrupt_responses
WHERE root_response_id = $1::uuid AND parked_execution_id = $2`, f.response, f.execution)
	if closed, waits := f.cardState(f.response, f.key), f.cardState(f.response, open); closed != "SUPERSEDED" || waits != "PENDING" {
		t.Fatalf("cards = %s, %s", closed, waits)
	}
	f.settle(frame.Frame.Settlement, "SUCCEEDED")
	f.turnRunning(ids)
}

// The frame names only the closed card, but the answer has another open card.
// The run is not over for that card: it stays parked, and a decision that came
// before the frame continues it.
func TestARunWithAnOpenCardTheFrameDoesNotNameStaysParked(t *testing.T) {
	for _, decided := range []bool{false, true} {
		t.Run(map[bool]string{false: "pending", true: "decided"}[decided], func(t *testing.T) {
			f := newTurnFixture(t)
			f.answeredLater()
			ids := f.askNext()
			open := f.raise(f.response, mapCard)
			state, wakes, parks := "PENDING", int64(0), int64(1)
			if decided {
				if _, err := f.decide(interruptOwner, f.response, open, "unnamed", "answer", "yes"); err != nil {
					t.Fatal(err)
				}
				state, wakes, parks = "DECIDED", 1, 0
			}
			if _, err := f.projectSuccess(f.parkedFrame(f.key)); err != nil {
				t.Fatal(err)
			}
			assertPostgresCount(t, t.Context(), f.pool, 1, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group
WHERE uuid = $1::uuid AND NOT is_streaming AND meta -> 'is_error' = 'false'::jsonb
  AND jsonb_array_length(meta -> 'fanout_parked_v1' -> 'pending') = 1
  AND meta -> 'fanout_parked_v1' -> 'pending' -> 0 ->> 'interrupt_key' = $2`, f.response, open)
			if got := f.cardState(f.response, open); got != state {
				t.Fatalf("open card = %s", got)
			}
			assertPostgresCount(t, t.Context(), f.pool, wakes, `SELECT count(*) FROM elitea_runtime.execution_interrupt_wakes
WHERE root_response_id = $1::uuid AND state = 'QUEUED'`, f.response)
			assertPostgresCount(t, t.Context(), f.pool, parks, `SELECT count(*) FROM elitea_runtime.execution_interrupt_responses
WHERE root_response_id = $1::uuid AND parked_execution_id IS NOT NULL`, f.response)
			f.turnRunning(ids)
		})
	}
}

// A new message stopped the run. Its unattended chain ends as cancelled, as
// for a Stop: it did not fail, and nothing continues it.
func TestAChainThatANewTurnStoppedEndsAsCancelled(t *testing.T) {
	f := newTurnFixture(t)
	f.answeredLater()
	f.askNext()
	frame := f.parkedFrame(f.key)
	if err := pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
		return startRunChain(t.Context(), tx, unattended.ChainStart{
			RootExecutionID: f.execution, ProjectID: objectids.ProjectIDFromTestNumber(1), OwnerUserID: interruptOwner, ConversationUUID: f.conversation,
			Origin: unattended.OriginCloud, TriggerOrigin: "manual", ResponseMessageID: f.response,
			Grant:  unattended.Grant{GrantID: f.uuid(), GoalCheck: true, Start: &unattended.CloudStart{ParticipantID: f.application}},
			Limits: unattended.Limits{MaxContinuations: 5, Deadline: time.Hour},
		})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.projectSuccess(frame); err != nil {
		t.Fatal(err)
	}
	f.settle(frame.Frame.Settlement, "SUCCEEDED")
	hook, starts, goals := newParkHook(f.pool)
	if err := hook.Settle(t.Context(), f.execution, executionapp.SettlementSucceeded); err != nil {
		t.Fatal(err)
	}
	if _, state, _ := chainState(t, f.pool, f.execution); state != unattended.EndCancelled || starts.starts != 0 || goals.checks != 0 {
		t.Fatalf("chain = %q, starts %d, checks %d", state, starts.starts, goals.checks)
	}
}

// A schedule run that a new message stopped writes no notification, as a
// cancelled run.
func TestAScheduleRunThatANewTurnStoppedIsNotAnnounced(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	repo, err := NewRunFinishedRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	for execution, want := range map[string]struct {
		response, code string
		rows           int
	}{
		strings.Repeat("c5", 16): {"9b0c1d2e-3f4a-4b5c-8d6e-7f8a9b0c1d35", "CANCELLED", 0},
		strings.Repeat("c6", 16): {"9b0c1d2e-3f4a-4b5c-8d6e-7f8a9b0c1d36", "INTERNAL", 1},
	} {
		seedSettledAgentRun(t, pool, execution, "schedule", "6f7a8b9c-0d1e-4f2a-8b3c-4d5e6f7a8b9d", want.response)
		writeResponse(t, pool, want.response, execution, `{"is_error": true, "error_code": "`+want.code+`"}`, false)
		if err := repo.RecordSettledRun(t.Context(), execution, executionapp.SettlementSucceeded); err != nil {
			t.Fatal(err)
		}
		if rows := runFinishedRows(t, pool, execution); len(rows) != want.rows {
			t.Fatalf("%s: rows = %+v", want.code, rows)
		}
	}
}

// The run is one that a decision woke. Its wake ends with it, and nothing
// continues it.
func TestAWokenRunThatParksOnAClosedCardEndsItsWake(t *testing.T) {
	f := newTurnFixture(t)
	f.answeredLater()
	f.askNext()
	f.exec(`INSERT INTO elitea_runtime.execution_interrupt_wakes
  (root_response_id, project_id, decision_revision, parked_execution_id, parked_generation, idempotency_key, state, wake_execution_id)
VALUES ($1::uuid, '00000000-0000-0000-0000-000000000001', 1, $2, 1, 'continue-interrupt/' || $1::text || '/1', 'ADMITTED', $2)`, f.response, f.execution)
	if _, err := f.projectSuccess(f.parkedFrame(f.key)); err != nil {
		t.Fatal(err)
	}
	assertPostgresCount(t, t.Context(), f.pool, 1, `SELECT count(*) FROM elitea_runtime.execution_interrupt_wakes
WHERE root_response_id = $1::uuid AND state = 'DONE'`, f.response)
	assertPostgresCount(t, t.Context(), f.pool, 1, `SELECT count(*) FROM elitea_runtime.execution_interrupt_wakes
WHERE root_response_id = $1::uuid`, f.response)
}

// Only a card that a person's new turn closed ends the run this way. The frame
// stays refused for a card that something else closed, and for a card that the
// answer does not have.
func TestARunThatParksOnAnotherClosedCardIsRefused(t *testing.T) {
	for name, change := range map[string]string{
		"closed by a worker": `UPDATE elitea_runtime.execution_interrupt_audit SET actor_id = NULL, claim_id = 'claim-ack'
WHERE root_response_id = $1::uuid AND transition = 'SUPERSEDED'`,
		"cancelled": `UPDATE elitea_runtime.execution_interrupts SET state = 'CANCELLED' WHERE root_response_id = $1::uuid`,
		"other id":  `UPDATE elitea_runtime.execution_interrupts SET interrupt_id = 'hitl:other' WHERE root_response_id = $1::uuid`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newTurnFixture(t)
			f.answeredLater()
			f.askNext()
			frame := f.parkedFrame(f.key)
			f.exec(change, f.response)
			before := f.answer()
			if _, err := f.projectSuccess(frame); !errors.Is(err, domain.ErrInvalidParked) {
				t.Fatalf("paused frame = %v", err)
			}
			f.inbox(0)
			if after := f.answer(); after != before {
				t.Fatalf("the answer changed:\n%s\n%s", before, after)
			}
		})
	}
}
