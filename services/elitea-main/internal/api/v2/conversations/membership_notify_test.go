package conversations_test

// Issue 3706: a user another user adds to a conversation is told.

import (
	"bytes"
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type recordingNotifier struct {
	chat    []notifications.ChatUserAdded
	project []notifications.UserAddedToProject
	err     error
}

func (n *recordingNotifier) NotifyChatUsersAdded(_ context.Context, rows []notifications.ChatUserAdded) error {
	n.chat = append(n.chat, rows...)
	return n.err
}

func (n *recordingNotifier) NotifyUsersAddedToProject(_ context.Context, rows []notifications.UserAddedToProject) error {
	n.project = append(n.project, rows...)
	return n.err
}

func addParticipantsAs(t *testing.T, h *conversations.Handler, actor string, body string) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/projects/00000000-0000-0000-0000-000000000007/conversations/conv-1/participants", bytes.NewBufferString(body))
	req = req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: actor, UserID: actor}))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	newRouter(h).ServeHTTP(w, req)
	return w.Code
}

func participantRepo(existing ...int) *mockRepo {
	listed := make([]conversations.Participant, 0, len(existing))
	for index, id := range existing {
		listed = append(listed, conversations.Participant{ID: objectids.ParticipantIDFromTestNumber(uint64(100 + index)), EntityName: "user", EntityMeta: map[string]any{"id": objectids.UserIDFromTestNumber(uint64(id)).String()}})
	}
	return &mockRepo{
		addParticipantsFn: func(_ context.Context, _, _ string, bodies []map[string]any) ([]objectids.ParticipantID, error) {
			ids := make([]objectids.ParticipantID, len(bodies))
			for index := range bodies {
				ids[index] = objectids.ParticipantIDFromTestNumber(uint64(200 + index))
			}
			return ids, nil
		},
		listParticipantsFn: func(_ context.Context, _, _ string) ([]conversations.Participant, error) {
			return listed, nil
		},
		getFn: func(_ context.Context, _, _ string) (conversations.Conversation, error) {
			return conversations.Conversation{ID: "1", UUID: "conv-uuid", Name: "Release plan"}, nil
		},
	}
}

func TestAddParticipantTellsTheNewUsersOnly(t *testing.T) {
	notifier := &recordingNotifier{}
	// User 1 is the actor and already a participant; 2 is already one too.
	h := conversations.NewHandler(participantRepo(1, 2)).WithMembershipNotifier(notifier)
	body := `[{"entity_name":"user","entity_meta":{"id":"00000000-0000-0000-0000-000000000002"}},{"entity_name":"user","entity_meta":{"id":"00000000-0000-0000-0000-000000000003"}},` +
		`{"entity_name":"user","entity_meta":{"id":"00000000-0000-0000-0000-000000000003"}},{"entity_name":"user","entity_meta":{"id":"00000000-0000-0000-0000-000000000001"}},` +
		`{"entity_name":"llm","entity_meta":{"model_name":"m"}}]`
	if code := addParticipantsAs(t, h, objectids.UserIDFromTestNumber(1).String(), body); code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if len(notifier.chat) != 1 {
		t.Fatalf("want one notification (user 3), got %+v", notifier.chat)
	}
	got := notifier.chat[0]
	want := notifications.ChatUserAdded{
		ProjectID: objectids.ProjectIDFromTestNumber(7), RecipientUserID: objectids.UserIDFromTestNumber(3), ActorUserID: objectids.UserIDFromTestNumber(1), ConversationUUID: "conv-uuid", ConversationName: "Release plan",
	}
	if got != want {
		t.Fatalf("row = %+v, want %+v", got, want)
	}
}

func TestAddParticipantWithoutAUserTellsNobody(t *testing.T) {
	notifier := &recordingNotifier{}
	repo := participantRepo()
	repo.listParticipantsFn = func(context.Context, string, string) ([]conversations.Participant, error) {
		return nil, nil
	}
	h := conversations.NewHandler(repo).WithMembershipNotifier(notifier)
	if code := addParticipantsAs(t, h, objectids.UserIDFromTestNumber(1).String(), `[{"entity_name":"dummy","entity_meta":{}}]`); code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if len(notifier.chat) != 0 {
		t.Fatalf("want no notification, got %+v", notifier.chat)
	}
}

func TestAddParticipantFailedAddTellsNobody(t *testing.T) {
	notifier := &recordingNotifier{}
	repo := participantRepo()
	repo.addParticipantsFn = func(context.Context, string, string, []map[string]any) ([]objectids.ParticipantID, error) {
		return nil, errors.New("refused")
	}
	h := conversations.NewHandler(repo).WithMembershipNotifier(notifier)
	if code := addParticipantsAs(t, h, objectids.UserIDFromTestNumber(1).String(), `[{"entity_name":"user","entity_meta":{"id":"00000000-0000-0000-0000-000000000003"}}]`); code == http.StatusOK {
		t.Fatalf("status = %d, want a failure", code)
	}
	if len(notifier.chat) != 0 {
		t.Fatalf("want no notification, got %+v", notifier.chat)
	}
}

// A notification that cannot be written costs the notification, not the add.
func TestAddParticipantSucceedsWhenTheNotificationFails(t *testing.T) {
	notifier := &recordingNotifier{err: errors.New("database down")}
	h := conversations.NewHandler(participantRepo()).WithMembershipNotifier(notifier)
	if code := addParticipantsAs(t, h, objectids.UserIDFromTestNumber(1).String(), `[{"entity_name":"user","entity_meta":{"id":"00000000-0000-0000-0000-000000000003"}}]`); code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if len(notifier.chat) != 1 || notifier.chat[0].RecipientUserID != objectids.UserIDFromTestNumber(3) {
		t.Fatalf("want an attempt for user 3, got %+v", notifier.chat)
	}
}

func TestCreateTellsTheOtherUsersItWasCreatedWith(t *testing.T) {
	notifier := &recordingNotifier{}
	repo := &mockRepo{
		createFn: func(_ context.Context, projectID string, conv conversations.Conversation) (conversations.Conversation, error) {
			conv.ID, conv.UUID, conv.ProjectID = "5", "new-uuid", projectID
			return conv, nil
		},
	}
	h := conversations.NewHandler(repo).WithMembershipNotifier(notifier)
	body := `{"name":"Kick-off","participants":[{"entity_name":"user","entity_meta":{"id":"00000000-0000-0000-0000-000000000004"}},` +
		`{"entity_name":"user","entity_meta":{"id":"00000000-0000-0000-0000-000000000001"}}]}`
	req := httptest.NewRequest(http.MethodPost, "/projects/00000000-0000-0000-0000-000000000007/conversations/", bytes.NewBufferString(body))
	req = req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000001", UserID: "00000000-0000-0000-0000-000000000001"}))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	newRouter(h).ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	want := []notifications.ChatUserAdded{{
		ProjectID: objectids.ProjectIDFromTestNumber(7), RecipientUserID: objectids.UserIDFromTestNumber(4), ActorUserID: objectids.UserIDFromTestNumber(1), ConversationUUID: "new-uuid", ConversationName: "Kick-off",
	}}
	if len(notifier.chat) != 1 || notifier.chat[0] != want[0] {
		t.Fatalf("rows = %+v, want %+v", notifier.chat, want)
	}
}
