package conversations

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"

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

// participantUserID is the user id of a `user` participant body, or 0.
func participantUserID(entityName string, entityMeta map[string]any) int64 {
	if entityName != "user" || entityMeta == nil {
		return 0
	}
	switch value := entityMeta["id"].(type) {
	case float64:
		if value > 0 && value == float64(int64(value)) {
			return int64(value)
		}
	case int:
		return int64(value)
	case int64:
		return value
	case json.Number:
		id, _ := value.Int64()
		return id
	case string:
		id, _ := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		return id
	}
	return 0
}

// existingUserParticipants is the set of user ids already in the
// conversation, read before an add so a re-add tells nobody. Nil when no
// notifier is attached or the request adds no user.
func (h *Handler) existingUserParticipants(ctx context.Context, projectID, conversationID string, bodies []map[string]any) (map[int64]bool, bool) {
	if h.membership == nil {
		return nil, false
	}
	addsUser := false
	for _, body := range bodies {
		name, _ := body["entity_name"].(string)
		meta, _ := body["entity_meta"].(map[string]any)
		if participantUserID(name, meta) > 0 {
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
	existing := make(map[int64]bool, len(participants))
	for _, participant := range participants {
		if id := participantUserID(participant.EntityName, participant.EntityMeta); id > 0 {
			existing[id] = true
		}
	}
	return existing, true
}

// notifyUsersAdded tells each user in userIDs, other than the actor, that
// the actor added them to conv. Best effort.
func (h *Handler) notifyUsersAdded(ctx context.Context, projectID string, conv Conversation, userIDs []int64) {
	if h.membership == nil || len(userIDs) == 0 {
		return
	}
	project, err := objectids.ParseProjectID(projectID)
	if err != nil || project <= 0 {
		return
	}
	actorID, err := chatauthority.Actor(ctx)
	if err != nil {
		return
	}
	rows := make([]notifications.ChatUserAdded, 0, len(userIDs))
	for _, userID := range userIDs {
		rows = append(rows, notifications.ChatUserAdded{
			ProjectID:        project.Int64(),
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
	ctx context.Context, projectID, conversationID string, bodies []map[string]any, existing map[int64]bool,
) {
	added := make([]int64, 0, len(bodies))
	for _, body := range bodies {
		name, _ := body["entity_name"].(string)
		meta, _ := body["entity_meta"].(map[string]any)
		if id := participantUserID(name, meta); id > 0 && !existing[id] {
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
	added := make([]int64, 0, len(participants))
	for _, participant := range participants {
		if id := participantUserID(participant.EntityName, participant.EntityMeta); id > 0 {
			added = append(added, id)
		}
	}
	h.notifyUsersAdded(ctx, projectID, conv, added)
}
