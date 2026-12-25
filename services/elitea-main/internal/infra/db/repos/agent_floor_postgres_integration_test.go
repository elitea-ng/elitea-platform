package repos

// The turn-taking engine's SQL against a real PostgreSQL (ADR-0050
// decisions 7c and 7d, issue 1611): an exchange and its queued addressed
// agents, a newer message superseding them, hand_floor queueing and the
// loop guard's stop (system message, skipped turns), and the settle view.
// Requires ELITEA_TEST_DATABASE_URL; every test skips without it.

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"

	"github.com/jackc/pgx/v5"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/turntaking"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

type floorHarness struct {
	*interruptHarness
	floors       *AgentFloorRepository
	conversation string
	agents       [3]objectids.ParticipantID
}

func newFloorHarness(t *testing.T) *floorHarness {
	t.Helper()
	h := newInterruptHarness(t)
	floors, err := NewAgentFloorRepository(h.pool)
	if err != nil {
		t.Fatal(err)
	}
	f := &floorHarness{interruptHarness: h, floors: floors}
	f.conversation = h.conversationID.String()
	if err := h.pool.QueryRow(t.Context(), tq(`
SELECT participant.id FROM p_00000000000000000000000000000001.chat_participants participant
JOIN p_00000000000000000000000000000001.chat_participant_mapping mapping ON mapping.participant_id = participant.id AND mapping.conversation_id = $1
WHERE participant.entity_name = 'application'`), h.conversationID).Scan(&f.agents[0]); err != nil {
		t.Fatal(err)
	}
	for index, name := range []string{"Bo", "Cy"} {
		if err := h.pool.QueryRow(t.Context(), tq(`
WITH participant AS (
  INSERT INTO p_00000000000000000000000000000001.chat_participants (id, entity_name, entity_meta, meta)
  VALUES (gen_random_uuid(), 'application', '{"id": 2}'::jsonb, json_build_object('name', $2::text)) RETURNING id),
mapped AS (
  INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, created_at)
  SELECT $1, id, now() AT TIME ZONE 'UTC' FROM participant)
SELECT id FROM participant`), h.conversationID, name).Scan(&f.agents[index+1]); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *floorHarness) admitExchange(questionID string, first objectids.ParticipantID, queued ...objectids.ParticipantID) {
	f.t.Helper()
	err := pgx.BeginFunc(f.t.Context(), f.pool, func(tx pgx.Tx) error {
		return admitFloor(f.t.Context(), tx, agentexecutionapp.CurrentApplicationTurn{
			ProjectID: objectids.ProjectIDFromTestNumber(1), ConversationUUID: f.conversation, TargetParticipantID: first,
		}, &agentexecutionapp.FloorAdmission{Exchange: &agentexecutionapp.FloorExchange{
			QuestionID: questionID, OwnerUserID: objectids.UserIDFromTestNumber(8), TriggerOrigin: "manual", FirstParticipantID: first, Queued: queued,
		}}, "")
	})
	if err != nil {
		f.t.Fatalf("admit exchange: %v", err)
	}
}

// runOf binds a harness response's execution to the conversation as the
// participant's turn of questionID.
func (f *floorHarness) runOf(participant objectids.ParticipantID, questionID string) string {
	f.t.Helper()
	responseID := f.newResponse()
	executionID := f.executions[responseID]
	f.exec(`UPDATE elitea_runtime.agent_execution_jobs
SET client_stream_id = $2, client_execution_generation = $3, participant_id = $4
WHERE execution_id = $1`, executionID, f.conversation, questionID, participant)
	return executionID
}

func (f *floorHarness) turnStates(questionID string) []string {
	f.t.Helper()
	rows, err := f.pool.Query(f.t.Context(), `
SELECT state || COALESCE(':' || skip_code, '') FROM elitea_runtime.agent_floor_turns
WHERE question_id = $1::uuid ORDER BY position`, questionID)
	if err != nil {
		f.t.Fatal(err)
	}
	states, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		f.t.Fatal(err)
	}
	return states
}

const (
	floorQuestion1 = "11111111-1111-4111-8111-111111111111"
	floorQuestion2 = "22222222-2222-4222-8222-222222222222"
)

