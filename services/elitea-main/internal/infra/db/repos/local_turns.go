package repos

// Desktop local turns (ADR-0029 decision 5c): the execution row in
// elitea_runtime.local_turn_executions (shared/0155), and the commit that
// writes the finished turn into the EXISTING tenant chat and trace projection
// tables — the same rows a cloud turn's admission and finalization write
// (agent_chat.sql InsertCurrentApplicationTurn / FinalizeCurrentAgentFullMessage,
// agent_trace.go's trace rows), so every reader, the changes_since delta
// included (tenant/0144 triggers), sees a local turn like any other.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/localturn"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspacestore"
)

// LocalTurnsRepo implements localturn.Store.
type LocalTurnsRepo struct {
	pool *pgxpool.Pool
}

var _ localturn.Store = (*LocalTurnsRepo)(nil)

func NewLocalTurnsRepo(pool *pgxpool.Pool) *LocalTurnsRepo {
	return &LocalTurnsRepo{pool: pool}
}

type localTurnTarget struct {
	conversationID    objectids.ConversationID
	userParticipantID objectids.ParticipantID
	targetID          objectids.ParticipantID
}

// resolveLocalTurnTarget applies the admission's own rule: the caller must
// be a mapped `user` participant of the conversation, and the answering
// participant must be a mapped `application` (participantID set) or the
// conversation's `dummy` model participant (no participantID).
func resolveLocalTurnTarget(
	ctx context.Context, tx pgx.Tx, schema, conversationUUID string, actorUserID objectids.UserID, participantID objectids.ParticipantID,
) (localTurnTarget, error) {
	var target localTurnTarget
	var targetID *objectids.ParticipantID
	err := tx.QueryRow(ctx, fmt.Sprintf(`
SELECT conversation.id, author.id, answering.id
FROM %[1]s.chat_conversations AS conversation
JOIN %[1]s.chat_participant_mapping AS author_mapping
  ON author_mapping.conversation_id = conversation.id
JOIN %[1]s.chat_participants AS author
  ON author.id = author_mapping.participant_id
 AND author.entity_name = 'user'
 AND author.entity_meta ->> 'id' = ($2::uuid)::text
LEFT JOIN LATERAL (
    SELECT participant.id
    FROM %[1]s.chat_participant_mapping AS mapping
    JOIN %[1]s.chat_participants AS participant ON participant.id = mapping.participant_id
    WHERE mapping.conversation_id = conversation.id
      AND (
          (participant.id = $3::uuid AND participant.entity_name IN ('application', 'dummy'))
          OR ($3::uuid = '00000000-0000-0000-0000-000000000000'::uuid AND participant.entity_name = 'dummy')
      )
    ORDER BY participant.seq
    LIMIT 1
) AS answering ON TRUE
WHERE conversation.id = $1::uuid
ORDER BY author.seq
LIMIT 1`, schema), conversationUUID, actorUserID, participantID).
		Scan(&target.conversationID, &target.userParticipantID, &targetID)
	if errors.Is(err, pgx.ErrNoRows) {
		return localTurnTarget{}, localturn.ErrNotFound
	}
	if err != nil {
		return localTurnTarget{}, fmt.Errorf("local turn: resolve conversation: %w", err)
	}
	if targetID == nil {
		return localTurnTarget{}, localturn.ErrParticipant
	}
	target.targetID = *targetID
	return target, nil
}

