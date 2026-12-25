package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// Participant entity names the turn resolver matches on, as literals
// (agent_chat.sql ResolveCurrentApplicationTurn).
const (
	evalApplicationEntityName = "application"
	evalUserEntityName        = "user"
	maxEvalConversationName   = 120
)

// EvalConversationSource marks the conversations a runtime_plane case creates
// (`chat_conversations.source`), beside `mcp` and `pipeline_trigger`. They stay
// in the chat list so a case's transcript can be opened from the scorecard.
const EvalConversationSource = "evaluation"

// EvalCaseTurn is what one read of a case's response message sees.
type EvalCaseTurn struct {
	Settled bool
	// Failed is the projected runtime failure, with its safe message.
	Failed  bool
	Failure string
	// FailureCode is the public failure code stored with it (error_code, for
	// example MODEL_REQUEST_REJECTED); empty when none was stored.
	FailureCode string
	// Paused is a human-approval, authorization or output-limit pause.
	Paused string
	// Text is the assistant's answer.
	Text string
}

// EvalRuntimeStore is the chat-side database access of an evaluation case that
// runs as an agent run (the runtimeplane.Store).
type EvalRuntimeStore struct {
	pool   *pgxpool.Pool
	logger *slog.Logger
}

// NewEvalRuntimeStore builds the store; a nil pool is refused.
func NewEvalRuntimeStore(pool *pgxpool.Pool, logger *slog.Logger) (*EvalRuntimeStore, error) {
	if pool == nil {
		return nil, errors.New("runtimeplane: a database pool is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &EvalRuntimeStore{pool: pool, logger: logger}, nil
}

func evalSchemaOf(projectID objectids.ProjectID) (string, error) {
	return tenantschema.Quote(projectID.String())
}

// PrepareConversation creates the five rows a turn needs, in one transaction
// (as the MCP bridge does): the conversation, the author's participant and its
// mapping, and the agent's participant and its mapping, whose
// `entity_settings.version_id` pins the version the run scores.
func (s *EvalRuntimeStore) PrepareConversation(
	ctx context.Context, projectID objectids.ProjectID, actorUserID objectids.UserID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID, name string,
) (string, objectids.ParticipantID, error) {
	schema, err := evalSchemaOf(projectID)
	if err != nil {
		return "", objectids.ParticipantID{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", objectids.ParticipantID{}, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if runes := []rune(name); len(runes) > maxEvalConversationName {
		name = string(runes[:maxEvalConversationName])
	}
	meta, err := json.Marshal(map[string]any{"conversation_type": EvalConversationSource, "is_hidden": true})
	if err != nil {
		return "", objectids.ParticipantID{}, err
	}
	var conversationID objectids.ConversationID
	var conversationUUID string
	if err := tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.chat_conversations (name, is_private, author_id, meta, source, created_at)
VALUES ($1, TRUE, $2, $3::jsonb, $4, now() AT TIME ZONE 'UTC')
RETURNING id, id::text`, schema), name, actorUserID, string(meta), EvalConversationSource,
	).Scan(&conversationID, &conversationUUID); err != nil {
		return "", objectids.ParticipantID{}, fmt.Errorf("create conversation: %w", err)
	}

	authorMeta, _ := json.Marshal(map[string]any{"id": actorUserID})
	authorID, err := evalFindOrCreateParticipant(ctx, tx, schema, evalUserEntityName, authorMeta)
	if err != nil {
		return "", objectids.ParticipantID{}, err
	}
	if err := evalMapParticipant(ctx, tx, schema, conversationID, authorID, []byte(`{}`)); err != nil {
		return "", objectids.ParticipantID{}, err
	}
	agentMeta, _ := json.Marshal(map[string]any{"id": applicationID, "project_id": projectID})
	agentID, err := evalFindOrCreateParticipant(ctx, tx, schema, evalApplicationEntityName, agentMeta)
	if err != nil {
		return "", objectids.ParticipantID{}, err
	}
	// The version is pinned on the MAPPING, which belongs to this conversation;
	// the participant is shared across conversations.
	settings, _ := json.Marshal(map[string]any{"version_id": versionID})
	if err := evalMapParticipant(ctx, tx, schema, conversationID, agentID, settings); err != nil {
		return "", objectids.ParticipantID{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", objectids.ParticipantID{}, fmt.Errorf("commit: %w", err)
	}
	return conversationUUID, agentID, nil
}

func evalFindOrCreateParticipant(ctx context.Context, tx pgx.Tx, schema, entityName string, entityMeta []byte) (objectids.ParticipantID, error) {
	var id objectids.ParticipantID
	err := tx.QueryRow(ctx, fmt.Sprintf(`
SELECT id FROM %s.chat_participants
WHERE entity_name = $1::text
  AND entity_meta ->> 'id' IS NOT DISTINCT FROM $2::jsonb ->> 'id'
  AND entity_meta ->> 'project_id' IS NOT DISTINCT FROM $2::jsonb ->> 'project_id'
ORDER BY seq
LIMIT 1`, schema), entityName, entityMeta).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return objectids.ParticipantID{}, fmt.Errorf("look up %s participant: %w", entityName, err)
	}
	if err := tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.chat_participants (id, entity_name, entity_meta, meta)
VALUES (gen_random_uuid(), $1, $2::jsonb, '{}'::json)
RETURNING id`, schema), entityName, entityMeta).Scan(&id); err != nil {
		return objectids.ParticipantID{}, fmt.Errorf("create %s participant: %w", entityName, err)
	}
	return id, nil
}

func evalMapParticipant(ctx context.Context, tx pgx.Tx, schema string, conversationID objectids.ConversationID, participantID objectids.ParticipantID, settings []byte) error {
	// ON CONFLICT names the columns, not the constraint: its generated name
	// differs between a ledgered tenant and the bootstrap schema.
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
INSERT INTO %s.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at)
VALUES ($1, $2, $3::jsonb, now() AT TIME ZONE 'UTC')
ON CONFLICT (participant_id, conversation_id) DO NOTHING`, schema),
		conversationID, participantID, settings); err != nil {
		return fmt.Errorf("map participant: %w", err)
	}
	return nil
}

// DiscardConversation removes a conversation whose turn was never admitted,
// guarded on its source and on holding no message group.
func (s *EvalRuntimeStore) DiscardConversation(ctx context.Context, projectID objectids.ProjectID, conversationUUID string) {
	schema, err := evalSchemaOf(projectID)
	if err != nil || conversationUUID == "" {
		return
	}
	if _, err := DiscardUnadmittedConversation(context.WithoutCancel(ctx), s.pool, schema,
		conversationUUID, EvalConversationSource); err != nil {
		s.logger.Warn("evaluation: discard case conversation failed", "conversation_uuid", conversationUUID, "error", err)
	}
}

// ForgetConversation deletes the conversation of a finished code validation
// (issue 4128), through the same statement sequence the retention sweep and a
// person's delete run: its message rows, answers and attachment journal go
// with it. A validation's result (its score, its diagnostics and the id of
// the sandbox execution) is stored on the evaluation result, so the transcript
// is not needed afterwards, and a run of many cases must not leave one
// conversation per case behind. A conversation under a legal hold, or one
// that is held stays (the retention sweep skips it too). A run that is still
// live is cancelled by the deletion, which is what a validation that timed out
// or was cancelled wants; a completed one has nothing left to cancel.
func (s *EvalRuntimeStore) ForgetConversation(ctx context.Context, projectID objectids.ProjectID, conversationUUID string) {
	schema, err := evalSchemaOf(projectID)
	if err != nil || conversationUUID == "" {
		return
	}
	ctx = context.WithoutCancel(ctx)
	var id objectids.ConversationID
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT id FROM %s.chat_conversations WHERE id = $1::uuid AND source = $2`, schema),
		conversationUUID, EvalConversationSource).Scan(&id); err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			s.logger.Warn("evaluation: read the validation conversation failed", "conversation_uuid", conversationUUID, "error", err)
		}
		return
	}
	// The cutoff is a moment after every message the validation can hold, so
	// the age check passes; the legal-hold check still decides.
	if _, _, err := NewConversationsRepo(s.pool).DeleteExpiredConversation(ctx, projectID, id, time.Now().Add(time.Hour)); err != nil {
		s.logger.Warn("evaluation: delete the validation conversation failed", "conversation_uuid", conversationUUID, "error", err)
	}
}

