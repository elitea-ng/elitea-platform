package repos

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspacehandoff"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspacestore"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// A turn's admission closes the cards of an earlier answer, or writes on an
// answer that exists. A final frame, a delete and an approval timeout lock the
// job, then the answer, and then the conversation. The admission must take the
// same order. These tests use the production admission.

// turnFixture is a live earlier run with an open card, and the participants a
// turn can address.
type turnFixture struct {
	*terminalHarness
	key         string
	question    string
	application objectids.ParticipantID
	model       objectids.ParticipantID
}

func newTurnFixture(t *testing.T) *turnFixture {
	t.Helper()
	h := newTerminalHarness(t)
	dbtest.On(h.pool).SeedAgent(t, objectids.ProjectIDFromTestNumber(1), dbtest.AgentSeed{
		ID: objectids.ApplicationIDFromTestNumber(1), VersionID: objectids.ApplicationVersionIDFromTestNumber(41),
		Name: "Agent", VersionName: "base", Type: "agent", AuthorID: objectids.UserIDFromTestNumber(7), LLMSettings: []byte(`{"model_name":"test"}`),
	})
	f := &turnFixture{terminalHarness: h, key: h.raise(h.response, "fanout-interrupt-card-v1.json")}
	f.scan(&f.application, `UPDATE p_00000000000000000000000000000001.chat_participants SET entity_meta = '{"id":"00000000-0000-0000-0000-000000000001","project_id":"00000000-0000-0000-0000-000000000001"}'::jsonb,
meta = '{"name":"Agent"}'::json WHERE entity_name = 'application' RETURNING id`)
	h.exec(`UPDATE p_00000000000000000000000000000001.chat_participant_mapping SET entity_settings = '{"version_id":"00000000-0000-0000-0000-000000000041","variables":[]}'::jsonb
WHERE participant_id = $1`, f.application)
	f.scan(&f.model, `INSERT INTO p_00000000000000000000000000000001.chat_participants (id, entity_name, entity_meta, meta)
VALUES (gen_random_uuid(), 'dummy', '{}'::jsonb, '{}'::json) RETURNING id`)
	h.exec(`INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, created_at)
VALUES ($1, $2, now() AT TIME ZONE 'UTC')`, h.conversationID, f.model)
	f.scan(&f.question, `SELECT question.id::text FROM p_00000000000000000000000000000001.chat_message_group answer
JOIN p_00000000000000000000000000000001.chat_message_group question ON question.id = answer.reply_to_id WHERE answer.id = $1::uuid`, h.response)
	return f
}

func (f *turnFixture) scan(into any, query string, args ...any) {
	f.t.Helper()
	if err := f.pool.QueryRow(f.t.Context(), query, args...).Scan(into); err != nil {
		f.t.Fatal(err)
	}
}

// answeredLater adds a finished turn after the live one: the conversation
// takes a new question only when its last answer does not stream.
func (f *turnFixture) answeredLater() {
	f.t.Helper()
	f.exec(`UPDATE p_00000000000000000000000000000001.chat_message_group SET is_streaming = FALSE WHERE uuid = $1::uuid`, f.newResponse())
}

func (f *turnFixture) uuid() (id string) {
	f.t.Helper()
	f.scan(&id, `SELECT gen_random_uuid()::text`)
	return id
}

func (f *turnFixture) submit(request agentexecutionapp.SubmitRequest, response, generation string, application bool) (executionapp.AdmissionOutcome, error) {
	request.Identity = executionapp.AdmissionIdentity{TenantID: objectids.ProjectIDFromTestNumber(1).String(), ResourceProjectID: objectids.ProjectIDFromTestNumber(1).String(), ProjectionProjectID: objectids.ProjectIDFromTestNumber(1).String(), ActorID: "00000000-0000-0000-0000-000000000008"}
	request.CapabilityID = executiondomain.AgentAdhocCapability
	if application {
		request.CapabilityID = executiondomain.AgentApplicationCapability
	}
	request.ClientStreamID, request.ClientMessageID = f.conversation, response
	if request.SIOEvent == "" {
		request.SIOEvent = "chat_predict"
	}
	request.Input = agentCapacityInput(generation)
	request.Input.ExecutionGeneration = proto.String(generation)
	return f.admissions.Submit(f.t.Context(), request)
}