// StartLocalTurn opens the execution, or replays the one this caller already
// opened for the same question.
func (r *LocalTurnsRepo) StartLocalTurn(ctx context.Context, record localturn.StartRecord) (localturn.StartedTurn, error) {
	schema, err := tenantSchema(record.ProjectID.String())
	if err != nil {
		return localturn.StartedTurn{}, localturn.ErrInvalid
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return localturn.StartedTurn{}, fmt.Errorf("local turn: begin start: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// The routing and the recall (issue 1888): the floor is read in this
	// transaction, the participant the routing names answers, and a
	// refused routing pays for no recall. The recall runs on this
	// transaction's connection too (withStartTx): a start never holds one
	// connection while it waits for a second.
	record, err = record.Admit(withStartTx(ctx, tx), func() (localturn.ConversationFloor, error) {
		return readLocalTurnFloor(ctx, tx, schema, record.ProjectID, record.ActorUserID, record.ConversationUUID)
	})
	if err != nil {
		return localturn.StartedTurn{}, err
	}
	target, err := resolveLocalTurnTarget(ctx, tx, schema, record.ConversationUUID, record.ActorUserID, record.ParticipantID)
	if err != nil {
		return localturn.StartedTurn{}, err
	}
	// The handoff fence (ADR-0034 decision 7), under the thread's shared
	// lock, so a send cannot begin between this check and the new turn.
	if err := refuseLocalTurnWhileHandedOff(ctx, tx, record.ProjectID, record.ConversationUUID); err != nil {
		return localturn.StartedTurn{}, err
	}
	applicationID, versionID, err := readLocalTurnAgent(ctx, tx, schema, target.conversationID, target.targetID, record.ProjectID)
	if err != nil {
		return localturn.StartedTurn{}, err
	}
	actor := record.ActorUserID.String()
	// Where the agent runs, pinned like its version (ADR-0050 decision 7f).
	executor, err := localTurnExecutor(ctx, tx, schema, target.conversationID, target.targetID)
	if err != nil {
		return localturn.StartedTurn{}, err
	}
	if executor == localturn.ExecutorCloud && applicationID == nil {
		// A cloud agent runs as a child turn of this project's agent; one
		// of another project has no version the child route can admit.
		return localturn.StartedTurn{}, localturn.ErrParticipant
	}
	floor, err := admitLocalTurnFloor(ctx, tx, record, actor, target.targetID)
	if err != nil {
		return localturn.StartedTurn{}, err
	}
	turn := localturn.StartedTurn{Created: true}
	var storedTargets []objectids.ParticipantID
	var storedQuestion *string
	err = tx.QueryRow(ctx, `
INSERT INTO elitea_runtime.local_turn_executions (
    execution_id, project_id, actor_id, token_id, native_client_id, conversation_uuid,
    question_id, response_message_id, target_participant_id, memories_used, expires_at,
    application_id, version_id, executor, floor_question_id, floor_position, floor_targets
) VALUES ($1, $2, $3, $4, $5, $6::uuid, $7::uuid, $8::uuid, $9, $10,
          clock_timestamp() + make_interval(secs => $11), $12, $13, $14, $15::uuid, $16, $17)
ON CONFLICT (project_id, actor_id, question_id) DO NOTHING
RETURNING execution_id, response_message_id::text, target_participant_id, expires_at,
          executor, floor_question_id::text, floor_targets`,
		record.ExecutionID, record.ProjectID, actor, record.TokenID, record.NativeClientID,
		record.ConversationUUID, record.QuestionID, record.ResponseMessageID, target.targetID,
		record.MemoriesUsed, record.TTL.Seconds(), applicationID, versionID,
		executor, floor.questionID, floor.position, floor.targets,
	).Scan(&turn.ExecutionID, &turn.ResponseMessageID, &turn.ParticipantID, &turn.ExpiresAt,
		&turn.Executor, &storedQuestion, &storedTargets)
	created := err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		turn, err = replayLocalTurnStart(ctx, tx, record, actor, target.targetID)
	} else if err == nil {
		turn.FloorTargets = storedTargets
		if storedQuestion != nil {
			turn.FloorQuestionID = *storedQuestion
		}
		// A handed turn takes its hand-off (ADR-0061 decision 3c).
		if floor.hand != nil {
			err = startLocalHand(ctx, tx, floor.hand.HandID, turn.ExecutionID)
		}
	}
	if err != nil {
		return localturn.StartedTurn{}, err
	}
	turn.HandOff = floor.hand
	// The unattended chain (ADR-0045 decision 4), in the start's
	// transaction: a refused continuation starts no turn.
	if created && record.Grant != nil {
		if err := admitLocalTurnChain(ctx, tx, record, turn.ExecutionID); err != nil {
			var limit *unattended.ChainLimitError
			if errors.As(err, &limit) {
				_ = tx.Rollback(ctx)
				if _, endErr := endRunChainTx(context.WithoutCancel(ctx), r.pool,
					record.Grant.ChainRootExecutionID, unattended.EndLimitReached, limit.Limit); endErr != nil {
					return localturn.StartedTurn{}, errors.Join(err, endErr)
				}
			}
			return localturn.StartedTurn{}, err
		}
	}
	chain, found, err := readRunChainLink(ctx, tx, turn.ExecutionID)
	if err != nil {
		return localturn.StartedTurn{}, err
	}
	if found {
		turn.Chain = &chain
	}
	if err := tx.Commit(ctx); err != nil {
		return localturn.StartedTurn{}, fmt.Errorf("local turn: commit start: %w", err)
	}
	return record.Admitted(turn), nil
}

// admitLocalTurnChain starts the chain of a first unattended turn, or adds a
// continuation to the chain the turn continues.
func admitLocalTurnChain(ctx context.Context, tx pgx.Tx, record localturn.StartRecord, executionID string) error {
	grant := record.Grant
	if grant.ChainRootExecutionID == "" {
		return startRunChain(ctx, tx, unattended.ChainStart{
			RootExecutionID: executionID, ProjectID: record.ProjectID, OwnerUserID: record.ActorUserID,
			ConversationUUID: record.ConversationUUID, Origin: unattended.OriginDesktop,
			Grant: grant.Grant, Limits: grant.Limits, BriefState: grant.BriefState,
		})
	}
	_, err := continueRunChain(ctx, tx, unattended.ChainContinue{
		RootExecutionID: grant.ChainRootExecutionID, ExecutionID: executionID, Kind: continueKind(grant.Kind),
		OwnerUserID: record.ActorUserID, GrantID: grant.Grant.GrantID, ProjectID: record.ProjectID,
		ConversationUUID: record.ConversationUUID,
	})
	return err
}

// continueKind is a desktop continuation's stored link kind.
func continueKind(kind string) string {
	if kind == "" {
		return unattended.LinkContinue
	}
	return kind
}

func replayLocalTurnStart(
	ctx context.Context, tx pgx.Tx, record localturn.StartRecord, actor string, targetID objectids.ParticipantID,
) (localturn.StartedTurn, error) {
	var (
		turn           localturn.StartedTurn
		conversation   string
		committed      bool
		expired        bool
		tokenID        string
		nativeClientID string
	)
	var (
		storedTargets  []objectids.ParticipantID
		storedQuestion *string
	)
	err := tx.QueryRow(ctx, `
SELECT execution_id, response_message_id::text, target_participant_id, expires_at,
       conversation_uuid::text, committed_at IS NOT NULL, expires_at <= clock_timestamp(),
       token_id, native_client_id, executor, floor_question_id::text, floor_targets
FROM elitea_runtime.local_turn_executions
WHERE project_id = $1 AND actor_id = $2 AND question_id = $3::uuid
FOR UPDATE`, record.ProjectID, actor, record.QuestionID).
		Scan(&turn.ExecutionID, &turn.ResponseMessageID, &turn.ParticipantID, &turn.ExpiresAt,
			&conversation, &committed, &expired, &tokenID, &nativeClientID,
			&turn.Executor, &storedQuestion, &storedTargets)
	if err != nil {
		return localturn.StartedTurn{}, fmt.Errorf("local turn: read replayed start: %w", err)
	}
	turn.FloorTargets = storedTargets
	if storedQuestion != nil {
		turn.FloorQuestionID = *storedQuestion
	}
	switch {
	// Another device or token of the same user retrying this question is a
	// conflict, not a replay: the turn stays bound to the family that started it.
	case conversation != record.ConversationUUID || turn.ParticipantID != targetID ||
		tokenID != record.TokenID || nativeClientID != record.NativeClientID:
		return localturn.StartedTurn{}, localturn.ErrConflict
	case committed:
		return localturn.StartedTurn{}, localturn.ErrAlreadyCommitted
	case expired:
		return localturn.StartedTurn{}, localturn.ErrExpired
	}
	// The recall is recomputed on every start; keep the count of the one the
	// caller was last given, which is the one its turn uses.
	if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.local_turn_executions SET memories_used = $2 WHERE execution_id = $1`,
		turn.ExecutionID, record.MemoriesUsed); err != nil {
		return localturn.StartedTurn{}, fmt.Errorf("local turn: refresh replayed start: %w", err)
	}
	return turn, nil
}

// CommitLocalTurn writes the finished turn, once per execution.
func (r *LocalTurnsRepo) CommitLocalTurn(ctx context.Context, record localturn.CommitRecord) (localturn.CommittedTurn, error) {
	schema, err := tenantSchema(record.ProjectID.String())
	if err != nil {
		return localturn.CommittedTurn{}, localturn.ErrInvalid
	}
	toolCalls, err := decodeOrderedCurrentAgentToolCalls(record.ToolCalls)
	if err != nil || len(toolCalls) > localturn.MaxToolCalls {
		return localturn.CommittedTurn{}, localturn.ErrInvalid
	}
	thinkingSteps := make([]map[string]any, 0, len(record.ThinkingSteps))
	for _, raw := range record.ThinkingSteps {
		step, err := decodeCurrentAgentJSONObject(raw)
		if err != nil {
			return localturn.CommittedTurn{}, localturn.ErrInvalid
		}
		thinkingSteps = append(thinkingSteps, step)
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return localturn.CommittedTurn{}, fmt.Errorf("local turn: begin commit: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		turn         = localturn.CommittedTurn{ExecutionID: record.ExecutionID}
		questionID   string
		participant  objectids.ParticipantID
		committedAt  *time.Time
		storedDigest []byte
		expired      bool
		credential   localturn.Credential
		executor     string
		floorOf      *string
		floorAt      int
		floorTargets []objectids.ParticipantID
	)
	err = tx.QueryRow(ctx, `
SELECT conversation_uuid::text, question_id::text, response_message_id::text,
       target_participant_id, memories_used, committed_at, commit_digest,
       expires_at <= clock_timestamp(), token_id, native_client_id,
       executor, floor_question_id::text, floor_position, floor_targets
FROM elitea_runtime.local_turn_executions
WHERE execution_id = $1 AND project_id = $2 AND actor_id = $3
FOR UPDATE`, record.ExecutionID, record.ProjectID, record.ActorUserID.String()).
		Scan(&turn.ConversationUUID, &questionID, &turn.ResponseMessageID, &participant,
			&turn.MemoriesUsed, &committedAt, &storedDigest, &expired,
			&credential.TokenID, &credential.NativeClientID,
			&executor, &floorOf, &floorAt, &floorTargets)
	if errors.Is(err, pgx.ErrNoRows) {
		return localturn.CommittedTurn{}, localturn.ErrNotFound
	}
	if err != nil {
		return localturn.CommittedTurn{}, fmt.Errorf("local turn: lock execution: %w", err)
	}
	// Only the credential family that started the turn commits it, a replay
	// included; another one learns no more than another caller would.
	if credential != record.Credential {
		return localturn.CommittedTurn{}, localturn.ErrNotFound
	}
	turn.QuestionMessageID = questionID
	// A later agent of a routed message answers the person's own question
	// (ADR-0050 decision 7c): no question of its own is written.
	laterFloorTurn := floorOf != nil && floorAt > 0
	// A handed turn's question is its hand-off (ADR-0061 decision 3c).
	hand, err := readLocalHandOf(ctx, tx, record.ExecutionID)
	if err != nil {
		return localturn.CommittedTurn{}, err
	}
	// The routed message the turn belongs to, for its consults' records.
	messageQuestion := questionID
	switch {
	case floorOf != nil:
		messageQuestion = *floorOf
	case hand != nil:
		messageQuestion = hand.question
	}
	if laterFloorTurn {
		turn.QuestionMessageID = *floorOf
	}
	if committedAt != nil {
		if !bytes.Equal(storedDigest, record.Digest[:]) {
			return localturn.CommittedTurn{}, localturn.ErrAlreadyCommitted
		}
		turn.CommittedAt = *committedAt
		return turn, nil // a retried commit: the same body, already written
	}
	if expired {
		return localturn.CommittedTurn{}, localturn.ErrExpired
	}
	if err := refuseLocalTurnWhileHandedOff(ctx, tx, record.ProjectID, turn.ConversationUUID); err != nil {
		return localturn.CommittedTurn{}, err
	}
	target, err := resolveLocalTurnTarget(ctx, tx, schema, turn.ConversationUUID, record.ActorUserID, participant)
	if err != nil {
		return localturn.CommittedTurn{}, err
	}

	// Both messages are dated at the COMMIT and after every message already
	// in the conversation: the question first, the answer a millisecond
	// later. Dating them at the turn's start would order them before messages
	// written while the turn ran. The memory next-turn guarantee does not need
	// the old backdating: its "previous turn" boundary reads a local turn's
	// started_at instead of its question's created_at
	// (MemoriesRepo.ResolveCurrentMemoryRecall).
	//
	// created_at is a `timestamp` WITHOUT time zone holding the UTC wall
	// clock (legacy and the web client read it as UTC). The clock is taken
	// AT TIME ZONE 'UTC', and the question's naive value goes back as a
	// `timestamp`, never as a timestamptz: a naive value cast to timestamptz
	// is read in the SESSION time zone, which dated the answer hours before
	// its question on a non-UTC server.
	var (
		questionGroup objectids.MessageID
		questionAt    time.Time
	)
	if laterFloorTurn {
		// The person's question, written by the message's first turn. The
		// answer is dated after every message already in the conversation
		// (the earlier agents' answers), not after the question.
		err = tx.QueryRow(ctx, fmt.Sprintf(`
SELECT question.id, GREATEST(
    clock_timestamp() AT TIME ZONE 'UTC',
    (SELECT max(created_at) FROM %[1]s.chat_message_group WHERE conversation_id = $2))
FROM %[1]s.chat_message_group AS question
WHERE question.id = $1::uuid AND question.conversation_id = $2
  AND question.author_participant_id = $3`, schema),
			*floorOf, target.conversationID, target.userParticipantID,
		).Scan(&questionGroup, &questionAt)
		if errors.Is(err, pgx.ErrNoRows) {
			// The message was removed (a rewind) after the first turn.
			return localturn.CommittedTurn{}, localturn.ErrFloorSuperseded
		}
		if err != nil {
			return localturn.CommittedTurn{}, fmt.Errorf("local turn: read the routed question: %w", err)
		}
	} else if hand != nil {
		questionGroup, questionAt, err = insertLocalHandQuestion(ctx, tx, schema, target, questionID, record.QuestionMeta, hand)
		if err != nil {
			return localturn.CommittedTurn{}, err
		}
	} else {
		// The person's message is addressed to every routed agent; the
		// trigger derives {target} when it is not routed.
		addressed := floorTargets
		if addressed == nil {
			addressed = []objectids.ParticipantID{}
		}
		err = tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %[1]s.chat_message_group
    (id, author_participant_id, conversation_id, sent_to_id, meta, is_streaming, created_at, addressed_to)
VALUES ($1::uuid, $2, $3, $4, $5::jsonb, FALSE, GREATEST(
    clock_timestamp() AT TIME ZONE 'UTC',
    (SELECT max(created_at) + interval '1 millisecond'
     FROM %[1]s.chat_message_group WHERE conversation_id = $3)), $6)
RETURNING id, created_at`, schema),
			questionID, target.userParticipantID, target.conversationID, target.targetID, string(record.QuestionMeta),
			addressed,
		).Scan(&questionGroup, &questionAt)
		if err != nil {
			return localturn.CommittedTurn{}, localTurnWriteError("insert question", err)
		}
		if err := insertLocalTurnText(ctx, tx, schema, questionGroup, record.UserMessage); err != nil {
			return localturn.CommittedTurn{}, err
		}
	}
	// The steering messages the turn took, in order, as a cloud turn's
	// injected ones are stored: user messages at the question's created_at
	// with larger ids, so they read directly after the question. A replayed
	// commit returned above, so they are written once.
	for _, content := range record.SteeringMessages {
		if err := insertLocalTurnSteering(ctx, tx, schema, target, questionAt, turn.ResponseMessageID, content); err != nil {
			return localturn.CommittedTurn{}, err
		}
	}

	// The consults the turn ran (ADR-0061 decision 3e), before its answer.
	if err := writeLocalConsults(ctx, tx, schema, target, executor, questionAt, record.Consults,
		messageQuestion, record.ExecutionID); err != nil {
		return localturn.CommittedTurn{}, err
	}

	// A cloud agent's answer says so (ADR-0050 decision 7f): the desktop
	// relayed it; it never ran with the workspace. `executed_by` stays the
	// desktop's: the answer is still a local turn's (no cloud regenerate or
	// rewind of it), so the executor is a key of its own.
	responseMeta := string(record.ResponseMeta)
	if executor == localturn.ExecutorCloud {
		responseMeta, err = withAgentExecutor(record.ResponseMeta, localturn.ExecutorCloud)
		if err != nil {
			return localturn.CommittedTurn{}, localturn.ErrInvalid
		}
	}
	var responseGroup objectids.MessageID
	err = tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.chat_message_group
    (id, author_participant_id, conversation_id, reply_to_id, meta, is_streaming, created_at, task_id)
