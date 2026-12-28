package repos

// The whole after-settle loop of a conversation with several agents, with
// scripted agents, on a real PostgreSQL (issue 3931): the floor hook and the
// unattended chain hook run after each settle, as in production, and the
// test reads the order in which the conversation's turns ran.
// Requires ELITEA_TEST_DATABASE_URL; every test skips without it.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runbrief"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattendedchain"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/turntaking"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// floorPausedMeta marks an answer that waits for the person (responsepause).
const floorPausedMeta = `{"hitl_interrupts": [{"id": "x"}]}`

// scriptedReply is what a scripted agent does in one turn.
type scriptedReply struct {
	handTo  string // the agent it hands the floor to, once per name in order
	handSay string
	text    string
	meta    string // extra response meta (a pause, a limit)
	outcome executionapp.SettlementOutcome
}

type floorChatRun struct {
	executionID, responseID string
	participant             objectids.ParticipantID
	request                 agentexecutionapp.CurrentApplicationStartRequest
}

// floorChat plays a conversation: a start is a run, a run is a scripted
// reply, a settle runs both hooks.
type floorChat struct {
	*floorHarness
	names   map[objectids.ParticipantID]string
	ids     map[string]objectids.ParticipantID
	reply   func(agent string, request agentexecutionapp.CurrentApplicationStartRequest) scriptedReply
	goalMet func() bool
	grant   bool
	// chainFirst runs the unattended chain hook before the floor hook.
	chainFirst bool
	floorHook  *agentexecutionapp.FloorSettleHook
	chainHook  *unattendedchain.Hook
	pending    []floorChatRun
	log        []string
	checks     []string // the agent whose settled run the goal check read
	answers    map[string]string
	root       string
	question   string
	started    map[string]bool
}

type floorChatChains struct{ *RunChainsRepository }

func (c floorChatChains) SettleView(ctx context.Context, id string) (unattendedchain.SettleView, bool, error) {
	v, found, err := c.ChainSettleView(ctx, id)
	return unattendedchain.SettleView{
		Chain: v.Chain, Latest: v.Latest, OutputLimitReached: v.OutputLimitReached,
		OutputLimitSequence: v.OutputLimitSequence, StepLimitReached: v.StepLimitReached,
		Paused: v.Paused, IsError: v.IsError, ParticipantID: v.ParticipantID,
		ConditionWait: v.ConditionWait, Cancelled: v.Cancelled,
	}, found, err
}

func (c *floorChat) ContinueText(context.Context, string) string { return unattended.ContinuePrompt }

func (c *floorChat) CheckCloud(ctx context.Context, _, executionID string) (runbrief.Result, bool, error) {
	run, _, err := readFloorRun(ctx, c.pool, executionID)
	if err != nil {
		return runbrief.Result{}, false, err
	}
	c.checks = append(c.checks, c.names[run.participantID])
	if c.goalMet() {
		return runbrief.Result{Outcome: runbrief.OutcomeMet}, true, nil
	}
	return runbrief.Result{Outcome: runbrief.OutcomeNotMet, ContinueText: "Continue: the goal is not met."}, true, nil
}

func (c *floorChat) StartCurrentAdhoc(context.Context, agentexecutionapp.CurrentAdhocStartRequest) (agentexecutionapp.CurrentApplicationStartOutcome, error) {
	return agentexecutionapp.CurrentApplicationStartOutcome{}, fmt.Errorf("no model chat here")
}

func (c *floorChat) ContinueCurrentAgent(context.Context, agentexecutionapp.CurrentContinuationRequest) (agentexecutionapp.CurrentApplicationStartOutcome, error) {
	return agentexecutionapp.CurrentApplicationStartOutcome{}, fmt.Errorf("no output limit here")
}

