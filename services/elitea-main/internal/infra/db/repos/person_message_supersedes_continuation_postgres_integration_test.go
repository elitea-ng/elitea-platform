package repos

import (
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
)

// A person's message wins over an automatic continuation (#4048). These tests
// use the production admission and the start path's resolve.

const chainRoot = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// asLink makes the live run of the fixture a link of an unattended chain: the
// root link is another run, so the live run is a continuation when index > 0.
func (f *turnFixture) asLink(index int) (root string) {
	f.t.Helper()
	root = chainRoot
	if index == 0 {
		root = f.execution
	}
	f.exec(`INSERT INTO elitea_runtime.run_chains (root_execution_id, project_id, owner_user_id, conversation_uuid, origin,
  grant_id, grant_json, max_continuations, deadline, last_execution_id)
VALUES ($1, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000007', $2::uuid, 'cloud', gen_random_uuid(), '{}'::jsonb, 5, now() + interval '1 hour', $3)`,
		root, f.conversation, f.execution)
	f.exec(`INSERT INTO elitea_runtime.run_chain_links (execution_id, root_execution_id, continuation_index, kind)
VALUES ($1, $1, 0, 'root')`, root)
	if index > 0 {
		f.exec(`INSERT INTO elitea_runtime.run_chain_links (execution_id, root_execution_id, continuation_index, kind)
VALUES ($1, $2, $3, 'step_limit')`, f.execution, root, index)
	}
	return root
}

// writes gives the live answer a text, as a run that has written something.
func (f *turnFixture) writes(text string) {
	f.t.Helper()
	var item int64
	f.scan(&item, `INSERT INTO p_00000000000000000000000000000001.chat_message_items (uuid, item_type, order_index, meta, message_group_id, created_at)
SELECT gen_random_uuid(), 'text_message', 0, '{}'::jsonb, id, now() AT TIME ZONE 'UTC'
FROM p_00000000000000000000000000000001.chat_message_group WHERE uuid = $1::uuid RETURNING id`, f.response)
	f.exec(`INSERT INTO p_00000000000000000000000000000001.chat_messages_text (id, content) VALUES ($1, $2)`, item, text)
}

func (f *turnFixture) desiredState() (state string) {
	f.t.Helper()
	f.scan(&state, `SELECT desired_state FROM elitea_runtime.execution_jobs WHERE execution_id = $1 ORDER BY generation DESC LIMIT 1`, f.execution)
	return state
}

func (f *turnFixture) chainEnd(root string) (state *string) {
	f.t.Helper()
	f.scan(&state, `SELECT end_state FROM elitea_runtime.run_chains WHERE root_execution_id = $1`, root)
	return state
}

// The path of the report: the continuation streams, and the person's next
// message was refused with "still being written". On the old code the
// admission refuses it; now the continuation stops, what it wrote stays, the
// chain ends cancelled, and the message is admitted.
func TestAPersonsMessageStopsAnAutomaticContinuation(t *testing.T) {
	for name, ask := range newTurns {
		t.Run(name, func(t *testing.T) {
			f := newTurnFixture(t)
			root := f.asLink(1)
			f.writes("Some of the work")
			ids := f.newTurnIDs()
			if _, err := ask(f, ids); err != nil {
				t.Fatalf("the person's message = %v", err)
			}
			if state := f.desiredState(); state != "CANCELLED" {
				t.Fatalf("the continuation's run = %s", state)
			}
			assertPostgresCount(t, t.Context(), f.pool, 1, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group
WHERE uuid = $1::uuid AND NOT is_streaming AND (meta ->> 'is_error')::boolean = FALSE`, f.response)
			assertPostgresCount(t, t.Context(), f.pool, 1, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_messages_text WHERE content = 'Some of the work'`)
			if end := f.chainEnd(root); end == nil || *end != "cancelled" {
				t.Fatalf("chain end = %v", end)
			}
			if state := f.cardState(f.response, f.key); state != "SUPERSEDED" {
				t.Fatalf("card = %s", state)
			}
			f.turnsInOrder(ids)
		})
	}
}

// A continuation that wrote nothing goes with its synthetic question, as a
// Stop of an empty turn does.
func TestAnEmptyContinuationThatAMessageStopsLeavesNoBlankTurn(t *testing.T) {
	f := newTurnFixture(t)
	f.asLink(1)
	ids := f.newTurnIDs()
	if _, err := f.askAgent(ids); err != nil {
		t.Fatal(err)
	}
	assertPostgresCount(t, t.Context(), f.pool, 0, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group WHERE uuid = $1::uuid`, f.response)
	assertPostgresCount(t, t.Context(), f.pool, 0, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group WHERE uuid = $1::uuid`, f.question)
	f.turnsInOrder(ids)
}

