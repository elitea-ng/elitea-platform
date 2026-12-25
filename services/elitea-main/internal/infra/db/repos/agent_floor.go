package repos

// The turn-taking engine's statements (ADR-0050 decisions 7c and 7d, issue
// 1611; shared 0231). This file owns every statement on
// elitea_runtime.agent_floor_exchanges and agent_floor_turns:
//
//   - ConversationFloor: the floor settings and agents of a conversation
//     (agentexecution.FloorStore);
//   - admitFloor: inside the agent admission transaction, a new human
//     message's exchange and queued turns, or the start of a queued turn;
//   - FloorSettle / SkipFloorTurns / PendingFloorTurns: the after-settle
//     hook's store (agentexecution.FloorSettleStore) and the unattended
//     chain hook's gate;
//   - ResolveHandFloorRun / HandFloorInExchange: the hand_floor tool's sink
//     (storage.HandFloorSink).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/turntaking"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// AgentFloorRepository is the PostgreSQL store of the turn-taking engine.
type AgentFloorRepository struct {
	pool *pgxpool.Pool
}

// NewAgentFloorRepository builds the repository.
func NewAgentFloorRepository(pool *pgxpool.Pool) (*AgentFloorRepository, error) {
	if pool == nil {
		return nil, errors.New("agent floor repository requires a pool")
	}
	return &AgentFloorRepository{pool: pool}, nil
}

var (
	_ agentexecutionapp.FloorStore       = (*AgentFloorRepository)(nil)
	_ agentexecutionapp.FloorSettleStore = (*AgentFloorRepository)(nil)
	_ storage.HandFloorSink              = (*AgentFloorRepository)(nil)
)

// floorTurnSystemKind marks the tenant system participant that authors the
// loop guard's message.
const floorTurnSystemKind = "turn_taking"

/* ── the conversation's floor ───────────────────────────────────────────── */

// ConversationFloor reads the conversation's floor settings and its agent
// participants, in participant order. A floor block that does not parse is
// the default floor: a malformed setting never stops a conversation.
func (r *AgentFloorRepository) ConversationFloor(
	ctx context.Context, projectID objectids.ProjectID, conversationUUID string,
) (agentexecutionapp.ConversationFloor, error) {
	return readConversationFloor(ctx, r.pool, projectID, conversationUUID)
}

// floorAgentNameSQL is an agent's name in the conversation: its persona's
// display name, else the participant's own name, else its entity's.
const floorAgentNameSQL = `COALESCE(NULLIF(btrim(mapping.persona ->> 'display_name'), ''),
                NULLIF(btrim(participant.meta ->> 'name'), ''),
                NULLIF(btrim(participant.entity_meta ->> 'name'), ''), '')`

type floorQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func readConversationFloor(
	ctx context.Context, queryer floorQueryer, projectID objectids.ProjectID, conversationUUID string,
) (agentexecutionapp.ConversationFloor, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return agentexecutionapp.ConversationFloor{}, err
	}
	var raw []byte
	err = queryer.QueryRow(ctx, fmt.Sprintf(`SELECT meta -> 'floor' FROM %s.chat_conversations WHERE id = $1::uuid`, schema),
		conversationUUID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return agentexecutionapp.ConversationFloor{Settings: turntaking.Default}, nil
	}
	if err != nil {
		return agentexecutionapp.ConversationFloor{}, fmt.Errorf("agent floor: read the conversation: %w", err)
	}
	floor := agentexecutionapp.ConversationFloor{Settings: turntaking.Default}
	if len(raw) > 0 {
		var decoded any
		if json.Unmarshal(raw, &decoded) == nil {
			if settings, parseErr := turntaking.Parse(decoded); parseErr == nil {
				floor.Settings = settings
			}
		}
	}
	rows, err := queryer.Query(ctx, fmt.Sprintf(`
SELECT participant.id,
       `+floorAgentNameSQL+`,
       COALESCE(NULLIF(btrim(mapping.persona ->> 'role'), ''), '')
FROM %[1]s.chat_conversations AS conversation
JOIN %[1]s.chat_participant_mapping AS mapping ON mapping.conversation_id = conversation.id
JOIN %[1]s.chat_participants AS participant
  ON participant.id = mapping.participant_id AND participant.entity_name = 'application'
WHERE conversation.id = $1::uuid
ORDER BY participant.seq`, schema), conversationUUID)
	if err != nil {
		return agentexecutionapp.ConversationFloor{}, fmt.Errorf("agent floor: read the agents: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var agent agentexecutionapp.FloorAgent
		if err := rows.Scan(&agent.ParticipantID, &agent.Name, &agent.Role); err != nil {
			return agentexecutionapp.ConversationFloor{}, fmt.Errorf("agent floor: scan an agent: %w", err)
		}
		floor.Agents = append(floor.Agents, agent)
	}
	return floor, rows.Err()
}

/* ── admission ──────────────────────────────────────────────────────────── */