// turn is one new question with its ids, to send once or more.
type turn struct{ question, item, response string }

func (f *turnFixture) newTurnIDs() turn { return turn{f.uuid(), f.uuid(), f.uuid()} }

func (f *turnFixture) askAgent(ids turn) (executionapp.AdmissionOutcome, error) {
	return f.submit(agentexecutionapp.SubmitRequest{IdempotencyKey: ids.question,
		CurrentTurn: &agentexecutionapp.CurrentApplicationTurn{
			ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: interruptAsker, ConversationUUID: f.conversation,
			TargetParticipantID: f.application, ApplicationID: objectids.ApplicationIDFromTestNumber(1), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
			QuestionID: ids.question, QuestionItemID: ids.item, ResponseMessageID: ids.response,
			QuestionMeta: []byte(`{}`), UserInput: "And now?",
		}}, ids.response, ids.question, true)
}

func (f *turnFixture) askModel(ids turn) (executionapp.AdmissionOutcome, error) {
	return f.submit(agentexecutionapp.SubmitRequest{IdempotencyKey: ids.question,
		CurrentAdhocTurn: &agentexecutionapp.CurrentAdhocTurn{
			ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: interruptAsker, ConversationUUID: f.conversation,
			TargetParticipantID: f.model,
			QuestionID:          ids.question, QuestionItemID: ids.item, ResponseMessageID: ids.response,
			QuestionMeta: []byte(`{}`), UserInput: "And now?",
		}}, ids.response, ids.question, false)
}

type askFunc func(*turnFixture, turn) (executionapp.AdmissionOutcome, error)

var newTurns = map[string]askFunc{"agent": (*turnFixture).askAgent, "model": (*turnFixture).askModel}

func (f *turnFixture) regenerate() error {
	generation := f.uuid()
	_, err := f.submit(agentexecutionapp.SubmitRequest{IdempotencyKey: generation,
		CurrentRegenerateTurn: &agentexecutionapp.CurrentRegenerateTurn{
			ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: interruptAsker, ConversationUUID: f.conversation,
			TargetParticipantID: f.application, Kind: agentexecutionapp.CurrentRegenerationApplication,
			ApplicationID: objectids.ApplicationIDFromTestNumber(1), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), QuestionID: f.question,
			ResponseMessageID: f.response, ExecutionGeneration: generation,
		}}, f.response, generation, true)
	return err
}

func (f *turnFixture) continueCutAnswer() error {
	_, err := f.submit(agentexecutionapp.SubmitRequest{IdempotencyKey: f.uuid(), SIOEvent: "chat_continue_predict",
		CurrentContinueTurn: &agentexecutionapp.CurrentContinueTurn{
			ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: interruptAsker, ConversationUUID: f.conversation,
			TargetParticipantID: f.application, Kind: agentexecutionapp.CurrentRegenerationApplication,
			ApplicationID: objectids.ApplicationIDFromTestNumber(1), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41), QuestionID: f.question,
			ResponseMessageID: f.response, ExecutionGeneration: f.generation, ThreadID: "thread-1",
			ContinuationKind: agentexecutionapp.CurrentContinuationOutputLimit, OutputLimitSequence: 3,
		}}, f.response, f.generation, true)
	return err
}

