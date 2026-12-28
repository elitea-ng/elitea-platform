package agentmemory

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// fakeStore answers like repos.AgentMemory for one entry about user 9.
type fakeStore struct {
	filter    repos.AgentMemoryFilter
	asked     []objectids.UserID
	owner     bool
	updated   *repos.AgentMemoryUpdate
	approver  bool
	viewers   []repos.AgentMemoryViewer
	cleared   bool
	approved  []string
	deleteErr error
}

func (f *fakeStore) ListMemory(_ context.Context, _ objectids.ProjectID, _ objectids.ApplicationID, viewer repos.AgentMemoryViewer, filter repos.AgentMemoryFilter) ([]repos.AgentMemoryEntry, int, error) {
	f.viewers, f.filter = append(f.viewers, viewer), filter
	subject, writer := objectids.UserIDFromTestNumber(9), objectids.UserIDFromTestNumber(4)
	return []repos.AgentMemoryEntry{{ID: objectids.ObjectIDFromTestNumber(5), SubjectUserID: &subject, WrittenByUserID: &writer}, {ID: objectids.ObjectIDFromTestNumber(6), WrittenByUserID: &subject}}, 2, nil
}

func (f *fakeStore) PeopleNames(_ context.Context, ids []objectids.UserID) ([]repos.AgentMemoryPerson, error) {
	f.asked = ids
	return []repos.AgentMemoryPerson{}, nil
}

func (f *fakeStore) GetMemory(_ context.Context, _ objectids.ProjectID, _ objectids.ApplicationID, _ objectids.ObjectID, viewer repos.AgentMemoryViewer) (repos.AgentMemoryEntry, error) {
	f.viewers = append(f.viewers, viewer)
	if !viewer.Manager && viewer.UserID != objectids.UserIDFromTestNumber(9) {
		return repos.AgentMemoryEntry{}, repos.ErrAgentMemoryNotFound
	}
	return repos.AgentMemoryEntry{}, nil
}

func (f *fakeStore) UpdateMemory(_ context.Context, _ objectids.ProjectID, _ objectids.ApplicationID, _ objectids.ObjectID, viewer repos.AgentMemoryViewer, approver bool, update repos.AgentMemoryUpdate) (repos.AgentMemoryEntry, error) {
	f.viewers = append(f.viewers, viewer)
	f.approver, f.updated = approver, &update
	return repos.AgentMemoryEntry{}, nil
}

func (f *fakeStore) DeleteMemory(_ context.Context, _ objectids.ProjectID, _ objectids.ApplicationID, _ objectids.ObjectID, viewer repos.AgentMemoryViewer) error {
	f.viewers = append(f.viewers, viewer)
	return f.deleteErr
}

func (f *fakeStore) ClearMemory(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.UserID) (int64, error) {
	f.cleared = true
	return 3, nil
}

func (f *fakeStore) ApproveAllMemory(_ context.Context, _ objectids.ProjectID, _ objectids.ApplicationID, _ repos.AgentMemoryViewer, restoreID string) (repos.AgentMemoryApproveAll, error) {
	f.approved = append(f.approved, restoreID)
	return repos.AgentMemoryApproveAll{Approved: 2, More: true}, nil
}

func (f *fakeStore) SetSubjectOptOut(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.UserID, bool) error {
	return nil
}

func (f *fakeStore) SubjectOptedOut(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.UserID) (bool, error) {
	return false, nil
}

func (f *fakeStore) IsAgentOwner(context.Context, objectids.ProjectID, objectids.ApplicationID, objectids.UserID) (bool, error) {
	return f.owner, nil
}

func serve(t *testing.T, store *fakeStore, held map[string]bool, userID, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	handler := NewHandler(store, func(_ *http.Request, permission string) (bool, error) { return held[permission], nil })
	router := chi.NewRouter()
	router.Get(EntriesPath, handler.List)
	router.Delete(EntriesPath, handler.Clear)
	router.Get(EntryPath, handler.Get)
	router.Patch(EntryPath, handler.Update)
	router.Delete(EntryPath, handler.Delete)
	router.Put(OptOutPath, handler.SetOptOut)
	router.Post(ApprovePath, handler.ApproveAll)
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: userID, UserID: userID, AuthType: "user"}))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func TestAnEntryAboutSomeoneElseIsHidden(t *testing.T) {
	store := &fakeStore{}
	if got := serve(t, store, nil, "00000000-0000-0000-0000-000000000004", http.MethodGet, "/agent_memory/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000011/00000000-0000-0000-0000-000000000005", ""); got.Code != http.StatusNotFound {
		t.Fatalf("member reading another's entry: %d", got.Code)
	}
	if got := serve(t, store, nil, "00000000-0000-0000-0000-000000000009", http.MethodGet, "/agent_memory/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000011/00000000-0000-0000-0000-000000000005", ""); got.Code != http.StatusOK {
		t.Fatalf("the subject reading their entry: %d", got.Code)
	}
	if got := serve(t, store, map[string]bool{UpdatePermission: true}, "00000000-0000-0000-0000-000000000004", http.MethodGet, "/agent_memory/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000011/00000000-0000-0000-0000-000000000005", ""); got.Code != http.StatusOK {
		t.Fatalf("a manager reading it: %d", got.Code)
	}
}

