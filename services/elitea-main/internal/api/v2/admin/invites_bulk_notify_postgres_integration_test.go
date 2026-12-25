package admin_test

// Issue 3707: the bulk invite tells each person a pair made a member of a
// project, and nobody whose pair only added a role.

import (
	"context"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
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

func TestBulkInviteTellsTheNewMembersOnly(t *testing.T) {
	pool, _, first, second, service := newBulkInviteEnvironment(t)
	notifier := &recordingMembershipNotifier{}
	router := bulkInviteRouter(admin.NewHandler(pool,
		admin.WithPermissionResolver(superAdminResolver()), admin.WithMembershipNotifier(notifier)))

	// The caller is user 1. second is already an admin of project 2: a
	// viewer role there adds a role, not a membership.
	if first != objectids.UserIDFromTestNumber(1) {
		t.Fatalf("precondition: the fixture's first user is %s, the caller 1", first)
	}
	if _, err := pool.Exec(context.Background(), `
INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
SELECT $2::uuid, $1, role.id FROM public.auth_core__project_role role
WHERE role.project_id = $2::uuid AND role.name = 'admin'`, second, projectOf(2)); err != nil {
		t.Fatal(err)
	}

	status, summary := postBulkInvite(t, router, map[string]any{
		"users": []objectids.UserID{first, second, service}, "projects": projectsOf(1, 2), "role": "viewer",
	})
	if status != http.StatusOK || summary.Added != 4 {
		t.Fatalf("status = %d, summary = %+v, want 4 additions", status, summary)
	}

	// first is the caller (not told about their own action), second joined
	// project 1 only, and the service account is refused.
	want := notifications.UserAddedToProject{ProjectID: projectOf(1), RecipientUserID: second, ActorUserID: objectids.UserIDFromTestNumber(1)}
	if len(notifier.project) != 1 || notifier.project[0] != want {
		t.Fatalf("notifications = %+v, want only %+v", notifier.project, want)
	}

	// A second run adds nothing and tells nobody.
	notifier.project = nil
	if _, again := postBulkInvite(t, router, map[string]any{
		"users": []objectids.UserID{first, second}, "projects": projectsOf(1, 2), "role": "viewer",
	}); again.Added != 0 || len(notifier.project) != 0 {
		t.Fatalf("second run: summary %+v, notifications %+v; want neither", again, notifier.project)
	}
}
