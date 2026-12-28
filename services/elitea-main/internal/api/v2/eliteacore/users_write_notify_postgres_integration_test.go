package eliteacore_test

// Issue 3707: the project invite tells each person it made a member, and
// nobody else.

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
)

type recordingMembershipNotifier struct {
	project []notifications.UserAddedToProject
}

func (n *recordingMembershipNotifier) NotifyChatUsersAdded(context.Context, []notifications.ChatUserAdded) error {
	return nil
}

func (n *recordingMembershipNotifier) NotifyUsersAddedToProject(_ context.Context, rows []notifications.UserAddedToProject) error {
	n.project = append(n.project, rows...)
	return nil
}

func TestUsersCreateTellsTheInvitedNewMembersOnly(t *testing.T) {
	pool := newUsersWritePostgresPool(t)
	prepareUsersWriteFixture(t, pool)
	notifier := &recordingMembershipNotifier{}
	router := usersWriteRouter(eliteacore.NewHandler(pool,
		eliteacore.WithPermissionResolver(superAdminCaller{}),
		eliteacore.WithMembershipNotifier(notifier)))

	recorder := usersWriteDo(t, router, http.MethodPost,
		fmt.Sprintf("/console/users/default/%s", usersWriteProjectID),
		map[string]any{
			"emails": []string{"notify-new@autotest.local", "e2e-member@autotest.local", "not-an-email"},
			"roles":  []string{"viewer"},
		})
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for the mixed batch (body %s)", recorder.Code, recorder.Body.String())
	}

	invited := memberUserID(t, readMembers(t, router), "notify-new@autotest.local")
	invitedID, ok := objectids.Param[objectids.UserID](invited)
	if !ok {
		t.Fatalf("invited id %q is no GUID", invited)
	}
	want := notifications.UserAddedToProject{ProjectID: usersWriteProjectID, RecipientUserID: invitedID, ActorUserID: objectids.UserIDFromTestNumber(1)}
	if len(notifier.project) != 1 || notifier.project[0] != want {
		t.Fatalf("notifications = %+v, want only %+v", notifier.project, want)
	}
}
