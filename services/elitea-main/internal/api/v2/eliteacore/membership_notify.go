package eliteacore

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"reflect"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// A user another user invites to a project is told (issue 3707): one
// notification per person the invite made a member. An address that was
// already a member, a failed address, and a provisional membership given
// under an elevation (not yet written to the project, ADR-0059 R2.12b) tell
// nobody. The rules for who is told are in
// internal/application/notifications/membership.go.

// WithMembershipNotifier supplies the notification writer. Nil (or a boxed
// nil) tells nobody.
func WithMembershipNotifier(notifier notifications.MembershipNotifier) Option {
	return func(handler *Handler) {
		if notifier == nil {
			return
		}
		if value := reflect.ValueOf(notifier); value.Kind() == reflect.Pointer && value.IsNil() {
			return
		}
		handler.membership = notifier
	}
}

// notifyInvited tells each user in userIDs that the caller added them to
// projectID. Best effort: the memberships are written.
func (h *Handler) notifyInvited(ctx context.Context, projectID objectids.ProjectID, userIDs []int64) {
	if h.membership == nil || len(userIDs) == 0 {
		return
	}
	var actorID int64
	if principal, ok := auth.UserFromContext(ctx); ok {
		actorID, _ = principal.OwningUserID()
	}
	rows := make([]notifications.UserAddedToProject, 0, len(userIDs))
	for _, userID := range userIDs {
		rows = append(rows, notifications.UserAddedToProject{
			ProjectID: objectids.ProjectIDFromInt64(int64(projectID)), RecipientUserID: userID, ActorUserID: actorID,
		})
	}
	rows = notifications.ProjectAudience(rows)
	if len(rows) == 0 {
		return
	}
	if err := h.membership.NotifyUsersAddedToProject(ctx, rows); err != nil {
		slog.Error("eliteacore: write project member added notifications",
			"project_id", projectID, "recipients", len(rows), "err", err)
	}
}