// admitFloor writes the turn's turn-taking rows in the admission
// transaction, after the turn: a new human message's exchange (which
// supersedes the QUEUED turns of the conversation's earlier exchanges) and
// its queued addressed agents, or the QUEUED -> STARTED move of the floor
// turn this admission starts.
func admitFloor(
	ctx context.Context, tx pgx.Tx, turn agentexecutionapp.CurrentApplicationTurn,
	floor *agentexecutionapp.FloorAdmission, executionID string,
) error {
	if floor == nil {
		return nil
	}
	if floor.StartTurnQuestionID != "" {
		tag, err := tx.Exec(ctx, `
UPDATE elitea_runtime.agent_floor_turns
SET state = 'STARTED', execution_id = $4, updated_at = clock_timestamp()
WHERE turn_question_id = $1::uuid AND project_id = $2 AND conversation_uuid = $3::uuid
  AND to_participant_id = $5 AND state = 'QUEUED'`,
			floor.StartTurnQuestionID, turn.ProjectID, turn.ConversationUUID, executionID, turn.TargetParticipantID)
		if err != nil {
			return fmt.Errorf("agent floor: start the queued turn: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return agentexecutionapp.ErrFloorTurnNotQueued
		}
		return nil
	}
	exchange := floor.Exchange
	if exchange == nil {
		return nil
	}
	if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.agent_floor_turns
SET state = 'SKIPPED', skip_code = 'superseded', updated_at = clock_timestamp()
WHERE project_id = $1 AND conversation_uuid = $2::uuid AND question_id <> $3::uuid AND state = 'QUEUED'`,
		turn.ProjectID, turn.ConversationUUID, exchange.QuestionID); err != nil {
		return fmt.Errorf("agent floor: supersede the earlier turns: %w", err)
	}
	tag, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.agent_floor_exchanges (
    project_id, conversation_uuid, question_id, owner_user_id, trigger_origin, first_participant_id)
VALUES ($1, $2::uuid, $3::uuid, $4, $5, $6)
ON CONFLICT DO NOTHING`, turn.ProjectID, turn.ConversationUUID, exchange.QuestionID, exchange.OwnerUserID,
		floorTriggerOrigin(exchange.TriggerOrigin), exchange.FirstParticipantID)
	if err != nil {
		return fmt.Errorf("agent floor: write the exchange: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	for index, to := range exchange.Queued {
		position := index + 1
		if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.agent_floor_turns (
    project_id, conversation_uuid, question_id, position, turn_question_id, to_participant_id, cause, state)
VALUES ($1, $2::uuid, $3::uuid, $4, $5::uuid, $6, 'human_message', 'QUEUED')`,
			turn.ProjectID, turn.ConversationUUID, exchange.QuestionID, position,
			agentexecutionapp.FloorTurnQuestionID(exchange.QuestionID, position), to); err != nil {
			return fmt.Errorf("agent floor: queue an addressed agent: %w", err)
		}
	}
	return nil
}

// floorTriggerOrigin is the exchange's stored origin: manual or api.
func floorTriggerOrigin(origin string) string {
	if origin == "api" {
		return origin
	}
	return "manual"
}

/* ── the exchange of a run ──────────────────────────────────────────────── */

// floorRun is what the floor reads of an agent execution.
type floorRun struct {
	projectID        objectids.ProjectID
	participantID    objectids.ParticipantID
	conversationUUID string
	generation       string
	responseID       string
}

func readFloorRun(ctx context.Context, queryer rowQueryer, executionID string) (floorRun, bool, error) {
	var run floorRun
	var participant *objectids.ParticipantID
	var project objectids.ProjectID
	err := queryer.QueryRow(ctx, `
SELECT job.projection_project_id, binding.participant_id, binding.client_stream_id,
       binding.client_execution_generation, binding.client_message_id
FROM elitea_runtime.execution_jobs AS job
JOIN elitea_runtime.agent_execution_jobs AS binding
  ON binding.execution_id = job.execution_id AND binding.generation = job.generation
WHERE job.execution_id = $1 AND job.capability_id = 'agent.execute.application.v1'
ORDER BY job.generation DESC LIMIT 1`, executionID).Scan(
		&project, &participant, &run.conversationUUID, &run.generation, &run.responseID)
	if errors.Is(err, pgx.ErrNoRows) {
		return floorRun{}, false, nil
	}
	if err != nil {
		if undefinedColumnOrTable(err) {
			return floorRun{}, false, nil
		}
		return floorRun{}, false, fmt.Errorf("agent floor: read the run: %w", err)
	}
	if participant == nil || participant.IsZero() || !project.Valid() {
		return floorRun{}, false, nil
	}
	run.projectID, run.participantID = project, *participant
	return run, true, nil
}

// floorExchangeRow is one exchange, locked.
type floorExchangeRow struct {
	questionID    string
	ownerUserID   objectids.UserID
	triggerOrigin string
	first         objectids.ParticipantID
	stopped       string
	newest        bool
}

// resumedRuns adds to runExchangeMatch's runs, for a run that resumes an
// answer (a person decided a card, or a parked fan-out woke), the runs that
// wrote the same answer before it: the resumed run continues their turn. A
// regeneration replaces an answer and an idle compaction writes none: neither
// is part of its exchange.
const resumedRuns = `
    UNION
    SELECT earlier.execution_id
    FROM elitea_runtime.agent_execution_jobs AS self
    JOIN elitea_runtime.agent_execution_jobs AS earlier
      ON earlier.client_message_id = self.client_message_id AND earlier.client_stream_id = self.client_stream_id
    WHERE self.execution_id = $4 AND self.sio_event = 'chat_continue_predict'
      AND NOT EXISTS (SELECT 1 FROM elitea_runtime.execution_jobs AS job
                      WHERE job.execution_id = self.execution_id AND job.idle_compaction)`

// runExchangeMatch selects the exchanges ($1 project, $2 conversation) a
// run ($3 participant, $4 execution) is a turn of: the exchange of its
// question (its first turn), or one with a turn of its execution or of any
// run of its unattended chain. The caller adds more runs ("" or
// resumedRuns), the columns, the order, limit and lock.
const runExchangeMatch = `
WITH runs AS (
    SELECT $4::text AS execution_id
    UNION
    SELECT sibling.execution_id
    FROM elitea_runtime.run_chain_links AS self
    JOIN elitea_runtime.run_chain_links AS sibling ON sibling.root_execution_id = self.root_execution_id
    WHERE self.execution_id = $4%s
), facts AS (
    SELECT binding.execution_id, binding.client_execution_generation AS question, binding.participant_id
    FROM runs
    JOIN elitea_runtime.agent_execution_jobs AS binding ON binding.execution_id = runs.execution_id
    WHERE binding.participant_id = $3
)
SELECT %s
FROM elitea_runtime.agent_floor_exchanges AS e
WHERE e.project_id = $1 AND e.conversation_uuid = $2::uuid
  AND (EXISTS (SELECT 1 FROM facts
               WHERE facts.question = e.question_id::text AND facts.participant_id = e.first_participant_id)
       OR EXISTS (SELECT 1 FROM elitea_runtime.agent_floor_turns AS t
                  JOIN facts ON facts.execution_id = t.execution_id
                  WHERE t.project_id = e.project_id AND t.conversation_uuid = e.conversation_uuid
                    AND t.question_id = e.question_id))`

// lockRunExchange locks the exchange the run is a turn of (runExchangeMatch),
// the newest when several match. A run of an unattended chain is a turn of
// the exchange of any run of its chain: a step-limit or output-limit
// continuation of a turn continues that turn.
func lockRunExchange(ctx context.Context, tx pgx.Tx, run floorRun, executionID, moreRuns string) (floorExchangeRow, bool, error) {
	var row floorExchangeRow
	var stopped *string
	err := tx.QueryRow(ctx, fmt.Sprintf(runExchangeMatch, moreRuns, `e.question_id::text, e.owner_user_id, e.trigger_origin, e.first_participant_id, e.stopped,
       NOT EXISTS (SELECT 1 FROM elitea_runtime.agent_floor_exchanges AS newer
                   WHERE newer.project_id = e.project_id AND newer.conversation_uuid = e.conversation_uuid
                     AND newer.created_at > e.created_at)`)+`
ORDER BY e.created_at DESC
LIMIT 1
FOR UPDATE OF e`, run.projectID, run.conversationUUID, run.participantID, executionID).Scan(
		&row.questionID, &row.ownerUserID, &row.triggerOrigin, &row.first, &stopped, &row.newest)
	if errors.Is(err, pgx.ErrNoRows) {
		return floorExchangeRow{}, false, nil
	}
	if err != nil {
		if undefinedColumnOrTable(err) {
			return floorExchangeRow{}, false, nil
		}
		return floorExchangeRow{}, false, fmt.Errorf("agent floor: lock the exchange: %w", err)
	}
	if stopped != nil {
		row.stopped = *stopped
	}
	return row, true, nil
}

// runHasExchange is FloorSettle's pre-check (issue 1804): one read, with no
// transaction and no lock, of whether the run is an agent turn with a
// participant and any exchange matches it (runExchangeMatch). Most settled
// runs (a conversation with one agent, an ad hoc chat, an index ingest)
// have none and never open the settle transaction. The transaction rechecks
// under the lock, so a stale true costs one empty transaction and a stale
// false cannot happen: the exchange is written in the run's own admission.
func runHasExchange(ctx context.Context, queryer rowQueryer, executionID string) (floorRun, bool, error) {
	run, ok, err := readFloorRun(ctx, queryer, executionID)
	if err != nil || !ok {
		return floorRun{}, false, err
	}
	var exists bool
	err = queryer.QueryRow(ctx, `SELECT EXISTS (`+fmt.Sprintf(runExchangeMatch, resumedRuns, `1`)+`)`,
		run.projectID, run.conversationUUID, run.participantID, executionID).Scan(&exists)
	if err != nil {
		if undefinedColumnOrTable(err) {
			return floorRun{}, false, nil
		}
		return floorRun{}, false, fmt.Errorf("agent floor: find the run's exchange: %w", err)
	}
	return run, exists, nil
}

/* ── after settle ───────────────────────────────────────────────────────── */

// FloorSettle marks a settled run's floor turn DONE and answers what the
// floor hook needs: the exchange, the run's outcome facts, whether another
// turn of the exchange runs, and its next QUEUED turn. It answers false for
// a run that is no turn of an exchange; such a run is told apart by a
// read before any transaction is opened (runHasExchange).
func (r *AgentFloorRepository) FloorSettle(ctx context.Context, executionID string) (agentexecutionapp.FloorSettleView, bool, error) {
	// The run's binding is immutable once admitted, so the pre-check's read
	// of it stands inside the transaction; only the exchange is rechecked.
	run, exists, err := runHasExchange(ctx, r.pool, executionID)
	if err != nil || !exists {
		return agentexecutionapp.FloorSettleView{}, false, err
	}
	var view agentexecutionapp.FloorSettleView
	found := false
	err = pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		view, found = agentexecutionapp.FloorSettleView{}, false
		exchange, ok, err := lockRunExchange(ctx, tx, run, executionID, resumedRuns)
		if err != nil || !ok {
			return err
		}
		found = true
		view.Exchange = agentexecutionapp.FloorExchangeKey{
			ProjectID: run.projectID, ConversationUUID: run.conversationUUID, QuestionID: exchange.questionID,
		}
		view.OwnerUserID, view.TriggerOrigin = exchange.ownerUserID, exchange.triggerOrigin
		view.ParticipantID = run.participantID
		if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.agent_floor_turns SET state = 'DONE', updated_at = clock_timestamp()
WHERE execution_id = $1 AND state = 'STARTED'`, executionID); err != nil {
			return fmt.Errorf("agent floor: finish the turn: %w", err)
		}
		facts, err := readResponseFacts(ctx, tx, run.projectID, run.responseID, executionID)
		if err != nil {
			return err
		}
		view.Paused, view.IsError, view.Cancelled = facts.Paused, facts.IsError, facts.Cancelled
		view.StepLimitReached = facts.StepLimitReached
		view.OutputLimitReached = facts.OutputLimitReached && facts.OutputLimitSequence > 0
		if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.agent_floor_turns
               WHERE project_id = $1 AND conversation_uuid = $2::uuid AND question_id = $3::uuid
                 AND state = 'STARTED')`, run.projectID, run.conversationUUID, exchange.questionID).Scan(&view.Busy); err != nil {
			return fmt.Errorf("agent floor: read the running turns: %w", err)
		}
		if chain, linked, err := readRunChainLink(ctx, tx, executionID); err != nil {
			return err
		} else if linked {
			view.Chain = &chain
		}
		if !exchange.newest || exchange.stopped != "" {
			return nil
		}
		next, ok, err := readNextFloorTurn(ctx, tx, view.Exchange, exchange.first)
		if err != nil || !ok {
			return err
		}
		view.Next = &next
		return nil
	})
	if err != nil {
		return agentexecutionapp.FloorSettleView{}, false, err
	}
	return view, found, nil
}

func readNextFloorTurn(
	ctx context.Context, tx pgx.Tx, key agentexecutionapp.FloorExchangeKey, first objectids.ParticipantID,
) (agentexecutionapp.QueuedFloorTurn, bool, error) {
	var next agentexecutionapp.QueuedFloorTurn
	var from *objectids.ParticipantID
	var message *string
	var to objectids.ParticipantID
	err := tx.QueryRow(ctx, `
SELECT position, turn_question_id::text, to_participant_id, from_participant_id, message, cause
FROM elitea_runtime.agent_floor_turns
WHERE project_id = $1 AND conversation_uuid = $2::uuid AND question_id = $3::uuid AND state = 'QUEUED'
ORDER BY position LIMIT 1`, key.ProjectID, key.ConversationUUID, key.QuestionID).Scan(
		&next.Position, &next.TurnQuestionID, &to, &from, &message, &next.Cause)
	if errors.Is(err, pgx.ErrNoRows) {
		return agentexecutionapp.QueuedFloorTurn{}, false, nil
	}
	if err != nil {
		return agentexecutionapp.QueuedFloorTurn{}, false, fmt.Errorf("agent floor: read the next turn: %w", err)
	}
	next.ToParticipantID = to
	if from != nil {
		next.FromParticipantID = *from
	}
	if message != nil {
		next.Message = *message
	}
	if next.FromParticipantID == next.ToParticipantID {
		if err := readFloorReturn(ctx, tx, key, first, &next); err != nil {
			return agentexecutionapp.QueuedFloorTurn{}, false, err
		}
		return next, true, nil
	}
	if next.FromParticipantID.Valid() {
		if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.agent_floor_turns
               WHERE project_id = $1 AND conversation_uuid = $2::uuid AND question_id = $3::uuid AND state = 'QUEUED'
                 AND from_participant_id = $4 AND to_participant_id = $4)`,
			key.ProjectID, key.ConversationUUID, key.QuestionID, next.FromParticipantID).Scan(&next.FloorReturns); err != nil {
			return agentexecutionapp.QueuedFloorTurn{}, false, fmt.Errorf("agent floor: read the floor's return: %w", err)
		}
		name, err := readFloorAgentName(ctx, tx, key.ProjectID, key.ConversationUUID, next.FromParticipantID)
		if err != nil {
			return agentexecutionapp.QueuedFloorTurn{}, false, err
		}
		next.FromName = name
	}
	return next, true, nil
}