func TestClearNeedsDeleteOrOwnership(t *testing.T) {
	store := &fakeStore{}
	if got := serve(t, store, map[string]bool{UpdatePermission: true}, "00000000-0000-0000-0000-000000000004", http.MethodDelete, "/agent_memory/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000011", ""); got.Code != http.StatusForbidden || store.cleared {
		t.Fatalf("clear by an editor: %d", got.Code)
	}
	if got := serve(t, &fakeStore{owner: true}, nil, "00000000-0000-0000-0000-000000000004", http.MethodDelete, "/agent_memory/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000011", ""); got.Code != http.StatusOK {
		t.Fatalf("clear by the owner: %d", got.Code)
	}
}

func TestDeleteAndApproveUseTheirOwnPermission(t *testing.T) {
	store := &fakeStore{}
	serve(t, store, map[string]bool{UpdatePermission: true}, "00000000-0000-0000-0000-000000000004", http.MethodDelete, "/agent_memory/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000011/00000000-0000-0000-0000-000000000005", "")
	if store.viewers[0].Manager {
		t.Fatal("memory.update alone must not delete other people's entries")
	}
	store = &fakeStore{}
	got := serve(t, store, map[string]bool{UpdatePermission: true}, "00000000-0000-0000-0000-000000000004", http.MethodPatch, "/agent_memory/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000011/00000000-0000-0000-0000-000000000005", `{"status":"active"}`)
	if got.Code != http.StatusOK || store.approver || !store.viewers[0].Manager {
		t.Fatalf("approve without memory.approve: %d approver=%v", got.Code, store.approver)
	}
	store = &fakeStore{}
	serve(t, store, map[string]bool{ApprovePermission: true}, "00000000-0000-0000-0000-000000000004", http.MethodPatch, "/agent_memory/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000011/00000000-0000-0000-0000-000000000005", `{"status":"active"}`)
	if !store.approver {
		t.Fatal("memory.approve approves")
	}
}

func TestUpdateRefusesBadBodies(t *testing.T) {
	for _, body := range []string{`{}`, `{"secret":1}`, `not json`} {
		if got := serve(t, &fakeStore{}, nil, "00000000-0000-0000-0000-000000000009", http.MethodPatch, "/agent_memory/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000011/00000000-0000-0000-0000-000000000005", body); got.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", body, got.Code)
		}
	}
	if got := serve(t, &fakeStore{}, nil, "00000000-0000-0000-0000-000000000009", http.MethodPut, "/agent_memory_opt_out/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000011", `{}`); got.Code != http.StatusBadRequest {
		t.Fatalf("opt out without a value: %d", got.Code)
	}
	if got := serve(t, &fakeStore{}, nil, "00000000-0000-0000-0000-000000000009", http.MethodGet, "/agent_memory/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000011?kind=secret", ""); got.Code != http.StatusBadRequest {
		t.Fatalf("bad kind: %d", got.Code)
	}
}

func TestListFiltersAndNamesItsPeople(t *testing.T) {
	store := &fakeStore{}
	got := serve(t, store, nil, "00000000-0000-0000-0000-000000000009", http.MethodGet,
		"/agent_memory/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000011?source=agent&created_after=2026-11-01T00:00:00Z&created_before=2026-11-08T00:00:00%2B01:00", "")
	if got.Code != http.StatusOK {
		t.Fatalf("filtered list: %d %s", got.Code, got.Body)
	}
	if store.filter.Source != "agent" || store.filter.CreatedAfter.IsZero() || store.filter.CreatedBefore.IsZero() {
		t.Fatalf("filter: %+v", store.filter)
	}
	if len(store.asked) != 2 || store.asked[0] != objectids.UserIDFromTestNumber(4) || store.asked[1] != objectids.UserIDFromTestNumber(9) {
		t.Fatalf("people asked for: %v", store.asked)
	}
	if !strings.Contains(got.Body.String(), `"people":[]`) {
		t.Fatalf("the answer names its people: %s", got.Body)
	}
	for _, query := range []string{"source=bot", "created_after=yesterday"} {
		if got := serve(t, &fakeStore{}, nil, "00000000-0000-0000-0000-000000000009", http.MethodGet, "/agent_memory/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000011?"+query, ""); got.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", query, got.Code)
		}
	}
}

func TestApproveAllNeedsTheRightOfApprovingOne(t *testing.T) {
	const path = "/agent_memory_approvals/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000011"
	user := "00000000-0000-0000-0000-000000000004"
	store := &fakeStore{}
	if got := serve(t, store, map[string]bool{UpdatePermission: true}, user, http.MethodPost, path, ""); got.Code != http.StatusForbidden || len(store.approved) != 0 {
		t.Fatalf("an editor without memory.approve: %d", got.Code)
	}
	store = &fakeStore{}
	got := serve(t, store, map[string]bool{ApprovePermission: true}, user, http.MethodPost, path, "")
	if got.Code != http.StatusOK || len(store.approved) != 1 || !strings.Contains(got.Body.String(), `"more":true`) {
		t.Fatalf("memory.approve: %d %s", got.Code, got.Body.String())
	}
	store = &fakeStore{owner: true}
	if got := serve(t, store, nil, user, http.MethodPost, path, `{"restore_id":"00000000-0000-0000-0000-000000000021"}`); got.Code != http.StatusOK || store.approved[0] != "00000000-0000-0000-0000-000000000021" {
		t.Fatalf("the owner with a restore: %d", got.Code)
	}
	store = &fakeStore{owner: true}
	if got := serve(t, store, nil, user, http.MethodPost, path, `{"restore_id":"nope"}`); got.Code != http.StatusBadRequest || len(store.approved) != 0 {
		t.Fatalf("a bad restore id: %d", got.Code)
	}
}
