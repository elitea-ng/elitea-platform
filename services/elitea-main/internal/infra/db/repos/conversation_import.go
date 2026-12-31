package repos

// The chat import (importConversation). The request is already validated by
// the handler (conversations.ParseImport): a title, and messages that each have
// a role of `user` or `assistant`, a text and a time. This file writes them.
//
// ONE TRANSACTION. The chat, its two participants and every message are
// written together, or none of them is. The chat is private and belongs to the
// person who imports. Their messages are authored by that person's own
// participant; every `assistant` message by the neutral assistant participant,
// which every chat of this product knows. Nothing of the file chooses an
// author, an id or a permission.
//
// A message is closed history: one text item, no run, no task, no stream, no
// trace and no pending question. Its group meta says only that it was imported.

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/chatauthority"
)

var _ conversations.ConversationImporter = (*ConversationsRepo)(nil)

// conversationImportTimeout bounds one import.
const conversationImportTimeout = 2 * time.Minute

// importBatchSize is how many statements are sent at once.
const importBatchSize = 600

// ImportConversation writes the chat of request for the caller.
func (r *ConversationsRepo) ImportConversation(ctx context.Context, projectID string, request conversations.ImportRequest) (conversations.ImportResult, error) {
	if r.pool == nil {
		return conversations.ImportResult{}, fmt.Errorf("conversation import storage is unavailable")
	}
	s, err := tenantSchema(projectID)
	if err != nil {
		return conversations.ImportResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, conversationImportTimeout)
	defer cancel()
	access, err := chatauthority.Load(ctx, r.pool, projectID)
	if err != nil {
		return conversations.ImportResult{}, err
	}
	if access.Public {
		return conversations.ImportResult{}, conversations.ErrImportNotAllowed
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return conversations.ImportResult{}, fmt.Errorf("conversations: import: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('elitea.sync_cascade', 'conversation', true)`); err != nil {
		return conversations.ImportResult{}, fmt.Errorf("conversations: import: sync cascade: %w", err)
	}
	meta, err := json.Marshal(map[string]any{conversations.ImportMetaKey: true})
	if err != nil {
		return conversations.ImportResult{}, err
	}
	var id objectids.ConversationID
	if err := tx.QueryRow(ctx, fmt.Sprintf(`INSERT INTO %s.chat_conversations
		(id, name, author_id, is_private, meta, source, created_at)
		VALUES (gen_random_uuid(), $1, $2, TRUE, $3::jsonb, 'elitea', now() AT TIME ZONE 'UTC')
		RETURNING id`, s), request.Name, access.ActorID, meta).Scan(&id); err != nil {
		return conversations.ImportResult{}, fmt.Errorf("conversations: import: create: %w", err)
	}
	user, err := addConversationParticipant(ctx, tx, s, id, map[string]any{"entity_name": "user", "entity_meta": map[string]any{"id": access.ActorID}})
	if err != nil {
		return conversations.ImportResult{}, err
	}
	assistant, err := addConversationParticipant(ctx, tx, s, id, map[string]any{"entity_name": "dummy", "entity_meta": map[string]any{}})
	if err != nil {
		return conversations.ImportResult{}, err
	}
	if err := writeImportedMessages(ctx, tx, s, id, user, assistant, request.Messages); err != nil {
		return conversations.ImportResult{}, err
	}
	// The chat starts read for the person who imports it: nothing in it is new to them.
	if err := markForkRead(ctx, tx, s, id, access.ActorID); err != nil {
		return conversations.ImportResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return conversations.ImportResult{}, fmt.Errorf("conversations: import commit: %w", err)
	}
	return conversations.ImportResult{ID: id}, nil
}

// writeImportedMessages writes one group, one item and one text for each message.
func writeImportedMessages(ctx context.Context, tx pgx.Tx, s string, conversation objectids.ConversationID, user, assistant objectids.ParticipantID, messages []conversations.ImportMessage) error {
	meta, err := json.Marshal(map[string]any{conversations.ImportMetaKey: true})
	if err != nil {
		return err
	}
	batch := &pgx.Batch{}
	flush := func() error {
		if batch.Len() == 0 {
			return nil
		}
		results := tx.SendBatch(ctx, batch)
		for range batch.Len() {
			if _, err := results.Exec(); err != nil {
				_ = results.Close()
				return fmt.Errorf("conversations: import: write the messages: %w", err)
			}
		}
		batch = &pgx.Batch{}
		return results.Close()
	}
	for _, message := range messages {
		author := user
		if message.Role == "assistant" {
			author = assistant
		}
		group := objectids.New[objectids.MessageID]()
		item := objectids.New[objectids.ObjectID]()
		batch.Queue(fmt.Sprintf(`INSERT INTO %s.chat_message_group
			(id, author_participant_id, conversation_id, meta, is_streaming, created_at, updated_at, task_id)
			VALUES ($1, $2, $3, $4::jsonb, FALSE, $5, $5, NULL)`, s), group, author, conversation, meta, message.CreatedAt)
		batch.Queue(fmt.Sprintf(`INSERT INTO %s.chat_message_items
			(id, item_type, order_index, meta, created_at, updated_at, message_group_id)
			VALUES ($1, 'text_message', 0, '{}'::jsonb, $2, $2, $3)`, s), item, message.CreatedAt, group)
		batch.Queue(fmt.Sprintf(`INSERT INTO %s.chat_messages_text (id, content) VALUES ($1, $2)`, s), item, message.Text)
		if batch.Len() >= importBatchSize {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}