// maxFloorAnswerBytes bounds one peer's answer in the input of the turn the
// floor returns with. The whole answer is in the conversation.
const maxFloorAnswerBytes = 16 * 1024

// floorAnswerCut ends an answer that was cut.
const floorAnswerCut = "\n[cut here: the whole answer is in the conversation above]"

// readFloorReturn completes a return: the answers of the agents next's agent
// handed the floor to, and whom it answers now. The person asked it when it
// is the exchange's first or an addressed agent; otherwise a peer did, and
// its return is side talk with the last peer that answered it.
func readFloorReturn(
	ctx context.Context, tx pgx.Tx, key agentexecutionapp.FloorExchangeKey, first objectids.ParticipantID, next *agentexecutionapp.QueuedFloorTurn,
) error {
	schema, err := tenantSchema(key.ProjectID.String())
	if err != nil {
		return err
	}
	handedBack := next.Message
	next.Returned, next.Message = true, ""
	askedByPerson := next.ToParticipantID == first
	if !askedByPerson {
		if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.agent_floor_turns
               WHERE project_id = $1 AND conversation_uuid = $2::uuid AND question_id = $3::uuid
                 AND to_participant_id = $4 AND cause = 'human_message')`,
			key.ProjectID, key.ConversationUUID, key.QuestionID, next.ToParticipantID).Scan(&askedByPerson); err != nil {
			return fmt.Errorf("agent floor: read who asked: %w", err)
		}
	}
	// A peer's newest answer is its final one: its own return and a
	// continuation of its turn (a later run of the chain) write a later one.
	rows, err := tx.Query(ctx, fmt.Sprintf(`
WITH peers AS (
    SELECT to_participant_id AS id, max(position) AS position
    FROM elitea_runtime.agent_floor_turns
    WHERE project_id = $1 AND conversation_uuid = $2::uuid AND question_id = $3::uuid
      AND from_participant_id = $4 AND to_participant_id <> $4 AND state = 'DONE'
    GROUP BY to_participant_id
), turns AS (
    SELECT peers.id, turn.execution_id
    FROM peers
    JOIN elitea_runtime.agent_floor_turns AS turn ON turn.to_participant_id = peers.id
    WHERE turn.project_id = $1 AND turn.conversation_uuid = $2::uuid AND turn.question_id = $3::uuid
      AND turn.state = 'DONE'
), runs AS (
    SELECT id, execution_id FROM turns
    UNION
    SELECT turns.id, sibling.execution_id
    FROM turns
    JOIN elitea_runtime.run_chain_links AS self ON self.execution_id = turns.execution_id
    JOIN elitea_runtime.run_chain_links AS sibling ON sibling.root_execution_id = self.root_execution_id
), answers AS (
    SELECT DISTINCT ON (runs.id) runs.id, said.content
    FROM runs
    JOIN elitea_runtime.agent_execution_jobs AS binding
      ON binding.execution_id = runs.execution_id AND binding.participant_id = runs.id
    JOIN %[1]s.chat_message_group AS answer ON answer.id = CASE
        WHEN binding.client_message_id ~* '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$' THEN binding.client_message_id::uuid END
    JOIN LATERAL (
        SELECT string_agg(text.content, E'\n' ORDER BY item.order_index, item.seq) AS content
        FROM %[1]s.chat_message_items AS item
        JOIN %[1]s.chat_messages_text AS text ON text.id = item.id
        WHERE item.message_group_id = answer.id
    ) AS said ON said.content <> ''
    ORDER BY runs.id, answer.seq DESC
)
SELECT peers.id, COALESCE(answers.content, '')
FROM peers LEFT JOIN answers ON answers.id = peers.id
ORDER BY peers.position`, schema),
		key.ProjectID, key.ConversationUUID, key.QuestionID, next.ToParticipantID)
	if err != nil {
		return fmt.Errorf("agent floor: read the peers' answers: %w", err)
	}
	type answer struct {
		ID   objectids.ParticipantID
		Text string
	}
	answers, err := pgx.CollectRows(rows, pgx.RowToStructByPos[answer])
	if err != nil {
		return fmt.Errorf("agent floor: read the peers' answers: %w", err)
	}
	next.FromParticipantID = objectids.ParticipantID{}
	for _, peer := range answers {
		name, err := readFloorAgentName(ctx, tx, key.ProjectID, key.ConversationUUID, peer.ID)
		if err != nil {
			return err
		}
		if len(peer.Text) > maxFloorAnswerBytes {
			peer.Text = cutUTF8(peer.Text, maxFloorAnswerBytes) + floorAnswerCut
		}
		next.Answers = append(next.Answers, agentexecutionapp.FloorPeerAnswer{Name: name, Text: peer.Text})
		next.FromParticipantID, next.FromName = peer.ID, name
	}
	if handedBack != turntaking.ReturnNote {
		next.Answers = append(next.Answers, agentexecutionapp.FloorPeerAnswer{Name: "hand-off", Text: handedBack})
	}
	if askedByPerson || next.FromParticipantID.IsZero() {
		next.Cause, next.FromParticipantID, next.FromName = turntaking.CauseHumanMessage, objectids.ParticipantID{}, ""
	}
	return nil
}

// readFloorAgentName is the name readConversationFloor gives one agent of
// the conversation (issue 1804: the next turn names only the agent that
// handed it the floor, so only that participant is joined). An agent that
// left the conversation has no name ("").
func readFloorAgentName(ctx context.Context, queryer rowQueryer, projectID objectids.ProjectID, conversationUUID string, participantID objectids.ParticipantID) (string, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return "", err
	}
	var name string
	err = queryer.QueryRow(ctx, fmt.Sprintf(`
SELECT `+floorAgentNameSQL+`
FROM %[1]s.chat_conversations AS conversation
JOIN %[1]s.chat_participant_mapping AS mapping
  ON mapping.conversation_id = conversation.id AND mapping.participant_id = $2
JOIN %[1]s.chat_participants AS participant
  ON participant.id = mapping.participant_id AND participant.entity_name = 'application'
WHERE conversation.id = $1::uuid
LIMIT 1`, schema), conversationUUID, participantID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("agent floor: read the handing agent: %w", err)
	}
	return name, nil
}

// SkipFloorTurns skips the exchange's QUEUED turns with code.
func (r *AgentFloorRepository) SkipFloorTurns(ctx context.Context, key agentexecutionapp.FloorExchangeKey, code string) error {
	if _, err := r.pool.Exec(ctx, `
UPDATE elitea_runtime.agent_floor_turns
SET state = 'SKIPPED', skip_code = $4, updated_at = clock_timestamp()
WHERE project_id = $1 AND conversation_uuid = $2::uuid AND question_id = $3::uuid AND state = 'QUEUED'`,
		key.ProjectID, key.ConversationUUID, key.QuestionID, code); err != nil {
		return fmt.Errorf("agent floor: skip the queued turns: %w", err)
	}
	return nil
}

// PauseFloorTurns skips the exchange's QUEUED turns while participantID, the
// agent of the settled run, waits for a person, except the floor's returns
// to the agents that wait for it.
func (r *AgentFloorRepository) PauseFloorTurns(ctx context.Context, key agentexecutionapp.FloorExchangeKey, participantID objectids.ParticipantID) error {
	if _, err := r.pool.Exec(ctx, `
UPDATE elitea_runtime.agent_floor_turns
SET state = 'SKIPPED', skip_code = $4, updated_at = clock_timestamp()
WHERE project_id = $1 AND conversation_uuid = $2::uuid AND question_id = $3::uuid AND state = 'QUEUED'
  AND (from_participant_id IS DISTINCT FROM to_participant_id OR to_participant_id = $5)`,
		key.ProjectID, key.ConversationUUID, key.QuestionID, agentexecutionapp.FloorSkipPaused, participantID); err != nil {
		return fmt.Errorf("agent floor: skip the queued turns of a paused exchange: %w", err)
	}
	return nil
}

// PendingFloorTurns reports whether the conversation still owes a floor
// turn other than the settling run's own: a QUEUED turn, or a STARTED turn
// of another execution. The unattended chain hook does not end a chain as
// completed while it does. The after-settle hooks run concurrently, so the
// floor hook may already have moved the next turn QUEUED -> STARTED when
// this runs; counting STARTED turns makes the answer the same either way.
// A return that waits for a paused agent can stay QUEUED for long, so a
// return counts only for a chain that ran a turn of its exchange.
func (r *AgentFloorRepository) PendingFloorTurns(
	ctx context.Context, projectID objectids.ProjectID, conversationUUID, settlingExecutionID string,
) (bool, error) {
	var pending bool
	err := r.pool.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.agent_floor_turns AS owed
               WHERE owed.project_id = $1 AND owed.conversation_uuid = $2::uuid
                 AND (owed.state = 'QUEUED' OR (owed.state = 'STARTED' AND owed.execution_id <> $3))
                 AND (owed.from_participant_id IS DISTINCT FROM owed.to_participant_id OR EXISTS (
                     SELECT 1
                     FROM elitea_runtime.run_chain_links AS self
                     JOIN elitea_runtime.run_chain_links AS sibling ON sibling.root_execution_id = self.root_execution_id
                     LEFT JOIN elitea_runtime.agent_execution_jobs AS binding ON binding.execution_id = sibling.execution_id
                     LEFT JOIN elitea_runtime.agent_floor_turns AS ran ON ran.execution_id = sibling.execution_id
                     WHERE self.execution_id = $3
                       AND (ran.question_id = owed.question_id
                            OR binding.client_execution_generation = owed.question_id::text))))`,
		projectID, conversationUUID, settlingExecutionID).Scan(&pending)
	if err != nil {
		if undefinedColumnOrTable(err) {
			return false, nil
		}
		return false, fmt.Errorf("agent floor: read the pending turns: %w", err)
	}
	return pending, nil
}