// turnsInOrder fails unless the conversation reads as pairs of a question and
// its answer, and the given turn is the last pair.
func (f *turnFixture) turnsInOrder(last turn) {
	f.t.Helper()
	rows, err := f.pool.Query(f.t.Context(), `SELECT message.id::text, COALESCE(question.id::text, '')
FROM p_00000000000000000000000000000001.chat_message_group message LEFT JOIN p_00000000000000000000000000000001.chat_message_group question ON question.id = message.reply_to_id
WHERE message.conversation_id = $1 ORDER BY message.created_at, message.seq`, f.conversationID)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	var ids, replies []string
	for rows.Next() {
		var id, reply string
		if err := rows.Scan(&id, &reply); err != nil {
			f.t.Fatal(err)
		}
		ids, replies = append(ids, id), append(replies, reply)
	}
	if err := rows.Err(); err != nil {
		f.t.Fatal(err)
	}
	if len(ids) < 2 || len(ids)%2 != 0 {
		f.t.Fatalf("messages = %v", ids)
	}
	for i := 0; i < len(ids); i += 2 {
		if replies[i] != "" || replies[i+1] != ids[i] {
			f.t.Fatalf("message %d is not a question with its answer: %v -> %v", i, ids, replies)
		}
	}
	if ids[len(ids)-2] != last.question || ids[len(ids)-1] != last.response {
		f.t.Fatalf("the last turn is not %v: %v", last, ids)
	}
}

// The final frame wins: it is written, and the new turn is admitted after it.
func TestANewTurnAfterAnOverlappingFinalFrameIsAdmitted(t *testing.T) {
	for _, frame := range finalFrames {
		for name, ask := range newTurns {
			t.Run(frame.name+"/"+name, func(t *testing.T) {
				f := newTurnFixture(t)
				f.answeredLater()
				ids := f.newTurnIDs()
				project, settlement := frame.prepare(f.terminalHarness, f.key)
				f.overlap("p_00000000000000000000000000000001.chat_message_group", project, func() error { _, err := ask(f, ids); return err })
				f.inbox(1)
				f.settle(settlement, frame.settlement)
				f.turnsInOrder(ids)
				if state := f.cardState(f.response, f.key); state != "SUPERSEDED" && (frame.parked || state != "CANCELLED") {
					t.Fatalf("card = %s", state)
				}
				if wakes := f.wakes(f.response); len(wakes) != 0 {
					t.Fatalf("wakes = %v", wakes)
				}
			})
		}
	}
}

// The new turn wins: it closes the card, and the frame is still written. A
// frame that parks the run on the closed card ends the run.
func TestAFinalFrameAfterAnOverlappingNewTurnIsAccepted(t *testing.T) {
	for _, frame := range finalFrames {
		for name, ask := range newTurns {
			t.Run(frame.name+"/"+name, func(t *testing.T) {
				f := newTurnFixture(t)
				f.answeredLater()
				ids := f.newTurnIDs()
				project, settlement := frame.prepare(f.terminalHarness, f.key)
				f.overlap("elitea_runtime.execution_interrupts",
					func() error { _, err := ask(f, ids); return err }, project)
				f.inbox(1)
				f.settle(settlement, frame.settlement)
				if frame.parked {
					f.superseded(f.key)
				}
				f.turnsInOrder(ids)
				if state := f.cardState(f.response, f.key); state != "SUPERSEDED" {
					t.Fatalf("card = %s", state)
				}
			})
		}
	}
}

// The other writers that take the job, the answer and then the conversation.
func TestANewTurnAndAnotherWriterOfTheEarlierAnswerBothFinish(t *testing.T) {
	t.Run("delete", func(t *testing.T) {
		f := newTurnFixture(t)
		f.answeredLater()
		ids := f.newTurnIDs()
		f.overlap("elitea_runtime.execution_interrupts", func() error { return answerDeletes["all messages"](f.terminalHarness) },
			func() error { _, err := f.askAgent(ids); return err })
		f.noAnswer()
		if state := f.cardState(f.response, f.key); state != "CANCELLED" {
			t.Fatalf("card = %s", state)
		}
	})
	t.Run("approval timeout", func(t *testing.T) {
		f := newTurnFixture(t)
		f.answeredLater()
		key, expire := f.expiredApproval()
		ids := f.newTurnIDs()
		f.overlap("elitea_runtime.unattended_approval_actions", expire, func() error { _, err := f.askAgent(ids); return err })
		f.turnsInOrder(ids)
		if state := f.cardState(f.response, key); state != "CANCELLED" {
			t.Fatalf("card = %s", state)
		}
	})
}

