package repos

// A provider chat's transcript, in the ordinary tenant chat tables: the
// DeepWiki wiki chat drawer (`source = 'deepwiki'`) and, since issue 3973, the
// Inventory Ask panel (`source = 'inventory'`).
//
// It satisfies `internal/domain/providerchat.Store`, whose types live in their
// own package because this one is imported by the facades' dependencies — see
// that package's doc comment for the cycle it avoids.
//
// NO MIGRATION. migrations/tenant/0123 already declares every column this
// file writes: `chat_conversations.source`, `chat_participants.entity_name`,
// `chat_message_group.task_id`. A provider chat is an ordinary conversation
// with two distinguishing marks — its `source` and a `toolkit` participant —
// and both are values, not schema.
//
// # WHY THE STATEMENTS INTERPOLATE THE SCHEMA
//
// `p_%d` is built from an int64 that the facade route already validated as a
// project id (providerhost/facade.ValidProjectID) and that `tenantschema`
// quotes as an identifier here again. No caller-supplied text reaches these
// statements; a value that is not a project id yields a schema that cannot
// exist, so the statement fails closed rather than reading another tenant.
//
// # WHY EVERY PREDICATE CARRIES author_id, source AND THE TOOLKIT
//
// The conversation key comes from the browser. It is opaque and unguessable,
// but "unguessable" is not an authorisation rule — so every statement that
// resolves one also requires the row to belong to the caller, to the same
// feature (`source`) and to the same toolkit. The worst a caller can do with
// somebody else's key, or with a key from another toolkit, is fail to match
// it and open a conversation of their own. Another PROJECT's key cannot even
// be looked up: the schema is the project.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/providerchat"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/entitylimits"
)

// providerChatParticipantEntity is the `entity_name` the toolkit takes part
// under — what a session list filters by (`?entity_name=toolkit`), so a
// constant rather than a literal in several statements.
const providerChatParticipantEntity = providerchat.ParticipantEntity

// providerChatConversationName bounds the name derived from the first
// question. `chat_conversations.name` is an unbounded varchar, but the chat
// list renders it in one line and the support assistant already refuses more
// than this.
const providerChatConversationName = entitylimits.MaxNameLength

// ProviderChatRepo writes provider chat transcripts (DeepWiki, Inventory).
type ProviderChatRepo struct {
	pool *pgxpool.Pool
}

// NewProviderChatRepo builds the repository, refusing one with no pool rather
// than returning a value whose every method answers an error.
func NewProviderChatRepo(pool *pgxpool.Pool) (*ProviderChatRepo, error) {
	if pool == nil {
		return nil, errors.New("provider chat history: a database pool is required")
	}
	return &ProviderChatRepo{pool: pool}, nil
}

// RecordQuestion opens or resumes the caller's conversation and appends the
// question, in ONE transaction.
//
// The whole turn is one transaction because a conversation with no question,
// or a question whose participants were never mapped, is a row the drawer
// renders as an empty chat it cannot explain. Either the turn is there or the
// conversation was never opened.
func (r *ProviderChatRepo) RecordQuestion(ctx context.Context, question providerchat.Question) error {
	schema, err := tenantschema.Quote(question.ProjectID.String())
	if err != nil {
		return fmt.Errorf("provider chat history: project %s: %w", question.ProjectID, err)
	}
	if question.Source == "" || question.ChatKey == "" || question.InvocationID == "" ||
		!question.UserID.Valid() || !question.ToolkitID.Valid() {
		return errors.New("provider chat history: a source, a conversation key, a toolkit, an invocation and a caller are required")
	}

	question.ToolkitName = r.toolkitName(ctx, schema, question)

	transaction, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("provider chat history: begin: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()

	// The lock serialises the whole turn against a second one for the SAME
	// conversation. Two questions asked at once would otherwise both miss the
	// conversation lookup and open two conversations under one key.
	if _, err := transaction.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`,
		providerChatLockClass, lockKeyFor(question.ChatKey)); err != nil {
		return fmt.Errorf("provider chat history: lock conversation: %w", err)
	}

	conversationID, err := r.resolveConversation(ctx, transaction, schema, question)
	if err != nil {
		return err
	}
	userParticipant, err := r.participant(ctx, transaction, schema, "user",
		map[string]any{"id": question.UserID},
		map[string]any{})
	if err != nil {
		return err
	}
	toolkitParticipant, err := r.participant(ctx, transaction, schema, providerChatParticipantEntity,
		map[string]any{"id": question.ToolkitID, "project_id": question.ProjectID},
		map[string]any{"name": question.ToolkitName})
	if err != nil {
		return err
	}
	for _, participantID := range []objectids.ParticipantID{userParticipant, toolkitParticipant} {
		if _, err := transaction.Exec(ctx, fmt.Sprintf(`
INSERT INTO %s.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at)
VALUES ($1, $2, '{}'::jsonb, now() AT TIME ZONE 'UTC')
ON CONFLICT (participant_id, conversation_id) DO NOTHING`, schema),
			conversationID, participantID); err != nil {
			return fmt.Errorf("provider chat history: map participant: %w", err)
		}
	}

	// task_id is the invocation. It is what the answer's tee looks the turn
	// up by, and it is why a repeated poll cannot write a second answer.
	questionMeta := map[string]any{
		"source":     question.Source,
		"toolkit_id": question.ToolkitID,
	}
	if question.Capability != "" {
		questionMeta["capability"] = question.Capability
	}
	if question.Model != "" {
		questionMeta["llm_model"] = question.Model
	}
	meta, err := json.Marshal(questionMeta)
	if err != nil {
		return fmt.Errorf("provider chat history: encode question meta: %w", err)
	}
	var groupID objectids.MessageID
	if err := transaction.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.chat_message_group
    (id, author_participant_id, conversation_id, sent_to_id, meta, is_streaming, created_at, task_id)
VALUES (gen_random_uuid(), $1, $2, $3, $4::jsonb, FALSE, (clock_timestamp() AT TIME ZONE 'UTC'), $5)
RETURNING id`, schema),
		userParticipant, conversationID, toolkitParticipant, string(meta), question.InvocationID,
	).Scan(&groupID); err != nil {
		return fmt.Errorf("provider chat history: insert question group: %w", err)
	}
	if err := insertTextItem(ctx, transaction, schema, groupID, question.Question); err != nil {
		return err
	}

	// The conversation's own clock, so the drawer's "most recent first"
	// listing follows the conversation rather than the row's creation.
	if _, err := transaction.Exec(ctx, fmt.Sprintf(
		`UPDATE %s.chat_conversations SET updated_at = (clock_timestamp() AT TIME ZONE 'UTC') WHERE id = $1`, schema),
		conversationID); err != nil {
		return fmt.Errorf("provider chat history: touch conversation: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("provider chat history: commit question: %w", err)
	}
	return nil
}