/* ── hand_floor ─────────────────────────────────────────────────────────── */

// ResolveHandFloorRun reads the claimed run of a hand_floor call. The
// caller authorized the claim; projectID is the project it resolved.
func (r *AgentFloorRepository) ResolveHandFloorRun(
	ctx context.Context, projectID objectids.ProjectID, executionID string, generation uint64,
) (storage.HandFloorRun, error) {
	if generation == 0 || generation > 1<<63-1 {
		return storage.HandFloorRun{}, storage.ErrContentUnauthorized
	}
	var participant *objectids.ParticipantID
	var stream string
	err := r.pool.QueryRow(ctx, `
SELECT binding.participant_id, binding.client_stream_id
FROM elitea_runtime.execution_jobs AS job
JOIN elitea_runtime.agent_execution_jobs AS binding
  ON binding.execution_id = job.execution_id AND binding.generation = job.generation
WHERE job.execution_id = $1 AND job.generation = $2 AND job.resource_project_id = $3`,
		executionID, int64(generation), projectID).Scan(&participant, &stream)
	if errors.Is(err, pgx.ErrNoRows) {
		return storage.HandFloorRun{}, storage.ErrContentUnauthorized
	}
	if err != nil {
		return storage.HandFloorRun{}, fmt.Errorf("agent floor: read the claimed run: %w", err)
	}
	if participant == nil || participant.IsZero() {
		// A model chat has no floor.
		return storage.HandFloorRun{}, storage.ErrContentRejected
	}
	return storage.HandFloorRun{
		ProjectID: projectID, ExecutionID: executionID, ConversationUUID: stream,
		ParticipantID: *participant,
	}, nil
}