// claimedWakes serves wakes that are claimed before the overlap, so the sweep
// goes straight to the admission.
type claimedWakes struct {
	*ExecutionInterruptRepository
	targets []agentexecutionapp.FanoutWakeTarget
}

func (claimedWakes) CloseStrandedCards(context.Context) (int, error) { return 0, nil }

func (c claimedWakes) ClaimFanoutWakes(context.Context, int, time.Duration, int) ([]agentexecutionapp.FanoutWakeTarget, error) {
	return c.targets, nil
}

// A regenerate, a continuation and a fan-out wake write on the answer itself.
// A delete that is first removes the answer, so each of them is refused.
func TestATurnOnAnAnswerThatADeleteRemovesIsRefused(t *testing.T) {
	turns := map[string]struct {
		prepare func(*turnFixture)
		admit   func(*turnFixture) error
	}{
		"regenerate": {func(f *turnFixture) { f.parkClaimed(f.response) }, (*turnFixture).regenerate},
		"continue": {func(f *turnFixture) {
			f.exec(`UPDATE p_00000000000000000000000000000001.chat_message_group SET is_streaming = FALSE, meta = meta ||
'{"output_limit_reached":true,"output_limit_sequence":3,"thread_id":"thread-1"}'::jsonb WHERE uuid = $1::uuid`, f.response)
		}, (*turnFixture).continueCutAnswer},
		"wake": {func(f *turnFixture) {
			f.parkClaimed(f.response)
			if _, err := f.park(f.response, 0); err != nil {
				f.t.Fatal(err)
			}
			if err := f.decision(f.key, cardDecisions[0])(); err != nil {
				f.t.Fatal(err)
			}
			targets, err := f.repo.ClaimFanoutWakes(f.t.Context(), 1, time.Minute, 5)
			if err != nil || len(targets) != 1 {
				f.t.Fatalf("claimed wakes = %d, %v", len(targets), err)
			}
			f.admitter, err = agentexecutionapp.NewFanoutWakeAdmitter(claimedWakes{f.repo, targets}, f.admissions,
				slog.New(slog.NewTextHandler(f.logs, nil)))
			if err != nil {
				f.t.Fatal(err)
			}
		}, func(f *turnFixture) error {
			admitted, err := f.admitter.Sweep(f.t.Context())
			if err == nil && admitted == 0 {
				err = agentexecutionapp.ErrFanoutWakeTargetGone
			}
			return err
		}},
	}
	for name, turn := range turns {
		t.Run(name, func(t *testing.T) {
			f := newTurnFixture(t)
			turn.prepare(f)
			deleteErr, turnErr := f.overlapResults("elitea_runtime.execution_interrupts",
				func() error { return answerDeletes["all messages"](f.terminalHarness) }, func() error { return turn.admit(f) })
			if deleteErr != nil || turnErr == nil || strings.Contains(turnErr.Error(), "deadlock") {
				t.Fatalf("delete = %v, turn = %v", deleteErr, turnErr)
			}
			// The wake admitter logs a database error with a fixed reason and
			// tries again later; a deadlock must not reach it.
			if logs := f.logs.String(); strings.Contains(logs, "deferred") {
				t.Fatalf("wake admission = %s", logs)
			}
			f.noAnswer()
		})
	}
}