func TestAgentFloorExchangeQueuesAndSupersedes(t *testing.T) {
	f := newFloorHarness(t)
	floor, err := f.floors.ConversationFloor(t.Context(), objectids.ProjectIDFromTestNumber(1), f.conversation)
	if err != nil || len(floor.Agents) != 3 || floor.Agents[1].Name != "Bo" || floor.Settings != turntaking.Default {
		t.Fatalf("floor=%+v err=%v", floor, err)
	}
	f.admitExchange(floorQuestion1, f.agents[0], f.agents[1], f.agents[2])
	f.admitExchange(floorQuestion1, f.agents[0], f.agents[1], f.agents[2]) // a replay writes nothing more
	if got := f.turnStates(floorQuestion1); len(got) != 2 || got[0] != "QUEUED" || got[1] != "QUEUED" {
		t.Fatalf("turns = %v", got)
	}
	pending, err := f.floors.PendingFloorTurns(t.Context(), objectids.ProjectIDFromTestNumber(1), f.conversation, "")
	if err != nil || !pending {
		t.Fatalf("pending=%v err=%v", pending, err)
	}
	// Starting a queued turn moves it to STARTED once.
	start := func() error {
		return pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
			return admitFloor(t.Context(), tx, agentexecutionapp.CurrentApplicationTurn{
				ProjectID: objectids.ProjectIDFromTestNumber(1), ConversationUUID: f.conversation, TargetParticipantID: f.agents[1],
			}, &agentexecutionapp.FloorAdmission{
				StartTurnQuestionID: agentexecutionapp.FloorTurnQuestionID(floorQuestion1, 1),
			}, "0123456789abcdef0123456789abcdef")
		})
	}
	if err := start(); err != nil {
		t.Fatal(err)
	}
	if err := start(); !errors.Is(err, agentexecutionapp.ErrFloorTurnNotQueued) {
		t.Fatalf("second start err = %v", err)
	}
	// A newer human message supersedes the QUEUED turn of the earlier one.
	f.admitExchange(floorQuestion2, f.agents[2])
	if got := f.turnStates(floorQuestion1); got[0] != "STARTED" || got[1] != "SKIPPED:superseded" {
		t.Fatalf("turns = %v", got)
	}
}

func TestAgentFloorHandQueuesThenTheGuardStops(t *testing.T) {
	f := newFloorHarness(t)
	f.admitExchange(floorQuestion1, f.agents[0])
	run := storage.HandFloorRun{ProjectID: objectids.ProjectIDFromTestNumber(1), ConversationUUID: f.conversation, ParticipantID: f.agents[0],
		ExecutionID: f.runOf(f.agents[0], floorQuestion1)}
	hand := func(run storage.HandFloorRun, to objectids.ParticipantID) storage.FloorExchangeView {
		var seen storage.FloorExchangeView
		if err := f.floors.HandFloorInExchange(t.Context(), run, func(view storage.FloorExchangeView) (storage.FloorHandWrite, error) {
			seen = view
			decision, err := turntaking.Hand(view.Exchange, run.ParticipantID, []objectids.ParticipantID{to},
				[]objectids.ParticipantID{f.agents[0], f.agents[1], f.agents[2]})
			if err != nil {
				return storage.FloorHandWrite{}, err
			}
			if decision.Stopped != "" {
				return storage.FloorHandWrite{Stop: decision.Stopped, StopText: "Loop guard stopped the exchange."}, nil
			}
			return storage.FloorHandWrite{Queue: decision.Handed, Message: "over to you"}, nil
		}); err != nil {
			t.Fatalf("hand: %v", err)
		}
		return seen
	}
	hand(run, f.agents[1])
	if got := f.turnStates(floorQuestion1); len(got) != 1 || got[0] != "QUEUED" {
		t.Fatalf("turns = %v", got)
	}
	// The settle of the first run answers Bo's queued turn as next.
	view, found, err := f.floors.FloorSettle(t.Context(), run.ExecutionID)
	if err != nil || !found || view.Next == nil || view.Next.ToParticipantID != f.agents[1] ||
		view.Next.FromParticipantID != f.agents[0] || view.Next.Message != "over to you" ||
		view.Next.Cause != turntaking.CauseAgentMention || view.OwnerUserID != objectids.UserIDFromTestNumber(8) {
		t.Fatalf("view=%+v next=%+v found=%v err=%v", view, view.Next, found, err)
	}
	// Bo's turn runs and hands back; Ada hands to Bo again: Bo's third turn
	// passes the two-turns guard and stops the exchange.
	bo := storage.HandFloorRun{ProjectID: objectids.ProjectIDFromTestNumber(1), ConversationUUID: f.conversation, ParticipantID: f.agents[1],
		ExecutionID: f.runOf(f.agents[1], agentexecutionapp.FloorTurnQuestionID(floorQuestion1, 1))}
	f.exec(`UPDATE elitea_runtime.agent_floor_turns SET state = 'STARTED', execution_id = $1 WHERE position = 1`, bo.ExecutionID)
	hand(bo, f.agents[2])
	hand(run, f.agents[1])
	seen := hand(run, f.agents[1])
	if seen.Stopped != "" || len(seen.Exchange.Turns) != 3 {
		t.Fatalf("view before the stop = %+v", seen)
	}
	var stopped *string
	if err := f.pool.QueryRow(t.Context(), `SELECT stopped FROM elitea_runtime.agent_floor_exchanges WHERE question_id = $1::uuid`,
		floorQuestion1).Scan(&stopped); err != nil || stopped == nil || *stopped != turntaking.StopAgentTurns {
		t.Fatalf("stopped=%v err=%v", stopped, err)
	}
	if got := f.turnStates(floorQuestion1); len(got) != 3 || got[1] != "SKIPPED:consecutive_turns" || got[2] != "SKIPPED:consecutive_turns" {
		t.Fatalf("turns = %v", got)
	}
	if messages := f.count(tq(`
SELECT count(*) FROM p_00000000000000000000000000000001.chat_message_group message
JOIN p_00000000000000000000000000000001.chat_participants author ON author.id = message.author_participant_id
WHERE message.conversation_id = $1 AND author.entity_name = 'system' AND author.entity_meta ->> 'kind' = 'turn_taking'`),
		f.conversationID); messages != 1 {
		t.Fatalf("system messages = %d", messages)
	}
	// A run of an older exchange cannot hand.
	f.admitExchange(floorQuestion2, f.agents[2])
	err = f.floors.HandFloorInExchange(context.Background(), run, func(storage.FloorExchangeView) (storage.FloorHandWrite, error) {
		return storage.FloorHandWrite{}, nil
	})
	if !errors.Is(err, storage.ErrContentRejected) {
		t.Fatalf("an older exchange's run handed: %v", err)
	}
}