// StartCurrentApplication writes what the admission writes: the question and
// the answer rows, the binding, the floor and the chain link.
func (c *floorChat) StartCurrentApplication(ctx context.Context, request agentexecutionapp.CurrentApplicationStartRequest) (agentexecutionapp.CurrentApplicationStartOutcome, error) {
	if err := request.Validate(); err != nil {
		return agentexecutionapp.CurrentApplicationStartOutcome{}, err
	}
	if c.started[request.QuestionID] {
		return agentexecutionapp.CurrentApplicationStartOutcome{}, executionapp.ErrIdempotencyConflict
	}
	sum := sha256.Sum256([]byte(c.t.Name() + request.QuestionID))
	run := floorChatRun{executionID: hex.EncodeToString(sum[:16]), responseID: uuid.NewString(),
		participant: request.TargetParticipantID, request: request}
	var admission *agentexecutionapp.FloorAdmission
	author, visibility, cause := "person", "all", "human_message"
	switch {
	case request.FloorTurn != nil:
		admission = &agentexecutionapp.FloorAdmission{StartTurnQuestionID: request.QuestionID}
		if request.FloorTurn.FromParticipantID.Valid() {
			author, visibility, cause = c.names[request.FloorTurn.FromParticipantID], "side", "agent_mention"
		}
	case request.UnattendedContinuation == nil:
		admission = &agentexecutionapp.FloorAdmission{Exchange: &agentexecutionapp.FloorExchange{
			QuestionID: request.QuestionID, OwnerUserID: request.ActorUserID, TriggerOrigin: "manual",
			FirstParticipantID: request.TargetParticipantID,
		}}
	}
	c.seedExecution(run.executionID)
	err := pgx.BeginFunc(ctx, c.pool, func(tx pgx.Tx) error {
		question := request.QuestionID
		if request.FloorTurn != nil && request.FloorTurn.ReplyToQuestionID != "" {
			question = request.FloorTurn.ReplyToQuestionID
		} else if _, err := tx.Exec(ctx, `
WITH g AS (
  INSERT INTO p_00000000000000000000000000000001.chat_message_group (id, author_participant_id, conversation_id, sent_to_id, visibility, cause, meta, created_at)
  VALUES ($1::uuid, COALESCE(NULLIF($2::uuid, '00000000-0000-0000-0000-000000000000'), (
    SELECT p.id FROM p_00000000000000000000000000000001.chat_participants p JOIN p_00000000000000000000000000000001.chat_participant_mapping m ON m.participant_id = p.id
    WHERE m.conversation_id = $3 AND p.entity_name = 'user' AND p.entity_meta ->> 'id' = '00000000-0000-0000-0000-000000000008')),
    $3, $4, $5, $6, '{}', clock_timestamp() AT TIME ZONE 'UTC') RETURNING id)
SELECT id FROM g`, question, c.ids[author], c.conversationID, request.TargetParticipantID, visibility, cause); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.chat_message_group (id, author_participant_id, conversation_id, reply_to_id, visibility, cause, meta, is_streaming, task_id, created_at)
SELECT $1::uuid, $2, $3, (SELECT id FROM p_00000000000000000000000000000001.chat_message_group WHERE id = $4::uuid), $5, $6, '{}', TRUE, $7, clock_timestamp() AT TIME ZONE 'UTC'`,
			run.responseID, run.participant, c.conversationID, question, visibility, cause, run.executionID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.agent_execution_jobs (
    execution_id, generation, capability_id, input_bundle_id, request_entry_id,
    client_stream_id, client_message_id, client_execution_generation, sio_event, participant_id)
VALUES ($1, 1, 'agent.execute.application.v1', $2, 'request', $3, $4, $5, 'chat_predict', $6)`,
			run.executionID, "bundle-"+run.executionID, c.conversation, run.responseID, request.QuestionID, run.participant); err != nil {
			return err
		}
		if err := admitFloor(ctx, tx, agentexecutionapp.CurrentApplicationTurn{
			ProjectID: objectids.ProjectIDFromTestNumber(1), ConversationUUID: c.conversation, TargetParticipantID: run.participant,
		}, admission, run.executionID); err != nil {
			return err
		}
		if next := request.UnattendedContinuation; next != nil {
			_, err := continueRunChain(ctx, tx, unattended.ChainContinue{
				RootExecutionID: next.Chain.RootExecutionID, ExecutionID: run.executionID, Kind: next.Kind,
				OwnerUserID: objectids.UserIDFromTestNumber(8), GrantID: next.Chain.GrantID, ProjectID: objectids.ProjectIDFromTestNumber(1), ConversationUUID: c.conversation,
				ResponseMessageID: run.responseID,
			})
			return err
		}
		if !c.grant || request.FloorTurn != nil {
			return nil
		}
		c.root = run.executionID
		return startRunChain(ctx, tx, unattended.ChainStart{
			RootExecutionID: run.executionID, ProjectID: objectids.ProjectIDFromTestNumber(1), OwnerUserID: objectids.UserIDFromTestNumber(8), ConversationUUID: c.conversation,
			Origin: unattended.OriginCloud, TriggerOrigin: "manual", ResponseMessageID: run.responseID,
			Grant: unattended.Grant{GrantID: uuid.NewString(), ContinueStepLimit: true, GoalCheck: true,
				Start: &unattended.CloudStart{Contract: agentexecutionapp.CloudStartContractApplication, ParticipantID: run.participant}},
			Limits: unattended.Limits{MaxContinuations: 20, Deadline: time.Hour},
		})
	})
	if err != nil {
		return agentexecutionapp.CurrentApplicationStartOutcome{}, err
	}
	c.started[request.QuestionID] = true
	c.log = append(c.log, author+"->"+c.names[run.participant])
	c.pending = append(c.pending, run)
	return agentexecutionapp.CurrentApplicationStartOutcome{ExecutionID: run.executionID, ResponseMessageID: run.responseID, Created: true}, nil
}