VALUES ($1::uuid, $2, $3, $4, $5::jsonb, FALSE, $7::timestamp + interval '1 millisecond', $6)
RETURNING id`, schema),
		turn.ResponseMessageID, target.targetID, target.conversationID, questionGroup,
		responseMeta, record.ExecutionID, questionAt,
	).Scan(&responseGroup)
	if err != nil {
		return localturn.CommittedTurn{}, localTurnWriteError("insert answer", err)
	}
	if record.AssistantMessage != "" {
		if err := insertLocalTurnText(ctx, tx, schema, responseGroup, record.AssistantMessage); err != nil {
			return localturn.CommittedTurn{}, err
		}
	}

	// Tool steps and thinking steps go through the SAME merge and row mapping
	// a worker's partial_message frames go through, so a local turn's trace
	// reads back from listMessageTraces exactly like a cloud turn's.
	if len(toolCalls) > 0 || len(thinkingSteps) > 0 {
		desired, err := mergeCurrentAgentTraceRows(responseGroup, nil, currentAgentTraceDelta{
			toolCalls: toolCalls, thinkingSteps: thinkingSteps,
		})
		if err != nil {
			return localturn.CommittedTurn{}, errors.Join(localturn.ErrInvalid, err)
		}
		if err := reconcileCurrentAgentTraceRows(ctx, pgxExecutor{queryer: tx}, schema, responseGroup, nil, desired); err != nil {
			return localturn.CommittedTurn{}, localTurnWriteError("write trace", err)
		}
	}

	if err := tx.QueryRow(ctx, `