// Issue 1804: FloorSettle answers a run with no exchange from its pre-check
// (no transaction), still settles a run that has one, and names the agent
// that handed the floor from that one participant's row.
func TestAgentFloorSettlePreCheckAndHandingName(t *testing.T) {
	f := newFloorHarness(t)
	// A run of the conversation that no exchange names, and an unknown run.
	stray := f.runOf(f.agents[1], floorQuestion2)
	if exists, err := f.floorRunHasExchange(stray); err != nil || exists {
		t.Fatalf("pre-check of a run with no exchange: %v %v", exists, err)
	}
	if view, found, err := f.floors.FloorSettle(t.Context(), stray); err != nil || found || view.Next != nil {
		t.Fatalf("settle of a run with no exchange: %+v %v %v", view, found, err)
	}
	if _, found, err := f.floors.FloorSettle(t.Context(), "0123456789abcdef0123456789abcdef"); err != nil || found {
		t.Fatalf("settle of an unknown run: %v %v", found, err)
	}

	f.admitExchange(floorQuestion1, f.agents[0])
	run := storage.HandFloorRun{ProjectID: objectids.ProjectIDFromTestNumber(1), ConversationUUID: f.conversation, ParticipantID: f.agents[0],
		ExecutionID: f.runOf(f.agents[0], floorQuestion1)}
	if exists, err := f.floorRunHasExchange(run.ExecutionID); err != nil || !exists {
		t.Fatalf("pre-check of the exchange's first run: %v %v", exists, err)
	}
	if err := f.floors.HandFloorInExchange(t.Context(), run, func(storage.FloorExchangeView) (storage.FloorHandWrite, error) {
		return storage.FloorHandWrite{Queue: []objectids.ParticipantID{f.agents[2]}, Message: "Cy, over to you"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	// The handing agent's persona name wins over its participant name.
	f.exec(tq(`UPDATE p_00000000000000000000000000000001.chat_participant_mapping SET persona = '{"display_name": "Ada Lead"}'::jsonb
WHERE participant_id = $1`), f.agents[0])
	view, found, err := f.floors.FloorSettle(t.Context(), run.ExecutionID)
	if err != nil || !found || view.Next == nil || view.Next.ToParticipantID != f.agents[2] ||
		view.Next.FromParticipantID != f.agents[0] || view.Next.FromName != "Ada Lead" {
		t.Fatalf("view=%+v next=%+v found=%v err=%v", view, view.Next, found, err)
	}
	// An agent that is not in the conversation has no name.
	name, err := readFloorAgentName(t.Context(), f.pool, objectids.ProjectIDFromTestNumber(1), f.conversation, objectids.ParticipantIDFromTestNumber(999999))
	if err != nil || name != "" {
		t.Fatalf("name of a non-member = %q %v", name, err)
	}
}

func (f *floorHarness) floorRunHasExchange(executionID string) (bool, error) {
	_, exists, err := runHasExchange(f.t.Context(), f.pool, executionID)
	return exists, err
}