func newFloorChat(t *testing.T, grant bool) *floorChat {
	t.Helper()
	f := newFloorHarness(t)
	c := &floorChat{floorHarness: f, grant: grant, names: map[objectids.ParticipantID]string{}, ids: map[string]objectids.ParticipantID{},
		started: map[string]bool{}, answers: map[string]string{}}
	for index, name := range []string{"Scribe", "Scout", "Third"} {
		c.names[f.agents[index]], c.ids[name] = name, f.agents[index]
		f.exec(`UPDATE p_00000000000000000000000000000001.chat_participants SET meta = json_build_object('name', $2::text) WHERE id = $1`, f.agents[index], name)
	}
	chains := NewRunChainsRepository(f.pool)
	var err error
	if c.floorHook, err = agentexecutionapp.NewFloorSettleHook(f.floors, c, chains, nil); err != nil {
		t.Fatal(err)
	}
	c.chainHook = unattendedchain.New(floorChatChains{chains}, c, nil).WithGoals(c).WithFloor(f.floors)
	return c
}

// ask sends the person's message to Scribe and plays the conversation until
// no run is left.
func (c *floorChat) ask() {
	c.t.Helper()
	c.question = uuid.NewString()
	if _, err := c.StartCurrentApplication(c.t.Context(), agentexecutionapp.CurrentApplicationStartRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(8), ConversationUUID: c.conversation, TargetParticipantID: c.ids["Scribe"],
		QuestionID: c.question, UserInput: "Ask Scout for one planet and repeat its answer.",
	}); err != nil {
		c.t.Fatal(err)
	}
	c.play()
}

func (c *floorChat) play() {
	c.t.Helper()
	for turns := 0; len(c.pending) > 0; turns++ {
		if turns > 20 {
			c.t.Fatalf("the conversation does not end: %v", c.log)
		}
		run := c.pending[0]
		c.pending = c.pending[1:]
		agent := c.names[run.participant]
		reply := c.reply(agent, run.request)
		for _, to := range strings.Fields(reply.handTo) {
			c.hand(run, to, reply.handSay)
		}
		c.settle(run, reply)
	}
}

func (c *floorChat) hand(run floorChatRun, to, say string) {
	c.t.Helper()
	if err := c.floors.HandFloorInExchange(c.t.Context(), storage.HandFloorRun{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ConversationUUID: c.conversation, ParticipantID: run.participant, ExecutionID: run.executionID,
	}, func(view storage.FloorExchangeView) (storage.FloorHandWrite, error) {
		result, write := storage.DecideHandFloor(view, run.participant, []objectids.ParticipantID{c.ids[to]}, say)
		if result.Stopped != "" {
			c.log = append(c.log, "loop guard")
		}
		return write, nil
	}); err != nil {
		c.t.Fatalf("hand the floor to %s: %v", to, err)
	}
}