// RecordAnswer appends the provider's answer to the turn one invocation
// opened, and reports whether this call wrote it.
//
// IDEMPOTENT UNDER REPEATED AND CONCURRENT POLLS, which is not optional: the
// browser polls on an interval and nothing stops it reaching the terminal
// payload more than once — a slow render, a second tab, a refocus. The
// question group's `task_id` is the key, the reply is the fact, and the
// advisory lock is what makes "look, then insert" atomic. A plain
// `WHERE NOT EXISTS` would let two simultaneous polls both find nothing.
func (r *ProviderChatRepo) RecordAnswer(ctx context.Context, answer providerchat.Answer) (bool, error) {
	schema, err := tenantschema.Quote(answer.ProjectID.String())
	if err != nil {
		return false, fmt.Errorf("provider chat history: project %s: %w", answer.ProjectID, err)
	}
	if answer.Source == "" || answer.InvocationID == "" || !answer.UserID.Valid() {
		return false, errors.New("provider chat history: a source, an invocation and a caller are required")
	}

	transaction, err := r.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("provider chat history: begin: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()

	if _, err := transaction.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`,
		providerChatLockClass, lockKeyFor(answer.InvocationID)); err != nil {
		return false, fmt.Errorf("provider chat history: lock invocation: %w", err)
	}

	// The question this invocation opened, in the caller's OWN conversation
	// of this feature. A caller who names an invocation belonging to somebody
	// else's conversation matches nothing.
	var questionGroup objectids.MessageID
	var conversationID objectids.ConversationID
	var toolkitParticipant objectids.ParticipantID
	err = transaction.QueryRow(ctx, fmt.Sprintf(`
SELECT mg.id, mg.conversation_id, mg.sent_to_id
FROM %s.chat_message_group mg
JOIN %s.chat_conversations c ON c.id = mg.conversation_id
WHERE mg.task_id = $1
  AND mg.sent_to_id IS NOT NULL
  AND c.source = $2
  AND c.author_id = $3
ORDER BY mg.seq
LIMIT 1`, schema, schema), answer.InvocationID, answer.Source, answer.UserID).
		Scan(&questionGroup, &conversationID, &toolkitParticipant)
	if errors.Is(err, pgx.ErrNoRows) {
		// No question to reply to. That is the ordinary state of a poll on an
		// invocation this platform never recorded — an older conversation, or
		// a caller that sent no conversation key — and not a failure.
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("provider chat history: resolve question: %w", err)
	}

	var existing objectids.MessageID
	err = transaction.QueryRow(ctx, fmt.Sprintf(
		`SELECT id FROM %s.chat_message_group WHERE reply_to_id = $1 LIMIT 1`, schema),
		questionGroup).Scan(&existing)
	if err == nil {
		return false, nil // already written by an earlier poll
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("provider chat history: read existing answer: %w", err)
	}

	answerMeta := map[string]any{
		"source":   answer.Source,
		"is_error": answer.IsError,
	}
	if len(answer.Result) > 0 {
		answerMeta["result"] = answer.Result
	}
	meta, err := json.Marshal(answerMeta)
	if err != nil {
		return false, fmt.Errorf("provider chat history: encode answer meta: %w", err)
	}
	var groupID objectids.MessageID
	if err := transaction.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.chat_message_group
    (id, author_participant_id, conversation_id, reply_to_id, meta, is_streaming, created_at, task_id)
VALUES (gen_random_uuid(), $1, $2, $3, $4::jsonb, FALSE, (clock_timestamp() AT TIME ZONE 'UTC'), $5)
RETURNING id`, schema),
		toolkitParticipant, conversationID, questionGroup, string(meta), answer.InvocationID,
	).Scan(&groupID); err != nil {
		return false, fmt.Errorf("provider chat history: insert answer group: %w", err)
	}
	if err := insertTextItem(ctx, transaction, schema, groupID, answer.Content); err != nil {
		return false, err
	}
	if _, err := transaction.Exec(ctx, fmt.Sprintf(
		`UPDATE %s.chat_conversations SET updated_at = (clock_timestamp() AT TIME ZONE 'UTC') WHERE id = $1`, schema),
		conversationID); err != nil {
		return false, fmt.Errorf("provider chat history: touch conversation: %w", err)
	}
	if err := transaction.Commit(ctx); err != nil {
		return false, fmt.Errorf("provider chat history: commit answer: %w", err)
	}
	return true, nil
}