// HandFloorInExchange runs decide on the run's exchange under its row lock
// and applies the write: queue the handed agents, or stop the exchange (the
// stop code on the exchange, the QUEUED turns skipped, the loop guard's
// system message, and the message's unattended chain ended limit_reached).
// A run that is no turn of the conversation's newest exchange is
// ErrContentRejected.
func (r *AgentFloorRepository) HandFloorInExchange(
	ctx context.Context, run storage.HandFloorRun,
	decide func(storage.FloorExchangeView) (storage.FloorHandWrite, error),
) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		source, ok, err := readFloorRun(ctx, tx, run.ExecutionID)
		if err != nil {
			return err
		}
		if !ok || source.projectID != run.ProjectID || source.participantID != run.ParticipantID {
			return storage.ErrContentRejected
		}
		exchange, ok, err := lockRunExchange(ctx, tx, source, run.ExecutionID, "")
		if err != nil {
			return err
		}
		if !ok || !exchange.newest {
			return storage.ErrContentRejected
		}
		floor, err := readConversationFloor(ctx, tx, run.ProjectID, run.ConversationUUID)
		if err != nil {
			return err
		}
		view := storage.FloorExchangeView{
			Exchange: turntaking.Exchange{First: exchange.first}, Agents: floor.Agents, Stopped: exchange.stopped,
		}
		rows, err := tx.Query(ctx, `
SELECT COALESCE(from_participant_id, '00000000-0000-0000-0000-000000000000'::uuid), to_participant_id, state = 'QUEUED'
FROM elitea_runtime.agent_floor_turns
WHERE project_id = $1 AND conversation_uuid = $2::uuid AND question_id = $3::uuid AND state <> 'SKIPPED'
ORDER BY position`, run.ProjectID, run.ConversationUUID, exchange.questionID)
		if err != nil {
			return fmt.Errorf("agent floor: read the exchange's turns: %w", err)
		}
		for rows.Next() {
			var from, to objectids.ParticipantID
			var queued bool
			if err := rows.Scan(&from, &to, &queued); err != nil {
				rows.Close()
				return fmt.Errorf("agent floor: scan a turn: %w", err)
			}
			view.Exchange.Turns = append(view.Exchange.Turns, turntaking.Turn{From: from, To: to})
			if queued && from == to {
				view.Exchange.Owed = append(view.Exchange.Owed, to)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("agent floor: read the exchange's turns: %w", err)
		}
		// The next position follows every turn, a skipped one included.
		position := 0
		if err := tx.QueryRow(ctx, `
SELECT COALESCE(max(position), 0) FROM elitea_runtime.agent_floor_turns
WHERE project_id = $1 AND conversation_uuid = $2::uuid AND question_id = $3::uuid`,
			run.ProjectID, run.ConversationUUID, exchange.questionID).Scan(&position); err != nil {
			return fmt.Errorf("agent floor: read the last position: %w", err)
		}
		write, err := decide(view)
		if err != nil {
			return err
		}
		if write.Stop != "" {
			return stopFloorExchange(ctx, tx, run, exchange.questionID, write)
		}
		queue := func(from, to objectids.ParticipantID, message string) error {
			position++
			if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.agent_floor_turns (
    project_id, conversation_uuid, question_id, position, turn_question_id,
    from_participant_id, to_participant_id, cause, message, state)
VALUES ($1, $2::uuid, $3::uuid, $4, $5::uuid, $6, $7, 'agent_mention', $8, 'QUEUED')`,
				run.ProjectID, run.ConversationUUID, exchange.questionID, position,
				agentexecutionapp.FloorTurnQuestionID(exchange.questionID, position),
				from, to, message); err != nil {
				return fmt.Errorf("agent floor: queue a handed agent: %w", err)
			}
			return nil
		}
		for _, to := range write.Queue {
			if slices.Contains(view.Exchange.Owed, to) {
				if err := addToFloorReturn(ctx, tx, run, exchange.questionID, to, floor.Agents, write.Message); err != nil {
					return err
				}
				continue
			}
			if err := queue(run.ParticipantID, to, write.Message); err != nil {
				return err
			}
		}
		if !write.Return {
			return nil
		}
		// The returns run after the agents just asked, the calling agent's
		// first: the floor goes back the way it came.
		if !slices.Contains(view.Exchange.Owed, run.ParticipantID) {
			if err := queue(run.ParticipantID, run.ParticipantID, turntaking.ReturnNote); err != nil {
				return err
			}
		}
		for _, to := range view.Exchange.Owed {
			position++
			if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.agent_floor_turns SET position = $4, updated_at = clock_timestamp()
WHERE project_id = $1 AND conversation_uuid = $2::uuid AND question_id = $3::uuid AND state = 'QUEUED'
  AND from_participant_id = $5 AND to_participant_id = $5`,
				run.ProjectID, run.ConversationUUID, exchange.questionID, position, to); err != nil {
				return fmt.Errorf("agent floor: move a return behind the handed agents: %w", err)
			}
		}
		return nil
	})
}

