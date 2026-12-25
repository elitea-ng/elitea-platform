package repos

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

// The @mention notification producer (#977).
//
// One `centry.notifications` row per person named in a chat message, written
// with the same INSERT the PAT-expiry sweep uses
// (`pat_expiry_notification.go`) against the same table. The event type and
// the `meta` keys are the ones the web ALREADY resolves — see
// `application/agentexecution/mentions.go`'s header for why inventing either
// would produce a notification the client renders as a blank line.
//
// # ONE STATEMENT, NOT ONE PER ROW
//
// A message naming twenty people is one `unnest`-driven INSERT rather than
// twenty round trips inside a loop. It is also all-or-nothing by construction:
// a partial write would leave some of the audience told and the rest not, with
// nothing to say which, and the caller's retry would then double-notify the
// half that succeeded.
type ChatMentionNotificationRepo struct {
	pool *pgxpool.Pool
}

func NewChatMentionNotificationRepo(pool *pgxpool.Pool) *ChatMentionNotificationRepo {
	return &ChatMentionNotificationRepo{pool: pool}
}

// chatMentionMeta is the `meta` blob, in the SNAKE_CASE the web's own
// normaliser reads (`features/notifications/api/normalize.ts` maps
// `conversation_id` → `conversationId`, `message_id` → `messageId`). A
// camelCase blob here would round-trip through the database and arrive as
// `undefined` at the renderer, which is the "invisible data" shape this
// repository keeps paying for.
//
// `sender` (client contract 1.1) is the typed form a client renders as
// "{sender.name} mentioned you" without a user lookup it may not be allowed
// to make. `sender_user_id` stays beside it for the readers that predate it.
type chatMentionMeta struct {
	ConversationID string              `json:"conversation_id"`
	MessageID      string              `json:"message_id,omitempty"`
	ProjectID      objectids.ProjectID `json:"project_id"`
	SenderUserID   objectids.UserID    `json:"sender_user_id"`
	Sender         chatMentionSender   `json:"sender"`
}

type chatMentionSender struct {
	ID   objectids.UserID `json:"id"`
	Name string           `json:"name"`
}

// senderNames resolves the display names of the senders, best effort: the
// notification is worth writing without one (`name` is then empty), and a
// database where `public.auth_core__user` is not readable must not cost the
// mention — the same rule the whole producer follows.
func (repo *ChatMentionNotificationRepo) senderNames(ctx context.Context, rows []agentexecutionapp.MentionNotification) map[objectids.UserID]string {
	ids := make([]objectids.UserID, 0, 1)
	seen := map[objectids.UserID]bool{}
	for _, row := range rows {
		if row.SenderUserID.Valid() && !seen[row.SenderUserID] {
			seen[row.SenderUserID] = true
			ids = append(ids, row.SenderUserID)
		}
	}
	names := make(map[objectids.UserID]string, len(ids))
	if len(ids) == 0 {
		return names
	}
	result, err := repo.pool.Query(ctx, `
SELECT account.id, coalesce(nullif(account.name, ''), account.email, '')
FROM public.auth_core__user AS account
WHERE account.id = ANY($1::uuid[])`, ids)
	if err != nil {
		slog.Warn("chat mention notification: sender name lookup failed; writing without names", "err", err)
		return names
	}
	defer result.Close()
	for result.Next() {
		var id objectids.UserID
		var name string
		if err := result.Scan(&id, &name); err != nil {
			slog.Warn("chat mention notification: scan sender name", "err", err)
			return names
		}
		names[id] = name
	}
	if err := result.Err(); err != nil {
		slog.Warn("chat mention notification: read sender names", "err", err)
	}
	return names
}

// WriteChatMentionNotifications inserts one row per recipient.
func (repo *ChatMentionNotificationRepo) WriteChatMentionNotifications(
	ctx context.Context,
	rows []agentexecutionapp.MentionNotification,
) error {
	if repo == nil || repo.pool == nil || len(rows) == 0 {
		return nil
	}

	names := repo.senderNames(ctx, rows)
	projectIDs := make([]objectids.ProjectID, 0, len(rows))
	userIDs := make([]objectids.UserID, 0, len(rows))
	metas := make([]string, 0, len(rows))
	for _, row := range rows {
		encoded, err := json.Marshal(chatMentionMeta{
			ConversationID: row.ConversationUUID,
			MessageID:      row.MessageID,
			ProjectID:      row.ProjectID,
			SenderUserID:   row.SenderUserID,
			Sender:         chatMentionSender{ID: row.SenderUserID, Name: names[row.SenderUserID]},
		})
		if err != nil {
			return fmt.Errorf("encode mention notification meta: %w", err)
		}
		projectIDs = append(projectIDs, row.ProjectID)
		userIDs = append(userIDs, row.UserID)
		metas = append(metas, string(encoded))
	}

	// THE UUID IS SUPPLIED, NOT ASSUMED. `centry.notifications.uuid` is
	// `NOT NULL`, and only the shape `internal/infra/db/migrations/001_initial.sql`
	// creates carries `DEFAULT gen_random_uuid()`. On a database where the
	// table came from the legacy runtime instead — which is every migrated
	// deployment, and the integration harness's fresh Postgres — the column has
	// no default and an INSERT that omits it dies with
	//
	//     null value in column "uuid" of relation "notifications"
	//
	// The index-ingest producer (`queries/runtime_index_ingest.sql`) already
	// supplies its own for exactly this reason; the PAT-expiry sweep's omission
	// is a latent instance of the same defect, not a pattern to copy.
	if _, err := repo.pool.Exec(ctx, `
INSERT INTO centry.notifications (uuid, is_seen, project_id, user_id, meta, event_type, created_at, updated_at)
SELECT gen_random_uuid(), FALSE, source.project_id, source.user_id, source.meta::jsonb, $4, now(), now()
FROM unnest($1::uuid[], $2::uuid[], $3::text[]) AS source(project_id, user_id, meta)`,
		projectIDs, userIDs, metas, string(agentexecutionapp.ChatMentionNotificationEventType),
	); err != nil {
		return fmt.Errorf("insert %d mention notifications: %w", len(rows), err)
	}
	return nil
}

// ProjectMemberUserIDs answers `@everyone` from the SERVER's view of the
// project.
//
// The same membership shape `analytics.go` reads, INCLUDING its exclusion of
// `%@centry.user` accounts: those are the platform's own system users, one per
// project, and an `@everyone` that notified them would write a row nobody can
// ever see or clear.
func (repo *ChatMentionNotificationRepo) ProjectMemberUserIDs(
	ctx context.Context,
	projectID objectids.ProjectID,
) ([]objectids.UserID, error) {
	if repo == nil || repo.pool == nil {
		return nil, nil
	}
	rows, err := repo.pool.Query(ctx, `
SELECT DISTINCT pur.user_id
FROM public.auth_core__project_user_role AS pur
JOIN public.auth_core__user AS account ON account.id = pur.user_id
WHERE pur.project_id = $1
  AND account.email NOT LIKE '%@centry.user'`, projectID)
	if err != nil {
		return nil, fmt.Errorf("read project %s membership: %w", projectID, err)
	}
	defer rows.Close()

	members := make([]objectids.UserID, 0, 8)
	for rows.Next() {
		var userID objectids.UserID
		if err := rows.Scan(&userID); err != nil {
			return nil, fmt.Errorf("scan project %s member: %w", projectID, err)
		}
		members = append(members, userID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read project %s membership: %w", projectID, err)
	}
	return members, nil
}

var _ agentexecutionapp.MentionNotificationWriter = (*ChatMentionNotificationRepo)(nil)
