package repos

// The "What the agent saw" read (ADR-0050 decision 9, issue 1669) over
// tenant/0167's chat_message_context_views: the view one agent answer was
// given, its entries labelled with their authors, and the answer's own
// context measurement. agent_context_view.go writes the row; since
// tenant/0169 its entries decode from a frame chain (context_view_frames.go).
//
// What it never returns: a message body (the client shows the text of the
// messages it already holds), a tool call, a tool result or a thinking step
// (none is in a view: agent_chat.sql projects visible message items only),
// and any view but the answer's own reader's. There is no parameter that
// names a reader: the row is keyed by the answer.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// ContextViews reads the recorded views.
type ContextViews struct {
	pool *pgxpool.Pool
}

// NewContextViews builds the store. A nil pool answers nil.
func NewContextViews(pool *pgxpool.Pool) *ContextViews {
	if pool == nil {
		return nil
	}
	return &ContextViews{pool: pool}
}

// ContextViewEntry is one projected message of a view.
type ContextViewEntry struct {
	MessageID string `json:"message_id"`
	// Reason is why the message is not in the view; nil when it is.
	Reason *string `json:"reason"`
	// AuthorName and AuthorKind are the message's author; nil when the
	// message was deleted after the turn.
	AuthorName *string    `json:"author_name"`
	AuthorKind *string    `json:"author_kind"`
	CreatedAt  *time.Time `json:"created_at"`
}

// ContextViewCompaction is the answer's last context measurement
// (meta.runtime_context): whether the reader's session was compacted.
type ContextViewCompaction struct {
	Phase                   string `json:"phase"`
	EstimatedInputTokens    int64  `json:"estimated_input_tokens"`
	UsableInputTokens       int64  `json:"usable_input_tokens"`
	CompactionTriggerTokens int64  `json:"compaction_trigger_tokens"`
}

// ContextView is the recorded view of one answer.
type ContextView struct {
	MessageID           string                  `json:"message_id"`
	ReaderParticipantID objectids.ParticipantID `json:"reader_participant_id"`
	ReaderName          *string                 `json:"reader_name"`
	History             string                  `json:"history"`
	IncludeSideTalk     string                  `json:"include_side_talk"`
	ParticipantHistory  *string                 `json:"participant_history"`
	WindowTokens        int64                   `json:"window_tokens"`
	Digest              string                  `json:"digest"`
	RecordedAt          time.Time               `json:"recorded_at"`
	Entries             []ContextViewEntry      `json:"entries"`
	Compaction          *ContextViewCompaction  `json:"compaction"`
}

