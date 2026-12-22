package repos

import (
	"errors"
	"testing"

	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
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
	assertPostgresCount(f.t, f.t.Context(), f.pool, 1, `SELECT count(*) FROM p_1.chat_message_group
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
	assertPostgresCount(f.t, f.t.Context(), f.pool, 1, `SELECT count(*) FROM p_1.chat_message_group answer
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
	facts, err := readResponseFacts(t.Context(), f.pool, 1, f.response, f.execution)
	if err != nil || !facts.IsError || facts.Paused {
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
	assertPostgresCount(t, t.Context(), f.pool, 1, `SELECT count(*) FROM p_1.chat_message_group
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

// The run is one that a decision woke. Its wake ends with it, and nothing
// continues it.
func TestAWokenRunThatParksOnAClosedCardEndsItsWake(t *testing.T) {
	f := newTurnFixture(t)
	f.answeredLater()
	f.askNext()
	f.exec(`INSERT INTO elitea_runtime.execution_interrupt_wakes
  (root_response_id, project_id, decision_revision, parked_execution_id, parked_generation, idempotency_key, state, wake_execution_id)
VALUES ($1::uuid, 1, 1, $2, 1, 'continue-interrupt/' || $1::text || '/1', 'ADMITTED', $2)`, f.response, f.execution)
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