UPDATE elitea_runtime.local_turn_executions
SET committed_at = clock_timestamp(), commit_digest = $2
WHERE execution_id = $1
RETURNING committed_at`, record.ExecutionID, record.Digest[:]).Scan(&turn.CommittedAt); err != nil {
		return localturn.CommittedTurn{}, fmt.Errorf("local turn: mark committed: %w", err)
	}
	// The turn's answered questions in the approval ledger, and the chain's
	// end (ADR-0045 decisions 3 and 4), with the commit.
	if err := recordLocalTurnExchanges(ctx, tx, record, localTurnLedgerScope{
		projectID: record.ProjectID, actorID: record.ActorUserID.String(),
		conversationUUID: turn.ConversationUUID, responseMessageID: turn.ResponseMessageID,
	}); err != nil {
		return localturn.CommittedTurn{}, err
	}
	// The turn's computer calls as ADR-0042 step records (ADR-0047
	// decision 9), with the commit.
	if err := appendLocalTurnSteps(ctx, tx, localTurnStepScope{
		executionID: record.ExecutionID, projectID: record.ProjectID, actorUserID: record.ActorUserID,
		conversationUUID: turn.ConversationUUID, messageID: turn.ResponseMessageID,
	}, toolCalls); err != nil {
		return localturn.CommittedTurn{}, err
	}
	// The device signals of the turn's refused steps (ADR-0058 E9.8b), after
	// the step records, under a savepoint: a signal that cannot be stored
	// never fails the commit. A commit below the signal contract is counted
	// as skipped instead, once it committed.
	skipped := localturn.RunDeviceSignalHook(ctx, tx, localTurnDeviceCommit(record, toolCalls, turn.CommittedAt))
	if err := tx.Commit(ctx); err != nil {
		return localturn.CommittedTurn{}, fmt.Errorf("local turn: commit: %w", err)
	}
	if skipped {
		localturn.CountSignalsSkipped(ctx)
	}
	turn.Created = true
	return turn, nil
}

// localTurnDeviceCommit is the commit as the device signal hook sees it:
// the identifiers, the contract and each tool call's device step (the tool,
// the toolkit, the outcome kind and the bundle id; nothing else of the
// record).
func localTurnDeviceCommit(
	record localturn.CommitRecord, toolCalls []currentAgentToolCall, at time.Time,
) localturn.DeviceCommit {
	commit := localturn.DeviceCommit{
		ProjectID: record.ProjectID, ActorUserID: record.ActorUserID, ExecutionID: record.ExecutionID,
		SignalContract: record.SignalContract, At: at,
	}
	if record.SignalContract < localturn.SignalContractOutcomeKinds {
		return commit
	}
	for _, call := range toolCalls {
		if step, ok := localturn.DeviceStepOf(call.key, call.entry); ok {
			commit.Steps = append(commit.Steps, step)
		}
	}
	return commit
}

// withAgentExecutor answers meta with `agent_executor` set to executor.
func withAgentExecutor(meta []byte, executor string) (string, error) {
	decoded := map[string]any{}
	if err := json.Unmarshal(meta, &decoded); err != nil {
		return "", err
	}
	decoded[localturn.AgentExecutorMetaKey] = executor
	encoded, err := json.Marshal(decoded)
	return string(encoded), err
}

func insertLocalTurnText(ctx context.Context, tx pgx.Tx, schema string, groupID objectids.MessageID, content string) error {
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
WITH item AS (
    INSERT INTO %[1]s.chat_message_items (id, item_type, order_index, meta, message_group_id, created_at)
    VALUES (gen_random_uuid(), 'text_message', 0, '{}'::jsonb, $1, now() AT TIME ZONE 'UTC')
    RETURNING id
)
INSERT INTO %[1]s.chat_messages_text (id, content)
SELECT item.id, $2 FROM item`, schema), groupID, content); err != nil {
		return fmt.Errorf("local turn: insert text: %w", err)
	}
	return nil
}

