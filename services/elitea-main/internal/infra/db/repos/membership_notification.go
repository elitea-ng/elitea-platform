package repos

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
)

// The membership notification producer (issues 3706 and 3707). Who is told
// and the meta keys are in internal/application/notifications/membership.go.
//
// One INSERT per call, driven by unnest, like the mention producer
// (chat_mention_notification.go): all of a batch is written or none of it.
// The INSERT keeps only recipients who are members of the row's project and
// are not system accounts, so the gate holds on every path that calls it.
type MembershipNotificationRepo struct {
	pool *pgxpool.Pool
}

// NewMembershipNotificationRepo builds the producer.
func NewMembershipNotificationRepo(pool *pgxpool.Pool) *MembershipNotificationRepo {
	return &MembershipNotificationRepo{pool: pool}
}

// membershipActor is meta.actor: who made the change.
type membershipActor struct {
	ID   objectids.UserID `json:"id"`
	Name string           `json:"name"`
}

type chatUserAddedMeta struct {
	ConversationID   string              `json:"conversation_id"`
	ConversationName string              `json:"conversation_name"`
	ProjectID        objectids.ProjectID `json:"project_id"`
	ProjectName      string              `json:"project_name"`
	Actor            membershipActor     `json:"actor"`
	InitiatorName    string              `json:"initiator_name,omitempty"`
	Message          string              `json:"message"`
}

type userAddedToProjectMeta struct {
	ProjectID     objectids.ProjectID `json:"project_id"`
	ProjectName   string              `json:"project_name"`
	Actor         membershipActor     `json:"actor"`
	InitiatorName string              `json:"initiator_name,omitempty"`
	Message       string              `json:"message"`
}

// linkText makes a name safe inside the `[text]()` link syntax the clients
// parse: brackets become parentheses, whitespace one space.
func linkText(name string) string {
	return strings.NewReplacer("[", "(", "]", ")").Replace(strings.Join(strings.Fields(name), " "))
}

// ChatUserAddedMessage is meta.message of a chat_user_added row.
func ChatUserAddedMessage(actorName, conversationName, projectName string) string {
	conversation := linkText(conversationName)
	if conversation == "" {
		conversation = "a conversation"
	}
	message := "You were added to [" + conversation + "]()"
	if actor := linkText(actorName); actor != "" {
		message = actor + " added you to [" + conversation + "]()"
	}
	if project := linkText(projectName); project != "" {
		message += " in the " + project + " project"
	}
	return message + "."
}

// UserAddedToProjectMessage is meta.message of a
// user_was_added_to_some_project_as_teammate row.
func UserAddedToProjectMessage(projectName string) string {
	project := linkText(projectName)
	if project == "" {
		return "You have been added to a [project]()."
	}
	return "You have been added to [" + project + "]() project."
}

// NotifyChatUsersAdded writes one chat_user_added row per recipient.
func (repo *MembershipNotificationRepo) NotifyChatUsersAdded(
	ctx context.Context, rows []notifications.ChatUserAdded,
) error {
	rows = notifications.ChatAudience(rows)
	if repo == nil || repo.pool == nil || len(rows) == 0 {
		return nil
	}
	userIDs := make([]objectids.UserID, 0, 2*len(rows))
	projectIDs := make([]objectids.ProjectID, 0, len(rows))
	for _, row := range rows {
		userIDs = append(userIDs, row.ActorUserID)
		projectIDs = append(projectIDs, row.ProjectID)
	}
	users := repo.userNames(ctx, userIDs)
	projects := repo.projectNames(ctx, projectIDs)

	recipients := make([]objectids.UserID, 0, len(rows))
	metas := make([]string, 0, len(rows))
	for _, row := range rows {
		actor := users[row.ActorUserID]
		project := projects[row.ProjectID]
		encoded, err := json.Marshal(chatUserAddedMeta{
			ConversationID:   row.ConversationUUID,
			ConversationName: row.ConversationName,
			ProjectID:        row.ProjectID,
			ProjectName:      project,
			Actor:            membershipActor{ID: row.ActorUserID, Name: actor},
			InitiatorName:    actor,
			Message:          ChatUserAddedMessage(actor, row.ConversationName, project),
		})
		if err != nil {
			return fmt.Errorf("encode chat_user_added meta: %w", err)
		}
		recipients = append(recipients, row.RecipientUserID)
		metas = append(metas, string(encoded))
	}
	return repo.insertMembershipRows(ctx, notifications.EventTypeChatUserAdded, projectIDs, recipients, metas)
}

