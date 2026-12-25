package notifications

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// MEMBERSHIP NOTIFICATIONS (issues 3706 and 3707).
//
// A user another user adds to a conversation gets one `chat_user_added`
// notification; a user another user adds to a project gets one
// `user_was_added_to_some_project_as_teammate` notification. Both types
// were rendered by the clients and written by nothing here.
//
// Who is told, on every path:
//
//   - never the actor: adding yourself is not news;
//   - each recipient once per action, whatever the request repeated;
//   - only a member of the project the row names. The writer checks it in
//     the INSERT itself, so an id a request names is never enough to put a
//     row on a stranger's bell (the rule the mention producer follows).
//
// Delivery is the ordinary row in centry.notifications: the bell, the
// notification stream, and web push and the desktop's system notices with
// the user's own settings for them, all read that row.
//
// Best effort: the membership is written before this runs, and a row that
// cannot be written costs the notification, never the membership.
//
// meta, as v2.yaml documents it under Notification.meta:
//
//	chat_user_added: conversation_id (the conversation UUID),
//	  conversation_name, project_id, project_name, actor {id, name},
//	  initiator_name (the actor's name, for renderers that predate actor),
//	  message ("<actor> added you to [<conversation>]() in the <project>
//	  project.").
//	user_was_added_to_some_project_as_teammate: project_id, project_name,
//	  actor {id, name}, initiator_name, message ("You have been added to
//	  [<project>]() project.").

// ChatUserAdded is one person added to one conversation.
type ChatUserAdded struct {
	ProjectID        objectids.ProjectID
	RecipientUserID  objectids.UserID
	ActorUserID      objectids.UserID
	ConversationUUID string
	ConversationName string
}

// UserAddedToProject is one person added to one project.
type UserAddedToProject struct {
	ProjectID       objectids.ProjectID
	RecipientUserID objectids.UserID
	ActorUserID     objectids.UserID
}

// MembershipNotifier writes the rows. Implemented over centry.notifications
// by internal/infra/db/repos (membership_notification.go).
type MembershipNotifier interface {
	NotifyChatUsersAdded(ctx context.Context, rows []ChatUserAdded) error
	NotifyUsersAddedToProject(ctx context.Context, rows []UserAddedToProject) error
}

// audienceKey is one project and one recipient: the repeat test of an audience.
type audienceKey struct {
	project objectids.ProjectID
	user    objectids.UserID
}

// ChatAudience drops the actor, ids that name nobody and repeats, keeping
// the order. The membership gate is the writer's.
func ChatAudience(rows []ChatUserAdded) []ChatUserAdded {
	kept := make([]ChatUserAdded, 0, len(rows))
	seen := map[audienceKey]bool{}
	for _, row := range rows {
		key := audienceKey{project: row.ProjectID, user: row.RecipientUserID}
		if !row.RecipientUserID.Valid() || !row.ProjectID.Valid() || row.RecipientUserID == row.ActorUserID || seen[key] {
			continue
		}
		seen[key] = true
		kept = append(kept, row)
	}
	return kept
}

// ProjectAudience is ChatAudience for project rows.
func ProjectAudience(rows []UserAddedToProject) []UserAddedToProject {
	kept := make([]UserAddedToProject, 0, len(rows))
	seen := map[audienceKey]bool{}
	for _, row := range rows {
		key := audienceKey{project: row.ProjectID, user: row.RecipientUserID}
		if !row.RecipientUserID.Valid() || !row.ProjectID.Valid() || row.RecipientUserID == row.ActorUserID || seen[key] {
			continue
		}
		seen[key] = true
		kept = append(kept, row)
	}
	return kept
}