func (c *floorChat) settle(run floorChatRun, reply scriptedReply) {
	c.t.Helper()
	meta := reply.meta
	if meta == "" {
		meta = "{}"
	}
	c.exec(`
WITH g AS (
  UPDATE p_00000000000000000000000000000001.chat_message_group SET is_streaming = FALSE, meta = $2::jsonb WHERE id = $1::uuid RETURNING id),
i AS (
  INSERT INTO p_00000000000000000000000000000001.chat_message_items (id, item_type, order_index, meta, message_group_id, created_at)
  SELECT gen_random_uuid(), 'text_message', 0, '{}', id, now() AT TIME ZONE 'UTC' FROM g RETURNING id)
INSERT INTO p_00000000000000000000000000000001.chat_messages_text (id, content) SELECT id, $3 FROM i`, run.responseID, meta, reply.text)
	c.log = append(c.log, c.names[run.participant]+": "+reply.text)
	c.answers[c.names[run.participant]] = reply.text
	outcome := reply.outcome
	if outcome == "" {
		outcome = executionapp.SettlementSucceeded
	}
	hooks := []func(context.Context, string, executionapp.SettlementOutcome) error{c.floorHook.Settle, c.chainHook.Settle}
	if c.chainFirst {
		slices.Reverse(hooks)
	}
	for _, settle := range hooks {
		if err := settle(c.t.Context(), run.executionID, outcome); err != nil {
			c.t.Fatalf("settle %s: %v (log %v)", c.names[run.participant], err, c.log)
		}
	}
}

func (c *floorChat) wantLog(want ...string) {
	c.t.Helper()
	if !slices.Equal(c.log, want) {
		got, _ := json.MarshalIndent(c.log, "", " ")
		expected, _ := json.MarshalIndent(want, "", " ")
		c.t.Fatalf("the conversation ran as\n%s\nwant\n%s", got, expected)
	}
}

// valScript is what the two agents did in the reproduced chat: Scribe hands
// the floor to Scout; an agent that is told to continue without the answer
// it needs hands the floor over again.
func valScript(agent string, request agentexecutionapp.CurrentApplicationStartRequest) scriptedReply {
	knowsTheAnswer := request.FloorTurn != nil && strings.Contains(fmt.Sprintf("%+v", *request.FloorTurn), "Mars.")
	switch {
	case agent == "Scribe" && knowsTheAnswer:
		return scriptedReply{text: "Scout says: Mars. Ref: VAL-SCOUT"}
	case agent == "Scribe" && request.FloorTurn == nil:
		return scriptedReply{handTo: "Scout", handSay: "Name one planet.", text: "I've asked Scout."}
	case agent == "Scribe":
		return scriptedReply{handTo: "Scout", handSay: "Give your complete answer.", text: "Name one planet. Ref: VAL-SCRIBE"}
	case request.FloorTurn != nil:
		return scriptedReply{text: "Mars. Ref: VAL-SCOUT"}
	}
	return scriptedReply{handTo: "Scribe", handSay: "Give Scout's complete response.", text: "I've asked Scribe. Ref: VAL-SCOUT"}
}

// Issue 3931: an agent that asks one peer and reports gets the floor back
// with the peer's answer. Nothing continues the peer as if it owned the
// person's request, and the loop guard is not reached.
func TestPostgresFloorReturnsToTheAgentThatAskedAPeer(t *testing.T) {
	for _, chainFirst := range []bool{true, false} {
		for _, grant := range []bool{true, false} {
			t.Run(fmt.Sprintf("chainFirst=%v grant=%v", chainFirst, grant), func(t *testing.T) {
				c := newFloorChat(t, grant)
				c.chainFirst = chainFirst
				c.reply = valScript
				c.goalMet = func() bool { return strings.Contains(c.answers["Scribe"], "Mars") }
				c.ask()
				c.wantLog(
					"person->Scribe", "Scribe: I've asked Scout.",
					"Scribe->Scout", "Scout: Mars. Ref: VAL-SCOUT",
					"person->Scribe", "Scribe: Scout says: Mars. Ref: VAL-SCOUT",
				)
				if grant {
					if !slices.Equal(c.checks, []string{"Scribe"}) {
						t.Fatalf("the goal was checked after the turns of %v, want Scribe's last turn only", c.checks)
					}
					if _, end, _ := chainState(t, c.pool, c.root); end != unattended.EndCompleted {
						t.Fatalf("chain end = %q", end)
					}
				}
			})
		}
	}
}