// NotifyUsersAddedToProject writes one
// user_was_added_to_some_project_as_teammate row per recipient.
func (repo *MembershipNotificationRepo) NotifyUsersAddedToProject(
	ctx context.Context, rows []notifications.UserAddedToProject,
) error {
	rows = notifications.ProjectAudience(rows)
	if repo == nil || repo.pool == nil || len(rows) == 0 {
		return nil
	}
	userIDs := make([]objectids.UserID, 0, len(rows))
	projectIDs := make([]objectids.ProjectID, 0, len(rows))
	for _, row := range rows {
		userIDs = append(userIDs, row.ActorUserID)
		projectIDs = append(projectIDs, row.ProjectID)
	}
	users := repo.userNames(ctx, userIDs)
	projects := repo.projectNames(ctx, projectIDs)

	recipients := make([]objectids.UserID, 0, len(rows))
	metas := make([]string, 0, len(rows))
	for _, row := range rows {
		actor := users[row.ActorUserID]
		project := projects[row.ProjectID]
		encoded, err := json.Marshal(userAddedToProjectMeta{
			ProjectID:     row.ProjectID,
			ProjectName:   project,
			Actor:         membershipActor{ID: row.ActorUserID, Name: actor},
			InitiatorName: actor,
			Message:       UserAddedToProjectMessage(project),
		})
		if err != nil {
			return fmt.Errorf("encode user_was_added_to_some_project_as_teammate meta: %w", err)
		}
		recipients = append(recipients, row.RecipientUserID)
		metas = append(metas, string(encoded))
	}
	return repo.insertMembershipRows(ctx, notifications.EventTypeUserAddedToProject, projectIDs, recipients, metas)
}

// insertMembershipRows writes the rows whose recipient is a member of the
// row's project and not a system account. The uuid is supplied: a table the
// legacy runtime created has no default for it (see
// chat_mention_notification.go).
func (repo *MembershipNotificationRepo) insertMembershipRows(
	ctx context.Context, eventType notifications.EventType, projectIDs []objectids.ProjectID, userIDs []objectids.UserID, metas []string,
) error {
	if _, err := repo.pool.Exec(ctx, `
INSERT INTO centry.notifications (uuid, is_seen, project_id, user_id, meta, event_type, created_at, updated_at)
SELECT gen_random_uuid(), FALSE, source.project_id, source.user_id, source.meta::jsonb, $4, now(), now()
FROM unnest($1::uuid[], $2::uuid[], $3::text[]) AS source(project_id, user_id, meta)
JOIN public.auth_core__user AS account ON account.id = source.user_id
WHERE account.email NOT LIKE '%@centry.user'
  AND EXISTS (SELECT 1 FROM public.auth_core__project_user_role AS member
              WHERE member.project_id = source.project_id AND member.user_id = source.user_id)`,
		projectIDs, userIDs, metas, string(eventType),
	); err != nil {
		return fmt.Errorf("insert %d %s notifications: %w", len(userIDs), eventType, err)
	}
	return nil
}

// userNames resolves display names, best effort: a row is worth writing
// without one.
func (repo *MembershipNotificationRepo) userNames(ctx context.Context, ids []objectids.UserID) map[objectids.UserID]string {
	return lookupNames(ctx, repo, `
SELECT account.id, coalesce(nullif(account.name, ''), account.email, '')
FROM public.auth_core__user AS account WHERE account.id = ANY($1::uuid[])`, ids)
}

// projectNames resolves project names, best effort.
func (repo *MembershipNotificationRepo) projectNames(ctx context.Context, ids []objectids.ProjectID) map[objectids.ProjectID]string {
	return lookupNames(ctx, repo, `
SELECT project.id, coalesce(project.name, '') FROM centry.project AS project WHERE project.id = ANY($1::uuid[])`, ids)
}

func lookupNames[K comparable](ctx context.Context, repo *MembershipNotificationRepo, query string, ids []K) map[K]string {
	names := map[K]string{}
	rows, err := repo.pool.Query(ctx, query, ids)
	if err != nil {
		slog.Warn("membership notification: name lookup failed; writing without names", "err", err)
		return names
	}
	defer rows.Close()
	for rows.Next() {
		var id K
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			slog.Warn("membership notification: scan a name", "err", err)
			return names
		}
		names[id] = name
	}
	if err := rows.Err(); err != nil {
		slog.Warn("membership notification: read names", "err", err)
	}
	return names
}

var _ notifications.MembershipNotifier = (*MembershipNotificationRepo)(nil)