// resolveConversation finds the caller's conversation for this key, source
// and toolkit, or opens one.
//
// THE TOOLKIT IS PART OF THE MATCH (issue 3973). A key the browser first used
// on toolkit A and then sends with toolkit B does not append B's turn to A's
// conversation — which would put a question about one graph into another
// graph's session list — it opens B a conversation of its own.
//
// The meta document is written HERE and never accepted from a client, for the
// reason the support assistant gives: a client that could choose
// `is_hidden: false` could publish its own transcript into the project's
// ordinary chat list. Hidden is also what keeps these conversations out of the
// main chat list (conversations.Handler.List excludes them unless
// `hidden=only`). `single_participant` is the shape
// `conversations.Handler.List` filters on — it is what makes
// `?entity_name=toolkit&entity_meta_id={id}` select this toolkit's chats.
func (r *ProviderChatRepo) resolveConversation(
	ctx context.Context, transaction pgx.Tx, schema string, question providerchat.Question,
) (objectids.ConversationID, error) {
	var conversationID objectids.ConversationID
	err := transaction.QueryRow(ctx, fmt.Sprintf(`
SELECT id FROM %s.chat_conversations
WHERE source = $1 AND author_id = $2 AND meta->>$3 = $4
  AND meta->'single_participant'->'entity_meta'->>'id' = $5
ORDER BY created_at, id
LIMIT 1`, schema), question.Source, question.UserID, providerchat.ChatKeyField(question.Source),
		question.ChatKey, question.ToolkitID.String()).Scan(&conversationID)
	if err == nil {
		return conversationID, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return objectids.ConversationID{}, fmt.Errorf("provider chat history: resolve conversation: %w", err)
	}

	meta, err := json.Marshal(map[string]any{
		"is_hidden":         true,
		"conversation_type": question.Source,
		providerchat.ChatKeyField(question.Source): question.ChatKey,
		"single_participant": map[string]any{
			"entity_name": providerChatParticipantEntity,
			"entity_meta": map[string]any{
				"id":         question.ToolkitID,
				"project_id": question.ProjectID,
				"name":       question.ToolkitName,
			},
		},
	})
	if err != nil {
		return objectids.ConversationID{}, fmt.Errorf("provider chat history: encode conversation meta: %w", err)
	}
	if err := transaction.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.chat_conversations (name, is_private, author_id, meta, source, created_at)
VALUES ($1, TRUE, $2, $3::jsonb, $4, now() AT TIME ZONE 'UTC')
RETURNING id`, schema),
		conversationTitle(question.Question), question.UserID, string(meta), question.Source,
	).Scan(&conversationID); err != nil {
		return objectids.ConversationID{}, fmt.Errorf("provider chat history: create conversation: %w", err)
	}
	return conversationID, nil
}

// toolkitName is the toolkit row's own name, which is what the conversation
// and its toolkit participant are labelled with. The facade only knows the
// path segment — a TYPE or tool family such as `inventory_search` or `Wikis`
// — so that is the fallback when the row cannot be read. Read OUTSIDE the
// transaction: a failed statement inside it would abort the whole turn.
func (r *ProviderChatRepo) toolkitName(ctx context.Context, schema string, question providerchat.Question) string {
	var name string
	err := r.pool.QueryRow(ctx, fmt.Sprintf(`SELECT name FROM %s.elitea_tools WHERE id = $1`, schema),
		question.ToolkitID).Scan(&name)
	if err != nil || strings.TrimSpace(name) == "" {
		return question.ToolkitName
	}
	return name
}

// participant finds or creates one chat_participants row.
//
// Find THEN create, which is the order ConversationsRepo.AddParticipant had to
// be corrected to: the table has no unique key over (entity_name,
// entity_meta), so an insert-first approach cannot fail and the lookup after
// it is unreachable — which is how one agent came to have two participant
// rows in one conversation. Here the enclosing advisory lock covers the race
// the mapping's ON CONFLICT cannot.
func (r *ProviderChatRepo) participant(
	ctx context.Context, transaction pgx.Tx, schema, entityName string,
	entityMeta, displayMeta map[string]any,
) (objectids.ParticipantID, error) {
	encodedEntity, err := json.Marshal(entityMeta)
	if err != nil {
		return objectids.ParticipantID{}, fmt.Errorf("provider chat history: encode participant identity: %w", err)
	}
	var participantID objectids.ParticipantID
	err = transaction.QueryRow(ctx, fmt.Sprintf(`
SELECT id FROM %s.chat_participants
WHERE entity_name = $1
  AND entity_meta->>'id' IS NOT DISTINCT FROM $2::jsonb->>'id'
  AND entity_meta->>'project_id' IS NOT DISTINCT FROM $2::jsonb->>'project_id'
ORDER BY seq
LIMIT 1`, schema), entityName, string(encodedEntity)).Scan(&participantID)
	if err == nil {
		return participantID, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return objectids.ParticipantID{}, fmt.Errorf("provider chat history: resolve participant: %w", err)
	}

	encodedDisplay, err := json.Marshal(displayMeta)
	if err != nil {
		return objectids.ParticipantID{}, fmt.Errorf("provider chat history: encode participant meta: %w", err)
	}
	if err := transaction.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.chat_participants (id, entity_name, entity_meta, meta)
VALUES (gen_random_uuid(), $1, $2::jsonb, $3::json)
RETURNING id`, schema), entityName, string(encodedEntity), string(encodedDisplay)).
		Scan(&participantID); err != nil {
		return objectids.ParticipantID{}, fmt.Errorf("provider chat history: create participant: %w", err)
	}
	return participantID, nil
}

