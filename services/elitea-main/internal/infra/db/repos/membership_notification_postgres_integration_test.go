package repos

// The membership notification producer (issues 3706, 3707) against a real
// database: the rows land with the types and meta keys v2.yaml documents,
// and the INSERT's membership gate keeps a stranger, a system account and
// the actor off the bell.

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
)

type membershipFixture struct {
	project  int64
	actor    int64
	member   int64
	stranger int64
	system   int64
}

func seedMembershipFixture(t *testing.T, pool *pgxpool.Pool) membershipFixture {
	t.Helper()
	ctx := context.Background()
	var fixture membershipFixture
	if err := pool.QueryRow(ctx, `
INSERT INTO centry.project (name, owner_id) VALUES ('QA [Team]', 1) RETURNING id`).Scan(&fixture.project); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	var roleID int64
	if err := pool.QueryRow(ctx, `
INSERT INTO public.auth_core__project_role (project_id, name) VALUES ($1, 'member') RETURNING id`,
		fixture.project).Scan(&roleID); err != nil {
		t.Fatalf("seed role: %v", err)
	}
	for _, seed := range []struct {
		email, name string
		into        *int64
		member      bool
	}{
		{"added-actor@example.test", "Alice Actor", &fixture.actor, true},
		{"added-member@example.test", "Bob Member", &fixture.member, true},
		{"added-stranger@example.test", "Carol Stranger", &fixture.stranger, false},
		{"project-added@centry.user", "system", &fixture.system, true},
	} {
		if err := pool.QueryRow(ctx, `
INSERT INTO public.auth_core__user (email, name) VALUES ($1, $2) RETURNING id`, seed.email, seed.name).Scan(seed.into); err != nil {
			t.Fatalf("seed user %s: %v", seed.email, err)
		}
		if seed.member {
			if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id) VALUES ($1, $2, $3)`,
				fixture.project, *seed.into, roleID); err != nil {
				t.Fatalf("seed membership %s: %v", seed.email, err)
			}
		}
	}
	return fixture
}

type writtenNotification struct {
	userID    int64
	eventType string
	meta      map[string]any
}

func readNotifications(t *testing.T, pool *pgxpool.Pool, projectID int64) []writtenNotification {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT user_id, event_type, meta::text FROM centry.notifications WHERE project_id = $1 ORDER BY id`, projectID)
	if err != nil {
		t.Fatalf("read notifications: %v", err)
	}
	defer rows.Close()
	var written []writtenNotification
	for rows.Next() {
		var row writtenNotification
		var meta string
		if err := rows.Scan(&row.userID, &row.eventType, &meta); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if err := json.Unmarshal([]byte(meta), &row.meta); err != nil {
			t.Fatalf("meta: %v", err)
		}
		written = append(written, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return written
}

// metaKeys is the sorted key set: exactly what v2.yaml documents.
func metaKeys(meta map[string]any) string {
	keys := make([]string, 0, len(meta))
	for key := range meta {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

func TestChatUserAddedNotifiesOnlyTheAddedMembers(t *testing.T) {
	pool := newMembershipTestPool(t)
	fixture := seedMembershipFixture(t, pool)
	repo := NewMembershipNotificationRepo(pool)

	row := func(recipient int64) notifications.ChatUserAdded {
		return notifications.ChatUserAdded{
			ProjectID: objectids.ProjectIDFromTestNumber(uint64(fixture.project)), RecipientUserID: recipient, ActorUserID: fixture.actor,
			ConversationUUID: "11111111-2222-3333-4444-555555555555", ConversationName: "Release plan",
		}
	}
	if err := repo.NotifyChatUsersAdded(context.Background(), []notifications.ChatUserAdded{
		row(fixture.member), row(fixture.member), row(fixture.actor), row(fixture.stranger), row(fixture.system),
	}); err != nil {
		t.Fatalf("notify: %v", err)
	}

	written := readNotifications(t, pool, fixture.project)
	if len(written) != 1 || written[0].userID != fixture.member {
		t.Fatalf("want one row for the added member only, got %+v", written)
	}
	got := written[0]
	if got.eventType != "chat_user_added" {
		t.Fatalf("event_type = %q", got.eventType)
	}
	if keys := metaKeys(got.meta); keys != "actor,conversation_id,conversation_name,initiator_name,message,project_id,project_name" {
		t.Fatalf("meta keys = %s", keys)
	}
	want := map[string]any{
		"conversation_id":   "11111111-2222-3333-4444-555555555555",
		"conversation_name": "Release plan",
		"project_name":      "QA [Team]",
		"initiator_name":    "Alice Actor",
		"message":           "Alice Actor added you to [Release plan]() in the QA (Team) project.",
	}
	for key, value := range want {
		if got.meta[key] != value {
			t.Errorf("meta.%s = %v, want %v", key, got.meta[key], value)
		}
	}
	if got.meta["project_id"] != float64(fixture.project) {
		t.Errorf("meta.project_id = %v", got.meta["project_id"])
	}
	actor, _ := got.meta["actor"].(map[string]any)
	if actor["id"] != float64(fixture.actor) || actor["name"] != "Alice Actor" {
		t.Errorf("meta.actor = %v", got.meta["actor"])
	}
}

func TestUserAddedToProjectNotifiesTheNewMember(t *testing.T) {
	pool := newMembershipTestPool(t)
	fixture := seedMembershipFixture(t, pool)
	repo := NewMembershipNotificationRepo(pool)

	if err := repo.NotifyUsersAddedToProject(context.Background(), []notifications.UserAddedToProject{
		{ProjectID: objectids.ProjectIDFromTestNumber(uint64(fixture.project)), RecipientUserID: fixture.member, ActorUserID: fixture.actor},
		{ProjectID: objectids.ProjectIDFromTestNumber(uint64(fixture.project)), RecipientUserID: fixture.actor, ActorUserID: fixture.actor},
		// Not a member: an id alone never reaches a bell.
		{ProjectID: objectids.ProjectIDFromTestNumber(uint64(fixture.project)), RecipientUserID: fixture.stranger, ActorUserID: fixture.actor},
	}); err != nil {
		t.Fatalf("notify: %v", err)
	}

	written := readNotifications(t, pool, fixture.project)
	if len(written) != 1 || written[0].userID != fixture.member {
		t.Fatalf("want one row for the new member only, got %+v", written)
	}
	got := written[0]
	if got.eventType != "user_was_added_to_some_project_as_teammate" {
		t.Fatalf("event_type = %q", got.eventType)
	}
	if keys := metaKeys(got.meta); keys != "actor,initiator_name,message,project_id,project_name" {
		t.Fatalf("meta keys = %s", keys)
	}
	if got.meta["message"] != "You have been added to [QA (Team)]() project." {
		t.Errorf("meta.message = %v", got.meta["message"])
	}
	if got.meta["project_name"] != "QA [Team]" || got.meta["project_id"] != float64(fixture.project) {
		t.Errorf("meta = %v", got.meta)
	}
	actor, _ := got.meta["actor"].(map[string]any)
	if actor["id"] != float64(fixture.actor) || actor["name"] != "Alice Actor" {
		t.Errorf("meta.actor = %v", got.meta["actor"])
	}
}