// insertLocalTurnSteering writes one steering message of a local turn: a user
// message of the question's author to the question's target, dated at the
// question (`questionAt` goes back as a `timestamp`, see the commit), with
// meta.steering naming the answer, and its one text item.
func insertLocalTurnSteering(
	ctx context.Context, tx pgx.Tx, schema string, target localTurnTarget,
	questionAt time.Time, responseMessageID, content string,
) error {
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
WITH steering_group AS (
    INSERT INTO %[1]s.chat_message_group
        (id, author_participant_id, conversation_id, sent_to_id, meta, is_streaming, created_at)
    VALUES (gen_random_uuid(), $1, $2, $3,
            jsonb_build_object('steering', jsonb_build_object(
                'origin', 'local', 'response_message_id', $4::text)),
            FALSE, $5::timestamp)
    RETURNING id
), steering_item AS (
    INSERT INTO %[1]s.chat_message_items (id, item_type, order_index, meta, message_group_id, created_at)
    SELECT gen_random_uuid(), 'text_message', 0, '{}'::jsonb, steering_group.id, now() AT TIME ZONE 'UTC'
    FROM steering_group
    RETURNING id
)
INSERT INTO %[1]s.chat_messages_text (id, content)
SELECT steering_item.id, $6 FROM steering_item`, schema),
		target.userParticipantID, target.conversationID, target.targetID,
		responseMessageID, questionAt, content); err != nil {
		return localTurnWriteError("insert steering message", err)
	}
	return nil
}

// localTurnWriteError maps a unique violation (the question id or the answer
// id already names a message, for example a cloud turn's) to ErrConflict.
func localTurnWriteError(step string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return localturn.ErrConflict
	}
	return fmt.Errorf("local turn: %s: %w", step, err)
}

// readLocalTurnAgent answers the agent version the answering participant is
// mapped to (the version a cloud turn of that participant would run:
// ResolveCurrentApplicationTurn reads the same entity_meta.id and mapping
// entity_settings.version_id), or nil/nil for the model (dummy) participant and
// for an agent of another project (a public catalogue agent): the remote
// toolkit call serves only this project's agents. Start pins the answer on the
// execution row, so the turn keeps the version it started with.
func readLocalTurnAgent(
	ctx context.Context, tx pgx.Tx, schema string, conversationID objectids.ConversationID, participantID objectids.ParticipantID, projectID objectids.ProjectID,
) (*objectids.ApplicationID, *objectids.ApplicationVersionID, error) {
	var (
		applicationID      *objectids.ApplicationID
		versionID          *objectids.ApplicationVersionID
		applicationProject *objectids.ProjectID
	)
	err := tx.QueryRow(ctx, fmt.Sprintf(`
SELECT CASE WHEN participant.entity_meta ->> 'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
            THEN (participant.entity_meta ->> 'id')::uuid END,
       CASE WHEN participant.entity_meta ->> 'project_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
            THEN (participant.entity_meta ->> 'project_id')::uuid END,
       CASE WHEN mapping.entity_settings ->> 'version_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
            THEN (mapping.entity_settings ->> 'version_id')::uuid END
FROM %[1]s.chat_participant_mapping AS mapping
JOIN %[1]s.chat_participants AS participant
  ON participant.id = mapping.participant_id AND participant.entity_name = 'application'
WHERE mapping.conversation_id = $1 AND mapping.participant_id = $2
LIMIT 1`, schema), conversationID, participantID).Scan(&applicationID, &applicationProject, &versionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil // the model participant: no agent version
	}
	if err != nil {
		return nil, nil, fmt.Errorf("local turn: read participant agent: %w", err)
	}
	// The project must be stated and equal, as the cloud admission requires
	// (agent_start.go compares entity_meta.project_id): an id alone could name
	// a catalogue agent that shares its number with one of this project's.
	// An id that is not a GUID reads as no agent.
	if applicationID == nil || versionID == nil || applicationProject == nil || *applicationProject != projectID {
		return nil, nil, nil
	}
	return applicationID, versionID, nil
}

var _ localturn.BindingStore = (*LocalTurnsRepo)(nil)

// ReadLocalTurnBinding answers a started turn's state and the agent version it
// PINNED at start (readLocalTurnAgent). A model turn, or one whose
// participant was an agent of another project, answers 0/0.
func (r *LocalTurnsRepo) ReadLocalTurnBinding(
	ctx context.Context,
	projectID objectids.ProjectID,
	actorUserID objectids.UserID,
	executionID string,
) (localturn.StoredBinding, error) {
	if _, err := tenantSchema(projectID.String()); err != nil {
		return localturn.StoredBinding{}, localturn.ErrInvalid
	}
	var (
		binding       localturn.StoredBinding
		applicationID *objectids.ApplicationID
		versionID     *objectids.ApplicationVersionID
	)
	err := r.pool.QueryRow(ctx, `
SELECT application_id, version_id, committed_at IS NOT NULL, expires_at <= clock_timestamp(),
       token_id, native_client_id, executor
FROM elitea_runtime.local_turn_executions
WHERE execution_id = $1 AND project_id = $2 AND actor_id = $3`,
		executionID, projectID, actorUserID.String()).
		Scan(&applicationID, &versionID, &binding.Committed, &binding.Expired,
			&binding.Credential.TokenID, &binding.Credential.NativeClientID, &binding.Executor)
	if errors.Is(err, pgx.ErrNoRows) {
		return localturn.StoredBinding{}, localturn.ErrNotFound
	}
	if err != nil {
		return localturn.StoredBinding{}, fmt.Errorf("local turn: read binding: %w", err)
	}
	if applicationID != nil && versionID != nil {
		binding.ApplicationID, binding.VersionID = *applicationID, *versionID
	}
	return binding, nil
}

var _ localturn.ConfirmationLedger = (*LocalTurnsRepo)(nil)

// NextConfirmationInterruptID answers the interrupt id the call's next
// confirmation must carry: the one after every confirmation of the same call
// this turn already consumed.
func (r *LocalTurnsRepo) NextConfirmationInterruptID(ctx context.Context, executionID, callDigest string) (string, error) {
	var consumed int
	if err := r.pool.QueryRow(ctx, `
SELECT count(*) FROM elitea_runtime.local_turn_confirmations
WHERE execution_id = $1 AND call_digest = $2`, executionID, callDigest).Scan(&consumed); err != nil {
		return "", fmt.Errorf("local turn: count confirmations: %w", err)
	}
	return localturn.ConfirmationInterruptID(callDigest, consumed), nil
}

// ConsumeConfirmation implements localturn.ConfirmationLedger. The turn's
// row is locked for the decision, so two requests presenting the same id
// cannot both consume it.
func (r *LocalTurnsRepo) ConsumeConfirmation(ctx context.Context, claim localturn.ConfirmationClaim) (localturn.ConfirmationOutcome, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return localturn.ConfirmationOutcome{}, fmt.Errorf("local turn: begin confirmation: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var locked string
	var turn localTurnLedgerScope
	err = tx.QueryRow(ctx, `
SELECT execution_id, project_id, actor_id, conversation_uuid::text, response_message_id::text
FROM elitea_runtime.local_turn_executions WHERE execution_id = $1 FOR UPDATE`,
		claim.ExecutionID).Scan(&locked, &turn.projectID, &turn.actorID, &turn.conversationUUID, &turn.responseMessageID)
	if errors.Is(err, pgx.ErrNoRows) {
		return localturn.ConfirmationOutcome{}, localturn.ErrNotFound
	}
	if err != nil {
		return localturn.ConfirmationOutcome{}, fmt.Errorf("local turn: lock for confirmation: %w", err)
	}
	var (
		storedDigest, storedKey string
		consumed                int
	)
	err = tx.QueryRow(ctx, `
SELECT call_digest, idempotency_key FROM elitea_runtime.local_turn_confirmations
WHERE execution_id = $1 AND interrupt_id = $2`, claim.ExecutionID, claim.InterruptID).Scan(&storedDigest, &storedKey)
	switch {
	case err == nil:
		if storedDigest == claim.CallDigest && storedKey == claim.IdempotencyKey {
			return localturn.ConfirmationOutcome{Accepted: true}, nil // the consuming request, retried
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return localturn.ConfirmationOutcome{}, fmt.Errorf("local turn: read confirmation: %w", err)
	}
	if err := tx.QueryRow(ctx, `
SELECT count(*) FROM elitea_runtime.local_turn_confirmations
WHERE execution_id = $1 AND call_digest = $2`, claim.ExecutionID, claim.CallDigest).Scan(&consumed); err != nil {
		return localturn.ConfirmationOutcome{}, fmt.Errorf("local turn: count confirmations: %w", err)
	}
	next := localturn.ConfirmationInterruptID(claim.CallDigest, consumed)
	if claim.InterruptID != next || !claim.Fresh {
		return localturn.ConfirmationOutcome{NextInterruptID: next}, nil
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.local_turn_confirmations
    (execution_id, interrupt_id, call_digest, sequence, idempotency_key)
VALUES ($1, $2, $3, $4, $5)`,
		claim.ExecutionID, claim.InterruptID, claim.CallDigest, consumed, claim.IdempotencyKey); err != nil {
		return localturn.ConfirmationOutcome{}, fmt.Errorf("local turn: consume confirmation: %w", err)
	}
	// A confirmation the turn's grant answered (ADR-0045): only when the
	// grant answers remote confirmations.
	grantID := ""
	if claim.Source == localturn.SourceGrant {
		chain, found, err := readRunChainLink(ctx, tx, claim.ExecutionID)
		if err != nil {
			return localturn.ConfirmationOutcome{}, err
		}
		if !found || !chain.Grant.RemoteConfirmations || chain.EndState != "" {
			return localturn.ConfirmationOutcome{}, localturn.ErrConfirmationGrantRefused
		}
		grantID = chain.GrantID
	}
	// The approval ledger's decision row, with the consumption (ADR-0041
	// decision 5). The desktop sends a confirmation only for an approval.
	if err := recordLocalTurnDecision(ctx, tx, turn, claim.ExecutionID, claim.InterruptID, claim.Call,
		grantID); err != nil {
		return localturn.ConfirmationOutcome{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return localturn.ConfirmationOutcome{}, fmt.Errorf("local turn: commit confirmation: %w", err)
	}
	return localturn.ConfirmationOutcome{Accepted: true}, nil
}

