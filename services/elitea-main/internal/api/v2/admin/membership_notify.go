package admin

import (
	"context"
	"log/slog"
	"reflect"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// A user the bulk invite makes a member of a project is told (issue 3707):
// one notification per (user, project) pair that made them a member. A pair
// that only added a role to a member, a failed pair, and a provisional
// membership given under an elevation (ADR-0059 R2.12b) tell nobody. The
// rules for who is told are in
// internal/application/notifications/membership.go.

// WithMembershipNotifier supplies the notification writer. Nil (or a boxed
// nil) tells nobody.
func WithMembershipNotifier(notifier notifications.MembershipNotifier) Option {
	return func(h *Handler) {
		if notifier == nil {
			return
		}
		if value := reflect.ValueOf(notifier); value.Kind() == reflect.Pointer && value.IsNil() {
			return
		}
		h.membership = notifier
	}
}

// notifyAddedToProjects tells each row's recipient that the caller added
// them to the row's project. Best effort: the memberships are written.
func (h *Handler) notifyAddedToProjects(ctx context.Context, rows []notifications.UserAddedToProject) {
	if h.membership == nil || len(rows) == 0 {
		return
	}
	var actorID objectids.UserID
	if principal, ok := auth.UserFromContext(ctx); ok {
		actorID, _ = principal.OwningUserID()
	}
	for index := range rows {
		rows[index].ActorUserID = actorID
	}
	rows = notifications.ProjectAudience(rows)
	if len(rows) == 0 {
		return
	}
	if err := h.membership.NotifyUsersAddedToProject(ctx, rows); err != nil {
		slog.Error("admin: write project member added notifications", "recipients", len(rows), "err", err)
	}
}