// resume answers the card a run paused on: a new execution that continues
// the same response, outside the chain (a person's decision links none).
func (c *floorChat) resume(paused floorChatRun, reply scriptedReply) {
	c.t.Helper()
	run := paused
	sum := sha256.Sum256([]byte("resume" + paused.executionID))
	run.executionID = hex.EncodeToString(sum[:16])
	c.seedExecution(run.executionID)
	c.exec(`
INSERT INTO elitea_runtime.agent_execution_jobs (
    execution_id, generation, capability_id, input_bundle_id, request_entry_id,
    client_stream_id, client_message_id, client_execution_generation, sio_event, participant_id)
VALUES ($1, 1, 'agent.execute.application.v1', $2, 'request', $3, $4, $5, 'chat_continue_predict', $6)`,
		run.executionID, "bundle-"+run.executionID, c.conversation, run.responseID, uuid.NewString(), run.participant)
	c.exec(`DELETE FROM p_00000000000000000000000000000001.chat_message_items WHERE message_group_id = (SELECT id FROM p_00000000000000000000000000000001.chat_message_group WHERE id = $1::uuid)`, run.responseID)
	c.settle(run, reply)
	c.play()
}

// askingScript: Scribe asks Scout, Scout does scout, and Scribe reports the
// answers it reads.
func askingScript(scout scriptedReply, seen *[]agentexecutionapp.FloorTurn) func(string, agentexecutionapp.CurrentApplicationStartRequest) scriptedReply {
	return func(agent string, request agentexecutionapp.CurrentApplicationStartRequest) scriptedReply {
		if request.FloorTurn != nil {
			*seen = append(*seen, *request.FloorTurn)
		}
		switch {
		case agent == "Scribe" && request.FloorTurn == nil:
			return scriptedReply{handTo: "Scout", handSay: "Name one planet.", text: "I've asked Scout."}
		case agent == "Scout" && request.FloorTurn != nil && !request.FloorTurn.Returned:
			return scout
		case agent == "Third":
			return scriptedReply{text: "Venus."}
		}
		texts := make([]string, 0, len(request.FloorTurn.Answers))
		for _, answer := range request.FloorTurn.Answers {
			texts = append(texts, answer.Name+"="+answer.Text)
		}
		return scriptedReply{text: agent + " got " + strings.Join(texts, " | ")}
	}
}

func (c *floorChat) wantChainEnd(want string) {
	c.t.Helper()
	if _, end, _ := chainState(c.t, c.pool, c.root); end != want {
		c.t.Fatalf("chain end = %q, want %q", end, want)
	}
}

// A peer that fails, or whose run the person stops, ends the exchange:
// nothing is judged, continued or returned.
func TestPostgresFloorDoesNotReturnAfterAFailureOrAStop(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome executionapp.SettlementOutcome
		end     string
		skipped string
	}{
		{"the peer fails", executionapp.SettlementFailed, unattended.EndFailed, "SKIPPED:failed"},
		{"the person stops the run", executionapp.SettlementCancelled, unattended.EndCancelled, "SKIPPED:cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newFloorChat(t, true)
			var seen []agentexecutionapp.FloorTurn
			c.reply = askingScript(scriptedReply{text: "no answer", outcome: tc.outcome}, &seen)
			c.goalMet = func() bool { return false }
			c.ask()
			c.wantLog("person->Scribe", "Scribe: I've asked Scout.", "Scribe->Scout", "Scout: no answer")
			c.wantChainEnd(tc.end)
			if len(c.checks) != 0 {
				t.Fatalf("the goal was checked: %v", c.checks)
			}
			if got := c.turnStates(c.question); !slices.Equal(got, []string{"DONE", tc.skipped}) {
				t.Fatalf("turns = %v", got)
			}
		})
	}
}