// ReadTurn reads the response message group the way the chat transcript and
// the MCP bridge do: the discriminators are written in the same transaction as
// the terminal state, so a row read after is_streaming clears is final.
func (s *EvalRuntimeStore) ReadTurn(ctx context.Context, projectID objectids.ProjectID, responseMessageID string) (EvalCaseTurn, error) {
	schema, err := evalSchemaOf(projectID)
	if err != nil {
		return EvalCaseTurn{}, err
	}
	var (
		turn                      EvalCaseTurn
		streaming, hitl, auth, ol bool
	)
	err = s.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT response.is_streaming,
       COALESCE(response.meta ->> 'is_error', 'false') = 'true',
       COALESCE(response.meta ->> 'error', ''),
       COALESCE(response.meta ->> 'error_code', ''),
       response.meta ? 'hitl_interrupt',
       response.meta ? 'authorization_requests',
       COALESCE(response.meta -> 'output_limit_reached' = 'true'::jsonb, FALSE),
       COALESCE((
           SELECT string_agg(item_text.content, '' ORDER BY item.order_index, item.seq)
           FROM %[1]s.chat_message_items AS item
           JOIN %[1]s.chat_messages_text AS item_text ON item_text.id = item.id
           WHERE item.message_group_id = response.id
             AND item.item_type = 'text_message'
       ), '')
FROM %[1]s.chat_message_group AS response
WHERE response.id = $1::uuid`, schema), responseMessageID).Scan(
		&streaming, &turn.Failed, &turn.Failure, &turn.FailureCode, &hitl, &auth, &ol, &turn.Text)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// The admission committed the row, so its absence means somebody
			// removed the turn (a cancel deletes an empty response group).
			return EvalCaseTurn{Settled: true, Failed: true, Failure: "the run was cancelled before it answered"}, nil
		}
		return EvalCaseTurn{}, fmt.Errorf("read agent turn: %w", err)
	}
	turn.Settled = !streaming
	switch {
	case hitl && auth:
		turn.Paused = "human approval and tool authorization"
	case hitl:
		turn.Paused = "human approval"
	case auth:
		turn.Paused = "tool authorization"
	case ol:
		turn.Paused = "its output limit"
	}
	return turn, nil
}

// StepCount counts the run's recorded steps that the step limit counts.
func (s *EvalRuntimeStore) StepCount(ctx context.Context, projectID objectids.ProjectID, executionID string) (int, error) {
	var count int
	err := s.pool.QueryRow(ctx, `
SELECT count(*) FROM elitea_runtime.run_steps AS s
WHERE s.run_id = $1 AND EXISTS (SELECT 1 FROM elitea_runtime.run_step_heads h WHERE h.run_id = s.run_id AND h.project_id = $2)
  AND s.kind IN ('model_call', 'tool_call', 'retrieval', 'delegation')`, executionID, projectID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count run steps: %w", err)
	}
	return count, nil
}

// StepsSettled reports whether the run's step record is final: its settlement
// was prepared (anchor_requested_at, shared 0205), so no step is still to
// arrive.
func (s *EvalRuntimeStore) StepsSettled(ctx context.Context, projectID objectids.ProjectID, executionID string) (bool, error) {
	var settled bool
	err := s.pool.QueryRow(ctx, `
SELECT COALESCE(bool_or(anchor_requested_at IS NOT NULL OR anchored_seq > 0), false)
FROM elitea_runtime.run_step_heads WHERE run_id = $1 AND project_id = $2`, executionID, projectID).Scan(&settled)
	if err != nil {
		return false, fmt.Errorf("read run step settlement: %w", err)
	}
	return settled, nil
}