// MessageContextView answers the view recorded for the answer messageUUID.
// The caller has already authorised the message (AuthorizeChatResource);
// an answer without a record, or written by another participant than the
// record's reader, is a 404.
func (s *ContextViews) MessageContextView(ctx context.Context, projectID, messageUUID string) (ContextView, error) {
	if s == nil || s.pool == nil {
		return ContextView{}, fmt.Errorf("context view storage is unavailable")
	}
	tenant, err := tenantSchema(projectID)
	if err != nil {
		return ContextView{}, apierr.NotFound("context view not found")
	}
	if _, parseErr := uuid.Parse(messageUUID); parseErr != nil {
		return ContextView{}, apierr.NotFound("context view not found")
	}
	// Header and entries from one snapshot: a regenerate that replaces the
	// record between the two reads must not pair one run's header with the
	// other's entries.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return ContextView{}, fmt.Errorf("read context view: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var view ContextView
	var conversationID objectids.ConversationID
	var compaction []byte
	var storedEntries []byte
	var frameID *objectids.ObjectID
	err = tx.QueryRow(ctx, fmt.Sprintf(`
SELECT response.id::text, view.reader_participant_id,
       NULLIF(COALESCE(reader.meta->>'name', reader.meta->>'user_name', ''), ''),
       view.history, view.include_side_talk, view.participant_history,
       view.window_tokens, view.digest, view.created_at, response.conversation_id,
       -- The measurement belongs to this run only: the same gate
       -- GetContextStatus applies, so a regenerated answer never shows the
       -- previous run's numbers.
       CASE WHEN jsonb_typeof(response.meta->'runtime_context'->'measurement') = 'object'
             AND response.meta->'runtime_context'->>'execution_id' = response.task_id
             AND response.meta->'runtime_context'->>'execution_generation' = response.meta->>'execution_generation'
            THEN response.meta->'runtime_context'->'measurement' END,
       view.entries, view.frame_id
FROM %[1]s.chat_message_context_views view
JOIN %[1]s.chat_message_group response ON response.id = view.message_group_uuid
LEFT JOIN %[1]s.chat_participants reader ON reader.id = view.reader_participant_id
WHERE view.message_group_uuid = $1::uuid
  AND response.author_participant_id = view.reader_participant_id`, tenant),
		messageUUID,
	).Scan(&view.MessageID, &view.ReaderParticipantID, &view.ReaderName, &view.History,
		&view.IncludeSideTalk, &view.ParticipantHistory, &view.WindowTokens, &view.Digest,
		&view.RecordedAt, &conversationID, &compaction, &storedEntries, &frameID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ContextView{}, apierr.NotFound("context view not found")
	}
	if err != nil {
		return ContextView{}, fmt.Errorf("read context view: %w", err)
	}
	view.Compaction = decodeContextViewCompaction(compaction)
	// The recorded list: a row written before tenant/0169 holds it whole;
	// any other decodes from its frame chain (issue 1893).
	var recorded []agentexecutionapp.ContextViewEntry
	if frameID == nil {
		if err := json.Unmarshal(storedEntries, &recorded); err != nil {
			return ContextView{}, fmt.Errorf("decode context view entries: %w", err)
		}
	} else if recorded, err = readContextViewFrame(ctx, tx, tenant+".", *frameID); err != nil {
		return ContextView{}, fmt.Errorf("read context view entries: %w", err)
	}
	ids := make([]string, len(recorded))
	reasons := make([]string, len(recorded))
	for i, entry := range recorded {
		ids[i], reasons[i] = entry.MessageID, string(entry.Reason)
	}
	// The entries in recorded order, each joined to its message in the same
	// conversation only: an id that names a group elsewhere labels nothing.
	rows, err := tx.Query(ctx, fmt.Sprintf(`
SELECT entry.message_id, NULLIF(entry.reason, ''),
       NULLIF(COALESCE(author.meta->>'name', author.meta->>'user_name', ''), ''),
       COALESCE(message.author_kind, author.kind), message.created_at
FROM unnest($1::text[], $2::text[]) WITH ORDINALITY AS entry(message_id, reason, position)
LEFT JOIN %[1]s.chat_message_group message
       -- Compare as uuid so the unique index on chat_message_group.uuid is
       -- used; an entry id that is not a uuid labels nothing.
       ON message.id = CASE WHEN entry.message_id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                              THEN entry.message_id::uuid END
      AND message.conversation_id = $3
LEFT JOIN %[1]s.chat_participants author ON author.id = message.author_participant_id
ORDER BY entry.position`, tenant), ids, reasons, conversationID)
	if err != nil {
		return ContextView{}, fmt.Errorf("read context view entries: %w", err)
	}
	defer rows.Close()
	view.Entries = []ContextViewEntry{}
	for rows.Next() {
		var entry ContextViewEntry
		var createdAt *time.Time
		if err := rows.Scan(&entry.MessageID, &entry.Reason, &entry.AuthorName, &entry.AuthorKind, &createdAt); err != nil {
			return ContextView{}, fmt.Errorf("scan context view entry: %w", err)
		}
		if createdAt != nil {
			utc := createdAt.UTC()
			entry.CreatedAt = &utc
		}
		view.Entries = append(view.Entries, entry)
	}
	if err := rows.Err(); err != nil {
		return ContextView{}, fmt.Errorf("read context view entries: %w", err)
	}
	rows.Close()
	if err := tx.Commit(ctx); err != nil {
		return ContextView{}, fmt.Errorf("read context view: %w", err)
	}
	return view, nil
}

// decodeContextViewCompaction reads the four numbers the inspector shows from
// a stored measurement; anything else in it stays out of the response.
func decodeContextViewCompaction(raw []byte) *ContextViewCompaction {
	if len(raw) == 0 {
		return nil
	}
	var measurement struct {
		Phase                   string `json:"phase"`
		EstimatedInputTokens    int64  `json:"estimated_input_tokens"`
		UsableInputTokens       int64  `json:"usable_input_tokens"`
		CompactionTriggerTokens int64  `json:"compaction_trigger_tokens"`
	}
	if err := json.Unmarshal(raw, &measurement); err != nil || measurement.Phase == "" {
		return nil
	}
	compaction := ContextViewCompaction(measurement)
	return &compaction
}