// refuseLocalTurnWhileHandedOff answers ErrThreadExecutorIsCloud unless the
// desktop owns the thread (state LOCAL, or no handoff row).
func refuseLocalTurnWhileHandedOff(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, conversationUUID string) error {
	state, err := workspaceThreadState(ctx, tx, projectID, conversationUUID)
	if err != nil {
		return err
	}
	if state != workspacestore.StateLocal {
		return localturn.ErrThreadExecutorIsCloud
	}
	return nil
}

// localTurnLedgerScope is the local turn a desktop confirmation belongs to.
type localTurnLedgerScope struct {
	projectID         objectids.ProjectID
	actorID           string
	conversationUUID  string
	responseMessageID string
}

var _ localturn.ConfirmationPauseRecorder = (*LocalTurnsRepo)(nil)

// RecordConfirmationPause writes the pause row of a desktop confirmation the
// server asks for (ADR-0041 decision 5). Asking again for the same id is a
// no-op.
func (r *LocalTurnsRepo) RecordConfirmationPause(
	ctx context.Context, executionID, interruptID string, call localturn.ConfirmationLedgerCall,
) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("local turn: begin confirmation pause: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var turn localTurnLedgerScope
	err = tx.QueryRow(ctx, `
SELECT project_id, actor_id, conversation_uuid::text, response_message_id::text
FROM elitea_runtime.local_turn_executions WHERE execution_id = $1`, executionID).
		Scan(&turn.projectID, &turn.actorID, &turn.conversationUUID, &turn.responseMessageID)
	if errors.Is(err, pgx.ErrNoRows) {
		return localturn.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("local turn: read for confirmation pause: %w", err)
	}
	if err := recordLocalTurnApproval(ctx, tx, turn, executionID, interruptID, approvalPhasePause,
		ApprovalOutcomePaused, call); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("local turn: commit confirmation pause: %w", err)
	}
	return nil
}