// addToFloorReturn keeps what the calling agent said when it handed the
// floor back to an agent the floor returns to anyway: that agent reads it
// with the answers. A text that does not fit is dropped; the reply of the
// calling agent is among the answers.
func addToFloorReturn(
	ctx context.Context, tx pgx.Tx, run storage.HandFloorRun, questionID string, to objectids.ParticipantID,
	agents []agentexecutionapp.FloorAgent, message string,
) error {
	for _, agent := range agents {
		if agent.ParticipantID == run.ParticipantID && agent.Name != "" {
			message = agent.Name + ": " + message
		}
	}
	if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.agent_floor_turns
SET message = CASE WHEN message = $5 THEN $6 ELSE message || E'\n\n' || $6 END, updated_at = clock_timestamp()
WHERE project_id = $1 AND conversation_uuid = $2::uuid AND question_id = $3::uuid AND state = 'QUEUED'
  AND from_participant_id = $4 AND to_participant_id = $4
  AND octet_length(CASE WHEN message = $5 THEN $6 ELSE message || E'\n\n' || $6 END) <= $7`,
		run.ProjectID, run.ConversationUUID, questionID, to, turntaking.ReturnNote,
		cutUTF8(message, turntaking.MaxHandMessageBytes-len("...")), turntaking.MaxHandMessageBytes); err != nil {
		return fmt.Errorf("agent floor: add to the floor's return: %w", err)
	}
	return nil
}

func stopFloorExchange(ctx context.Context, tx pgx.Tx, run storage.HandFloorRun, questionID string, write storage.FloorHandWrite) error {
	if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.agent_floor_exchanges SET stopped = $4, updated_at = clock_timestamp()
WHERE project_id = $1 AND conversation_uuid = $2::uuid AND question_id = $3::uuid AND stopped IS NULL`,
		run.ProjectID, run.ConversationUUID, questionID, write.Stop); err != nil {
		return fmt.Errorf("agent floor: stop the exchange: %w", err)
	}
	if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.agent_floor_turns