// A regenerate that is first takes the answer: the approval timeout that
// overlaps it finds the card closed.
func TestARegenerateAndAnApprovalTimeoutThatOverlapBothFinish(t *testing.T) {
	f := newTurnFixture(t)
	key, expire := f.expiredApproval()
	f.exec(`UPDATE p_00000000000000000000000000000001.chat_message_group SET is_streaming = FALSE WHERE uuid = $1::uuid`, f.response)
	timeoutErr, regenerateErr := f.overlapResults("elitea_runtime.unattended_approval_actions", expire, f.regenerate)
	if timeoutErr != nil || regenerateErr != nil {
		t.Fatalf("timeout = %v, regenerate = %v", timeoutErr, regenerateErr)
	}
	if state := f.cardState(f.response, key); state != "CANCELLED" {
		t.Fatalf("card = %s", state)
	}
}

// Two people send at once: one turn is admitted, and the other is refused
// while the first answer streams, as for two sends in sequence.
func TestTwoNewTurnsInOneConversationAreAdmittedOneAtATime(t *testing.T) {
	for _, card := range []string{"open card", "no card"} {
		t.Run(card, func(t *testing.T) {
			f := newTurnFixture(t)
			f.answeredLater()
			if card == "no card" {
				closeOpen(t, f.interruptHarness, f.response, domain.StateCancelled, domain.Closer{ActorUserID: interruptOwner})
			}
			first, second := f.newTurnIDs(), f.newTurnIDs()
			firstErr, secondErr := f.overlapResults("p_00000000000000000000000000000001.chat_conversations",
				func() error { _, err := f.askAgent(first); return err },
				func() error { _, err := f.askModel(second); return err })
			if firstErr != nil || !errors.Is(secondErr, agentexecutionapp.ErrUnsupportedCurrentAgentStart) {
				t.Fatalf("first = %v, second = %v", firstErr, secondErr)
			}
			f.turnsInOrder(first)
			assertPostgresCount(t, t.Context(), f.pool, 0, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group WHERE uuid IN ($1::uuid, $2::uuid)`,
				second.question, second.response)
			// The refused person sends again when the first answer is done.
			f.exec(`UPDATE p_00000000000000000000000000000001.chat_message_group SET is_streaming = FALSE WHERE uuid = $1::uuid`, first.response)
			if _, err := f.askModel(second); err != nil {
				t.Fatal(err)
			}
			f.turnsInOrder(second)
		})
	}
}

// One question sent twice at once is one turn with one run.
func TestAQuestionSentTwiceAtOnceIsOneTurn(t *testing.T) {
	f := newTurnFixture(t)
	f.answeredLater()
	ids := f.newTurnIDs()
	var outcomes [2]executionapp.AdmissionOutcome
	send := func(i int) func() error {
		return func() (err error) { outcomes[i], err = f.askAgent(ids); return err }
	}
	f.overlap("p_00000000000000000000000000000001.chat_conversations", send(0), send(1))
	if !outcomes[0].Created || outcomes[1].Created || outcomes[0].ExecutionID != outcomes[1].ExecutionID {
		t.Fatalf("outcomes = %+v", outcomes)
	}
	f.turnsInOrder(ids)
	assertPostgresCount(t, t.Context(), f.pool, 1, `SELECT count(*) FROM elitea_runtime.execution_jobs WHERE idempotency_key = $1`, ids.question)
}

// A card that is raised after the admission locked the earlier answers has an
// answer the admission does not hold. The admission must not wait for it: its
// holder can wait for the conversation.
func TestANewTurnDoesNotWaitForACardRaisedAfterItsLocks(t *testing.T) {
	f := newTurnFixture(t)
	next := f.newResponse()
	closeOpen(t, f.interruptHarness, f.response, domain.StateCancelled, domain.Closer{ActorUserID: interruptOwner})
	var late string
	admit := func(tx sqlExecutor) error {
		if err := lockEarlierAnswers(t.Context(), tx, objectids.ProjectIDFromTestNumber(1), f.conversation, ""); err != nil {
			return err
		}
		late = f.raise(f.response, "fanout-interrupt-card-v1.json")
		holder, err := f.pool.Begin(t.Context())
		if err != nil {
			return err
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		if _, err := holder.Exec(t.Context(), `SELECT 1 FROM p_00000000000000000000000000000001.chat_message_group WHERE uuid = $1::uuid FOR UPDATE`, f.response); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `SELECT 1 FROM chat_conversations WHERE id = $1::uuid FOR UPDATE`, f.conversation); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `SET LOCAL lock_timeout = '5s'`); err != nil {
			return err
		}
		_, err = supersedeEarlierTurnInterrupts(t.Context(), tx, objectids.ProjectIDFromTestNumber(1), f.conversation, next, interruptAsker)
		return err
	}
	if err := f.repo.projects.WithinProjectTx(t.Context(), objectids.ProjectIDFromTestNumber(1), interruptWriteTx, admit); err != nil {
		t.Fatal(err)
	}
	if state := f.cardState(f.response, late); state != "PENDING" {
		t.Fatalf("late card = %s", state)
	}
	// The next turn closes it.
	f.exec(`UPDATE p_00000000000000000000000000000001.chat_message_group SET is_streaming = FALSE WHERE uuid = $1::uuid`, next)
	if _, err := f.askAgent(f.newTurnIDs()); err != nil {
		t.Fatal(err)
	}
	if state := f.cardState(f.response, late); state != "SUPERSEDED" {
		t.Fatalf("late card after the next turn = %s", state)
	}
}

// A send to the cloud completes in the admission of its continue turn, and its
// event message locks the conversation first.
func TestAHandoffTurnAndAnApprovalTimeoutThatOverlapBothFinish(t *testing.T) {
	f := newTurnFixture(t)
	key, expire := f.expiredApproval()
	f.answeredLater()
	harness := newHandoffHarness(t, f.pool)
	thread := workspacehandoff.Thread{ProjectID: objectids.ProjectIDFromTestNumber(1), ConversationUUID: f.conversation}
	f.exec(`UPDATE p_00000000000000000000000000000001.chat_conversations SET source = 'local_work' WHERE id = $1`, f.conversationID)
	began, err := harness.service.Begin(t.Context(), beginRequest(thread, interruptOwner))
	if err != nil {
		t.Fatal(err)
	}
	continued := handoffContinueFixture{harness: harness, model: f.model, handoffID: began.Handoff.HandoffID,
		epoch: began.Handoff.Epoch, snapshotSHA: harness.publishSnapshot(t, thread, interruptOwner, began.Handoff.Epoch, f.uuid())}
	continued.thread.thread, continued.thread.conversationID = thread, f.conversationID
	f.overlap("elitea_runtime.unattended_approval_actions", expire, func() error {
		_, err := f.admissions.Submit(t.Context(), continued.submit(interruptOwner, continued.snapshotSHA, nil))
		return err
	})
	if state := f.cardState(f.response, key); state != "CANCELLED" {
		t.Fatalf("card = %s", state)
	}
	if view := continued.read(t); view.State != workspacestore.StateCloudRunning {
		t.Fatalf("handoff = %s", view.State)
	}
}

// A regenerate of an answer that a final frame is writing waits for the frame,
// and then resets the finished answer. The settlement of the first run leaves
// the new one alone.
func TestARegenerateAfterAnOverlappingFinalFrameIsAdmitted(t *testing.T) {
	for _, frame := range finalFrames {
		t.Run(frame.name, func(t *testing.T) {
			f := newTurnFixture(t)
			project, settlement := frame.prepare(f.terminalHarness, f.key)
			f.overlap("p_00000000000000000000000000000001.chat_message_group", project, f.regenerate)
			f.inbox(1)
			f.settle(settlement, frame.settlement)
			assertPostgresCount(t, t.Context(), f.pool, 1, `SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group
WHERE uuid = $1::uuid AND is_streaming AND task_id <> $2 AND NOT meta ? 'fanout_parked_v1'`, f.response, f.execution)
			if state := f.cardState(f.response, f.key); state != "SUPERSEDED" && (frame.parked || state != "CANCELLED") {
				t.Fatalf("card = %s", state)
			}
		})
	}
}