// A peer that asks the person something keeps the floor's return waiting:
// once the person has answered and the peer finished, the asking agent gets
// the floor back.
func TestPostgresFloorReturnsAfterThePeerAskedThePerson(t *testing.T) {
	c := newFloorChat(t, true)
	var seen []agentexecutionapp.FloorTurn
	c.reply = askingScript(scriptedReply{text: "Which system?", meta: floorPausedMeta}, &seen)
	c.goalMet = func() bool { return false }
	c.ask()
	c.wantLog("person->Scribe", "Scribe: I've asked Scout.", "Scribe->Scout", "Scout: Which system?")
	c.wantChainEnd(unattended.EndWaiting)
	if got := c.turnStates(c.question); !slices.Equal(got, []string{"DONE", "QUEUED"}) || len(c.checks) != 0 {
		t.Fatalf("turns = %v checks = %v", got, c.checks)
	}
	// The waiting return holds no chain of another start open.
	other := c.runOf(c.ids["Scribe"], uuid.NewString())
	if pending, err := c.floors.PendingFloorTurns(t.Context(), objectids.ProjectIDFromTestNumber(1), c.conversation, other); err != nil || pending {
		t.Fatalf("pending = %v, %v", pending, err)
	}
	var paused floorChatRun
	paused.participant = c.ids["Scout"]
	if err := c.pool.QueryRow(t.Context(), `
SELECT binding.execution_id, binding.client_message_id
FROM elitea_runtime.agent_floor_turns AS turn
JOIN elitea_runtime.agent_execution_jobs AS binding ON binding.execution_id = turn.execution_id
WHERE turn.question_id = $1::uuid AND turn.position = 1`, c.question).Scan(&paused.executionID, &paused.responseID); err != nil {
		t.Fatal(err)
	}
	c.log = nil
	c.resume(paused, scriptedReply{text: "Mars."})
	c.wantLog("Scout: Mars.", "person->Scribe", "Scribe: Scribe got Scout=Mars.")
	if len(c.checks) != 0 {
		t.Fatalf("a run outside the chain was checked: %v", c.checks)
	}
}

// A peer that hands the floor to a third agent gets it back first, then the
// agent that asked the peer does, each with the answers it asked for.
func TestPostgresFloorReturnsTheWayItCame(t *testing.T) {
	c := newFloorChat(t, true)
	var seen []agentexecutionapp.FloorTurn
	c.reply = askingScript(scriptedReply{handTo: "Third", handSay: "You name one.", text: "I've asked Third."}, &seen)
	c.goalMet = func() bool { return strings.Contains(c.answers["Scribe"], "Venus") }
	c.ask()
	c.wantLog(
		"person->Scribe", "Scribe: I've asked Scout.",
		"Scribe->Scout", "Scout: I've asked Third.",
		"Scout->Third", "Third: Venus.",
		"Third->Scout", "Scout: Scout got Third=Venus.",
		"person->Scribe", "Scribe: Scribe got Scout=Scout got Third=Venus.",
	)
	if !slices.Equal(c.checks, []string{"Scribe"}) {
		t.Fatalf("checks = %v", c.checks)
	}
	c.wantChainEnd(unattended.EndCompleted)
	if !seen[0].FloorReturns || !seen[1].FloorReturns || !seen[2].Returned || !seen[3].Returned {
		t.Fatalf("floor turns = %+v", seen)
	}
}

// A peer that hands the floor back itself starts no extra turn and passes no
// guard: its message reaches the asking agent with its answer.
func TestPostgresFloorHandedBackIsTheSameReturn(t *testing.T) {
	c := newFloorChat(t, true)
	var seen []agentexecutionapp.FloorTurn
	c.reply = askingScript(scriptedReply{handTo: "Scribe", handSay: "It is Mars.", text: "I told Scribe."}, &seen)
	c.goalMet = func() bool { return strings.Contains(c.answers["Scribe"], "Mars") }
	c.ask()
	c.wantLog(
		"person->Scribe", "Scribe: I've asked Scout.",
		"Scribe->Scout", "Scout: I told Scribe.",
		"person->Scribe", "Scribe: Scribe got Scout=I told Scribe. | hand-off=Scout: It is Mars.",
	)
	c.wantChainEnd(unattended.EndCompleted)
}

// A goal that is still not met after the floor returned continues the agent
// that owns it, never the peer.
func TestPostgresGoalContinuationGoesToTheAgentThatAsked(t *testing.T) {
	c := newFloorChat(t, true)
	var seen []agentexecutionapp.FloorTurn
	script := askingScript(scriptedReply{text: "Mars."}, &seen)
	c.reply = func(agent string, request agentexecutionapp.CurrentApplicationStartRequest) scriptedReply {
		if request.FloorTurn == nil && request.UnattendedContinuation != nil {
			return scriptedReply{text: "Final: Mars."}
		}
		return script(agent, request)
	}
	c.goalMet = func() bool { return strings.HasPrefix(c.answers["Scribe"], "Final") }
	c.ask()
	c.wantLog(
		"person->Scribe", "Scribe: I've asked Scout.",
		"Scribe->Scout", "Scout: Mars.",
		"person->Scribe", "Scribe: Scribe got Scout=Mars.",
		"person->Scribe", "Scribe: Final: Mars.",
	)
	c.wantChainEnd(unattended.EndCompleted)
}