SET state = 'SKIPPED', skip_code = $4, updated_at = clock_timestamp()
WHERE project_id = $1 AND conversation_uuid = $2::uuid AND question_id = $3::uuid AND state = 'QUEUED'`,
		run.ProjectID, run.ConversationUUID, questionID, write.Stop); err != nil {
		return fmt.Errorf("agent floor: skip the queued turns: %w", err)
	}
	if err := appendFloorSystemMessage(ctx, tx, run.ProjectID, run.ConversationUUID, write.Stop, write.StopText); err != nil {
		return err
	}
	chain, linked, err := readRunChainLink(ctx, tx, run.ExecutionID)
	if err != nil {
		return err
	}
	if linked && chain.EndState == "" {
		if _, err := endRunChain(ctx, tx, chain.RootExecutionID, unattended.EndLimitReached, write.Stop); err != nil {
			return err
		}
	}
	return nil
}

// appendFloorSystemMessage writes the loop guard's message into the
// conversation, authored by the tenant's turn-taking system participant
// (as appendHandoffEventAt writes a handoff's).
func appendFloorSystemMessage(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, conversationUUID, stopped, text string) error {
	if text == "" {
		return nil
	}
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return err
	}
	var conversationID objectids.ConversationID
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT id FROM %s.chat_conversations WHERE id = $1::uuid`, schema),
		conversationUUID).Scan(&conversationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("agent floor: system message conversation: %w", err)
	}
	var participantID objectids.ParticipantID
	err = tx.QueryRow(ctx, fmt.Sprintf(`
SELECT id FROM %s.chat_participants
WHERE entity_name = 'system' AND entity_meta ->> 'kind' = $1
ORDER BY seq LIMIT 1`, schema), floorTurnSystemKind).Scan(&participantID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.chat_participants (id, entity_name, entity_meta, meta)
VALUES (gen_random_uuid(), 'system', jsonb_build_object('kind', $1::text), '{}'::json)
RETURNING id`, schema), floorTurnSystemKind).Scan(&participantID)
	}
	if err != nil {
		return fmt.Errorf("agent floor: system participant: %w", err)
	}
	meta, _ := json.Marshal(map[string]any{"turn_taking": "stopped", "stopped": stopped})
	var groupID objectids.MessageID
	if err := tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %[1]s.chat_message_group
    (id, author_participant_id, conversation_id, meta, is_streaming, created_at)
VALUES (gen_random_uuid(), $1, $2, $3::jsonb, FALSE, GREATEST(
    clock_timestamp() AT TIME ZONE 'UTC',
    (SELECT max(created_at) + interval '1 millisecond'
     FROM %[1]s.chat_message_group WHERE conversation_id = $2)))
RETURNING id`, schema), participantID, conversationID, string(meta)).Scan(&groupID); err != nil {
		return fmt.Errorf("agent floor: system message: %w", err)
	}
	return insertLocalTurnText(ctx, tx, schema, groupID, text)
}