func recordLocalTurnApproval(
	ctx context.Context, tx pgx.Tx, turn localTurnLedgerScope, executionID, interruptID, phase, outcome string,
	call localturn.ConfirmationLedgerCall,
) error {
	return recordLocalTurnApprovalEntry(ctx, tx, turn, executionID, interruptID, phase, outcome, call, "")
}

// recordLocalTurnDecision writes a confirmation's decision row: a person's,
// or the grant's when grantID is set.
func recordLocalTurnDecision(
	ctx context.Context, tx pgx.Tx, turn localTurnLedgerScope, executionID, interruptID string,
	call localturn.ConfirmationLedgerCall, grantID string,
) error {
	return recordLocalTurnApprovalEntry(ctx, tx, turn, executionID, interruptID, approvalPhaseDecision,
		ApprovalOutcomeApproved, call, grantID)
}

func recordLocalTurnApprovalEntry(
	ctx context.Context, tx pgx.Tx, turn localTurnLedgerScope, executionID, interruptID, phase, outcome string,
	call localturn.ConfirmationLedgerCall, grantID string,
) error {
	actor, _ := objectids.ParseUserID(turn.actorID)
	digest := ""
	if call.ArgumentsSHA256 != "" {
		digest = "sha256:" + call.ArgumentsSHA256
	}
	entry := approvalEntry{
		ProjectID: turn.projectID, ExecutionID: executionID, ResponseMessageID: turn.responseMessageID,
		ConversationUUID: turn.conversationUUID, InterruptID: interruptID, Path: approvalPathDesktop,
		Phase: phase, Outcome: outcome, TriggerOrigin: "manual",
		Call: approvalCall{GuardrailType: "sensitive_tool", ToolName: call.ToolName, ToolkitName: call.ToolkitName,
			ToolkitType: call.ToolkitType, ArgumentDigest: digest},
	}
	if grantID != "" {
		entry.GrantID, entry.Reason = grantID, unattended.ReasonUnattendedGrant
	}
	if phase == approvalPhaseDecision {
		entry.Action, entry.ActorUserID = "approve", actor
		if call.ToolName == "" {
			// A claim that names no call takes it from the pause row the
			// confirmation answers, when there is one.
			err := tx.QueryRow(ctx, `
SELECT COALESCE(tool_name, ''), COALESCE(toolkit_name, ''), COALESCE(toolkit_type, ''), COALESCE(argument_digest, '')
FROM elitea_runtime.approval_ledger
WHERE execution_id = $1 AND interrupt_id = $2 AND phase = 'pause'`, executionID, interruptID).Scan(
				&entry.Call.ToolName, &entry.Call.ToolkitName, &entry.Call.ToolkitType, &entry.Call.ArgumentDigest)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("local turn: read the confirmation pause: %w", err)
			}
		}
	}
	if _, err := recordApproval(ctx, pgxExecutor{queryer: tx}, entry); err != nil {
		return fmt.Errorf("local turn: record the approval: %w", err)
	}
	return nil
}

// startTxKey carries a local-turn start's transaction to the reads its
// admission makes through other repos (the memory recall, issue 1888).
type startTxKey struct{}

// rowsQuerier is the subset of pgxpool.Pool / pgx.Tx a recall reads with.
type rowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// withStartTx is ctx carrying the start's transaction.
func withStartTx(ctx context.Context, tx pgx.Tx) context.Context {
	return context.WithValue(ctx, startTxKey{}, tx)
}

// startQuerier is the start's transaction when ctx carries one, else pool.
func startQuerier(ctx context.Context, pool rowsQuerier) rowsQuerier {
	if tx, ok := ctx.Value(startTxKey{}).(pgx.Tx); ok && tx != nil {
		return tx
	}
	return pool
}