// An answer that a person asked for is not stopped by a later message: the gate
// refuses it as before, and the run and its chain stay as they were.
func TestAPersonsMessageDoesNotStopAnAnswerThePersonAskedFor(t *testing.T) {
	for name, index := range map[string]int{"first run of a chain": 0, "no chain": -1} {
		t.Run(name, func(t *testing.T) {
			f := newTurnFixture(t)
			root := ""
			if index >= 0 {
				root = f.asLink(index)
			}
			ids := f.newTurnIDs()
			if _, err := f.askAgent(ids); !errors.Is(err, agentexecutionapp.ErrUnsupportedCurrentAgentStart) {
				t.Fatalf("the person's message = %v", err)
			}
			if state := f.desiredState(); state != "RUNNING" {
				t.Fatalf("the run = %s", state)
			}
			assertPostgresCount(t, t.Context(), f.pool, 1, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group WHERE uuid = $1::uuid AND is_streaming`, f.response)
			if index >= 0 {
				if end := f.chainEnd(root); end != nil {
					t.Fatalf("chain end = %v", *end)
				}
			}
		})
	}
}

// What Main starts is not a person's message: a continuation does not stop
// another continuation, and a schedule's turn is refused as before.
func TestOnlyAPersonsMessageStopsAContinuation(t *testing.T) {
	f := newTurnFixture(t)
	f.asLink(1)
	ids := f.newTurnIDs()
	_, err := f.submit(agentexecutionapp.SubmitRequest{IdempotencyKey: ids.question, TriggerOrigin: "schedule",
		CurrentTurn: &agentexecutionapp.CurrentApplicationTurn{
			ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: interruptAsker, ConversationUUID: f.conversation,
			TargetParticipantID: f.application, ApplicationID: objectids.ApplicationIDFromTestNumber(1), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
			QuestionID: ids.question, QuestionItemID: ids.item, ResponseMessageID: ids.response,
			QuestionMeta: []byte(`{}`), UserInput: "Run",
		}}, ids.response, ids.question, true)
	if !errors.Is(err, agentexecutionapp.ErrUnsupportedCurrentAgentStart) {
		t.Fatalf("a scheduled turn = %v", err)
	}
	if state := f.desiredState(); state != "RUNNING" {
		t.Fatalf("the run = %s", state)
	}
}

// A continuation that waits for its goal check, or for its next link, has no
// answer that streams: the person's message ends the chain, so the link that
// the check would start does not start next to the message.
func TestAPersonsMessageEndsAChainThatWaitsForItsNextLink(t *testing.T) {
	f := newTurnFixture(t)
	root := f.asLink(0)
	f.answeredLater()
	f.exec(`UPDATE p_00000000000000000000000000000001.chat_message_group SET is_streaming = FALSE WHERE uuid = $1::uuid`, f.response)
	closeOpen(t, f.interruptHarness, f.response, domain.StateCancelled, domain.Closer{ActorUserID: interruptOwner})
	ids := f.newTurnIDs()
	if _, err := f.askAgent(ids); err != nil {
		t.Fatal(err)
	}
	if end := f.chainEnd(root); end == nil || *end != "cancelled" {
		t.Fatalf("chain end = %v", end)
	}
	f.turnsInOrder(ids)
}

// A message that is refused for a reason other than the streaming answer
// (here: the caller is not in the conversation) stops nothing.
func TestARefusalOtherThanTheStreamingAnswerStopsNothing(t *testing.T) {
	f := newTurnFixture(t)
	f.asLink(1)
	repository := &CurrentAgentStartRepository{projects: f.repo.projects}
	stopped := false
	err := repository.resolveAfterCurrentResponseSettles(t.Context(), objectids.ProjectIDFromTestNumber(1), mustConversationID(t, f.conversation),
		func() error {
			return agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalConversationMissing)
		},
		func() (bool, error) { stopped = true; return true, nil })
	if !errors.Is(err, agentexecutionapp.ErrUnsupportedCurrentAgentStart) || stopped {
		t.Fatalf("resolve = %v, stopped = %v", err, stopped)
	}
	if state := f.desiredState(); state != "RUNNING" {
		t.Fatalf("the run = %s", state)
	}
}

// A paused continuation has no streaming answer. Its card is superseded by the
// message, as for any run, and its chain ends cancelled.
func TestAPersonsMessageClosesAPausedContinuationAndItsChain(t *testing.T) {
	f := newTurnFixture(t)
	root := f.asLink(1)
	f.exec(`UPDATE p_00000000000000000000000000000001.chat_message_group SET is_streaming = FALSE WHERE uuid = $1::uuid`, f.response)
	ids := f.newTurnIDs()
	if _, err := f.askAgent(ids); err != nil {
		t.Fatal(err)
	}
	if state := f.cardState(f.response, f.key); state != "SUPERSEDED" {
		t.Fatalf("card = %s", state)
	}
	if end := f.chainEnd(root); end == nil || *end != "cancelled" {
		t.Fatalf("chain end = %v", end)
	}
}

// The start path's resolve refuses a person's message while the continuation
// streams; it stops it and resolves again, without the wait.
func TestTheResolveOfAPersonsMessageStopsAContinuationInsteadOfWaiting(t *testing.T) {
	f := newTurnFixture(t)
	f.asLink(1)
	repository := &CurrentAgentStartRepository{projects: f.repo.projects}
	attempts := 0
	err := repository.resolveAfterCurrentResponseSettles(t.Context(), objectids.ProjectIDFromTestNumber(1), mustConversationID(t, f.conversation),
		func() error {
			attempts++
			var streaming int
			f.scan(&streaming, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group WHERE conversation_id = $1 AND is_streaming`, f.conversationID)
			if streaming > 0 {
				return agentexecutionapp.UnsupportedStartRefused(agentexecutionapp.RefusalAnswerInProgress)
			}
			return nil
		},
		func() (bool, error) {
			return repository.stopAutomaticContinuation(t.Context(), objectids.ProjectIDFromTestNumber(1), f.conversation, interruptAsker)
		})
	if err != nil || attempts != 2 {
		t.Fatalf("resolve = %v after %d attempts", err, attempts)
	}
	if state := f.desiredState(); state != "CANCELLED" {
		t.Fatalf("the continuation's run = %s", state)
	}
}

// The message arrives while the continuation ends by itself. Whichever holds
// the run first, both finish without a deadlock and the message is admitted.
func TestAMessageAndTheEndOfTheContinuationOverlap(t *testing.T) {
	for _, frame := range finalFrames {
		if frame.parked {
			continue
		}
		t.Run("the frame first/"+frame.name, func(t *testing.T) {
			f := newTurnFixture(t)
			root := f.asLink(1)
			f.writes("Done")
			ids := f.newTurnIDs()
			project, settlement := frame.prepare(f.terminalHarness, f.key)
			f.overlap("p_00000000000000000000000000000001.chat_message_group", project, func() error { _, err := f.askAgent(ids); return err })
			f.inbox(1)
			f.settle(settlement, frame.settlement)
			f.turnsInOrder(ids)
			if end := f.chainEnd(root); end == nil || *end != "cancelled" {
				t.Fatalf("chain end = %v", end)
			}
		})
		t.Run("the message first/"+frame.name, func(t *testing.T) {
			f := newTurnFixture(t)
			root := f.asLink(1)
			f.writes("Done")
			ids := f.newTurnIDs()
			project, settlement := frame.prepare(f.terminalHarness, f.key)
			_ = settlement
			// The stop is first: the run's final frame meets the cancellation,
			// as after a Stop (the worker's canonical CANCELLED frame settles it).
			messageErr, frameErr := f.overlapResults("elitea_runtime.execution_interrupts",
				func() error { _, err := f.askAgent(ids); return err }, project)
			if messageErr != nil || !errors.Is(frameErr, outputapp.ErrOutputCancelled) {
				t.Fatalf("message = %v, frame = %v", messageErr, frameErr)
			}
			f.turnsInOrder(ids)
			if end := f.chainEnd(root); end == nil || *end != "cancelled" {
				t.Fatalf("chain end = %v", end)
			}
		})
	}
}

// Two messages at once while the continuation streams: the continuation is
// stopped once, one message is admitted, and the other is refused while the
// first answer streams, as for two sends in sequence.
func TestTwoMessagesAtOnceStopAContinuationOnce(t *testing.T) {
	f := newTurnFixture(t)
	f.asLink(1)
	f.writes("Some of the work")
	first, second := f.newTurnIDs(), f.newTurnIDs()
	firstErr, secondErr := f.overlapResults("p_00000000000000000000000000000001.chat_conversations",
		func() error { _, err := f.askAgent(first); return err },
		func() error { _, err := f.askModel(second); return err })
	if firstErr != nil || !errors.Is(secondErr, agentexecutionapp.ErrUnsupportedCurrentAgentStart) {
		t.Fatalf("first = %v, second = %v", firstErr, secondErr)
	}
	if strings.Contains(f.logs.String(), "deadlock") {
		t.Fatalf("logs = %s", f.logs.String())
	}
	f.turnsInOrder(first)
	assertPostgresCount(t, t.Context(), f.pool, 1, `SELECT count(*) FROM elitea_runtime.execution_jobs
WHERE execution_id = $1 AND desired_state = 'CANCELLED'`, f.execution)
}

// The cost and the usage of the stopped part stay: the gateway request log is
// kept per run, and the stop writes no row of it and removes none.
func TestTheCostOfAStoppedContinuationIsKept(t *testing.T) {
	f := newTurnFixture(t)
	f.asLink(1)
	f.writes("Some of the work")
	f.exec(`INSERT INTO gateway.llm_request_logs
    (occurred_at, project_id, user_id, route, method, status, duration_ms, provider, model, execution_id, operation, cost_usd)
VALUES (now(), '00000000-0000-0000-0000-000000000001', $2, '/tools', 'POST', 200, 10, 'firecrawl', 'scrape', $1, 'tool', 0.5)`, f.execution, interruptAsker)
	if _, err := f.askAgent(f.newTurnIDs()); err != nil {
		t.Fatal(err)
	}
	assertPostgresCount(t, t.Context(), f.pool, 1, `SELECT count(*) FROM gateway.llm_request_logs
WHERE execution_id = $1 AND cost_usd = 0.5`, f.execution)
}
