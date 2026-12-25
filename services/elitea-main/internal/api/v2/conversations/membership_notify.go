package conversations

import (
	"context"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/chatauthority"
)

// A user another user adds to a conversation is told (issue 3706): once,
// when they become a participant, through the create route's participant
// list or the add-participants route. The rules for who is told are in
// internal/application/notifications/membership.go.

// WithMembershipNotifier attaches the notification writer. Left nil (or a
// boxed nil), adding a participant tells nobody.
func (h *Handler) WithMembershipNotifier(notifier notifications.MembershipNotifier) *Handler {
	if notifier != nil && presentValue(notifier) {
		h.membership = notifier
	}
	return h
}

// participantUserID is the user id of a `user` participant body, or the zero id.
func participantUserID(entityName string, entityMeta map[string]any) objectids.UserID {
	if entityName != "user" || entityMeta == nil {
		return objectids.UserID{}
	}
	id, _ := participantUser(entityMeta["id"])
	return id
}

// participantUser reads the user id in the entity_meta of a `user` participant.
func participantUser(raw any) (objectids.UserID, bool) {
	text, _ := raw.(string)
	return objectids.Param[objectids.UserID](text)
}

// existingUserParticipants is the set of user ids already in the
// conversation, read before an add so a re-add tells nobody. Nil when no
// notifier is attached or the request adds no user.
func (h *Handler) existingUserParticipants(ctx context.Context, projectID, conversationID string, bodies []map[string]any) (map[objectids.UserID]bool, bool) {
	if h.membership == nil {
		return nil, false
	}
	addsUser := false
	for _, body := range bodies {
		name, _ := body["entity_name"].(string)
		meta, _ := body["entity_meta"].(map[string]any)
		if participantUserID(name, meta).Valid() {
			addsUser = true
			break
		}
	}
	if !addsUser {
		return nil, false
	}
	participants, err := h.repo.ListParticipants(ctx, projectID, conversationID)
	if err != nil {
		// Without the before set a re-add would be told again; tell nobody.
		slog.Warn("conversations: read participants before an add; no added notification", "err", err)
		return nil, false
	}
	existing := make(map[objectids.UserID]bool, len(participants))
	for _, participant := range participants {
		if id := participantUserID(participant.EntityName, participant.EntityMeta); id.Valid() {
			existing[id] = true
		}
	}
	return existing, true
}

// notifyUsersAdded tells each user in userIDs, other than the actor, that
// the actor added them to conv. Best effort.
func (h *Handler) notifyUsersAdded(ctx context.Context, projectID string, conv Conversation, userIDs []objectids.UserID) {
	if h.membership == nil || len(userIDs) == 0 {
		return
	}
	project, err := objectids.ParseProjectID(projectID)
	if err != nil || !project.Valid() {
		return
	}
	actorID, err := chatauthority.Actor(ctx)
	if err != nil {
		return
	}
	rows := make([]notifications.ChatUserAdded, 0, len(userIDs))
	for _, userID := range userIDs {
		rows = append(rows, notifications.ChatUserAdded{
			ProjectID:        project,
			RecipientUserID:  userID,
			ActorUserID:      actorID,
			ConversationUUID: conv.UUID,
			ConversationName: conv.Name,
		})
	}
	rows = notifications.ChatAudience(rows)
	if len(rows) == 0 {
		return
	}
	if err := h.membership.NotifyChatUsersAdded(ctx, rows); err != nil {
		slog.Error("conversations: write chat_user_added notifications",
			"project_id", project, "recipients", len(rows), "err", err)
	}
}

// notifyAddedParticipants tells the users a successful add made new
// participants: user bodies whose id was not in existing.
func (h *Handler) notifyAddedParticipants(
	ctx context.Context, projectID, conversationID string, bodies []map[string]any, existing map[objectids.UserID]bool,
) {
	added := make([]objectids.UserID, 0, len(bodies))
	for _, body := range bodies {
		name, _ := body["entity_name"].(string)
		meta, _ := body["entity_meta"].(map[string]any)
		if id := participantUserID(name, meta); id.Valid() && !existing[id] {
			added = append(added, id)
		}
	}
	if len(added) == 0 {
		return
	}
	conv, err := h.repo.Get(ctx, projectID, conversationID)
	if err != nil {
		slog.Warn("conversations: read the conversation for an added notification", "err", err)
		return
	}
	h.notifyUsersAdded(ctx, projectID, conv, added)
}

// notifyCreatedParticipants tells the users a new conversation was created
// with, other than its creator.
func (h *Handler) notifyCreatedParticipants(ctx context.Context, projectID string, conv Conversation, participants []Participant) {
	added := make([]objectids.UserID, 0, len(participants))
	for _, participant := range participants {
		if id := participantUserID(participant.EntityName, participant.EntityMeta); id.Valid() {
			added = append(added, id)
		}
	}
	h.notifyUsersAdded(ctx, projectID, conv, added)
}