// insertTextItem writes one group's single `text_message` item and its
// payload. Two rows in one statement, because chat_messages_text's primary
// key IS the item's id (0123 shares it so the discriminator and the payload
// cannot disagree), so the payload insert must see the id the item insert
// generated.
func insertTextItem(
	ctx context.Context, transaction pgx.Tx, schema string, groupID objectids.MessageID, content string,
) error {
	if _, err := transaction.Exec(ctx, fmt.Sprintf(`
WITH item AS (
    INSERT INTO %s.chat_message_items (id, item_type, order_index, meta, message_group_id, created_at)
    VALUES (gen_random_uuid(), 'text_message', 0, '{}'::jsonb, $1, now() AT TIME ZONE 'UTC')
    RETURNING id
)
INSERT INTO %s.chat_messages_text (id, content)
SELECT item.id, $2 FROM item`, schema, schema), groupID, content); err != nil {
		return fmt.Errorf("provider chat history: insert text item: %w", err)
	}
	return nil
}

// conversationTitle names a new conversation after the question that opened
// it, which is what the ordinary chat list does and what makes a session list
// readable at all. A blank question yields the same default the support
// assistant uses.
func conversationTitle(question string) string {
	trimmed := strings.TrimSpace(question)
	if trimmed == "" {
		return "New conversation"
	}
	// Runes, not bytes: cutting a multi-byte character in half writes invalid
	// UTF-8 into a text column.
	runes := []rune(trimmed)
	if len(runes) > providerChatConversationName {
		return string(runes[:providerChatConversationName])
	}
	return trimmed
}

// providerChatLockClass is this feature's half of the two-integer advisory lock
// key space. It is an arbitrary fixed constant; the only requirement is that
// every replica uses the same one and no other feature uses it.
const providerChatLockClass int32 = 0x0DEE0417

// lockKeyFor hashes an opaque identifier into the second half of the key.
//
// A hash collision costs two unrelated turns a moment of serialisation and
// nothing else — the statements inside the lock are still correct on their
// own predicates, so the lock is a race narrower, not the authorisation.
func lockKeyFor(identifier string) int32 {
	digest := fnv.New32a()
	_, _ = digest.Write([]byte(identifier))
	return int32(digest.Sum32()) //nolint:gosec // a hash bucket, not a number
}