// An agent that took both its turns cannot hand the floor again: the peer
// would answer with nobody to return to, and the goal check would continue
// the peer, which the person did not ask. The hand-off is refused, and every
// continuation goes to the agent the person asked.
func TestPostgresFloorIsNotHandedWithNoTurnToGetItBack(t *testing.T) {
	for _, chainFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("chainFirst=%v", chainFirst), func(t *testing.T) {
			c := newFloorChat(t, true)
			c.chainFirst = chainFirst
			var seen []agentexecutionapp.FloorTurn
			script := askingScript(scriptedReply{text: "Mars."}, &seen)
			continued := 0
			c.reply = func(agent string, request agentexecutionapp.CurrentApplicationStartRequest) scriptedReply {
				again := scriptedReply{handTo: "Scout Third", handSay: "Name another one.", text: "I ask again."}
				switch {
				case agent == "Scribe" && request.FloorTurn != nil && request.FloorTurn.Returned:
					return again
				case agent == "Scribe" && request.UnattendedContinuation != nil:
					if continued++; continued == 1 {
						return again
					}
					return scriptedReply{text: "Final: Mars."}
				}
				return script(agent, request)
			}
			c.goalMet = func() bool { return strings.HasPrefix(c.answers["Scribe"], "Final") }
			c.ask()
			c.wantLog(
				"person->Scribe", "Scribe: I've asked Scout.",
				"Scribe->Scout", "Scout: Mars.",
				"person->Scribe", "Scribe: I ask again.",
				"person->Scribe", "Scribe: I ask again.",
				"person->Scribe", "Scribe: Final: Mars.",
			)
			if !slices.Equal(c.checks, []string{"Scribe", "Scribe", "Scribe"}) {
				t.Fatalf("checks = %v", c.checks)
			}
			c.wantChainEnd(unattended.EndCompleted)
		})
	}
}

// The turn in which the floor returned writes no question: the real insert
// takes a second answer of the same agent to the person's own question, shown
// to the person and not as side talk.
func TestPostgresFloorReturnAnswersThePersonsQuestionAgain(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	ctx := t.Context()
	commitAnsweredTurnForRegeneration(t, pool, "I've asked Scout.")
	response := uuid.NewString()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := tenant.BindProject(ctx, tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}); err != nil {
			return err
		}
		return insertCurrentApplicationTurn(ctx, sqlcgen.New(tx), "execution-floor-return", agentexecutionapp.CurrentApplicationTurn{
			ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(11), TargetParticipantID: objectids.ParticipantIDFromTestNumber(21), ApplicationID: objectids.ApplicationIDFromTestNumber(31), ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
			ConversationUUID: regenCanvasConversation, QuestionID: uuid.NewString(), QuestionItemID: uuid.NewString(),
			ResponseMessageID: response, QuestionMeta: json.RawMessage(`{}`), UserInput: turntaking.ReturnNote,
			ReplyToQuestionID: regenCanvasQuestion,
		}, objectids.ProjectIDFromTestNumber(1))
	})
	if err != nil {
		t.Fatal(err)
	}
	var question, visibility string
	var answers int
	if err := pool.QueryRow(ctx, `
SELECT question.id::text, answer.visibility,
       (SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group AS other
        WHERE other.reply_to_id = question.id AND other.author_participant_id = answer.author_participant_id)
FROM p_00000000000000000000000000000001.chat_message_group AS answer JOIN p_00000000000000000000000000000001.chat_message_group AS question ON question.id = answer.reply_to_id
WHERE answer.id = $1::uuid`, response).Scan(&question, &visibility, &answers); err != nil {
		t.Fatal(err)
	}
	if question != regenCanvasQuestion || visibility != "all" || answers != 2 {
		t.Fatalf("question=%s visibility=%s answers=%d", question, visibility, answers)
	}
}
