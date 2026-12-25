package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/entityfolders"
)

type entityFolderStub struct{ calls int }

func (s *entityFolderStub) List(context.Context, string, entityfolders.Kind) ([]entityfolders.Folder, error) {
	s.calls++
	return []entityfolders.Folder{}, nil
}

func (s *entityFolderStub) Create(_ context.Context, _ string, k entityfolders.Kind, name string, _ *int) (entityfolders.Folder, error) {
	s.calls++
	return entityfolders.Folder{ID: "1", Kind: k, Name: name, ItemIDs: []objectids.ObjectID{}}, nil
}

func (s *entityFolderStub) Update(_ context.Context, _ string, k entityfolders.Kind, id string, _ *string, _ *int) (entityfolders.Folder, error) {
	s.calls++
	return entityfolders.Folder{ID: id, Kind: k, ItemIDs: []objectids.ObjectID{}}, nil
}

func (s *entityFolderStub) Delete(context.Context, string, entityfolders.Kind, string) error {
	s.calls++
	return nil
}

func (s *entityFolderStub) Rebalance(context.Context, string, entityfolders.Kind) ([]entityfolders.Folder, error) {
	s.calls++
	return nil, nil
}

func (s *entityFolderStub) Move(context.Context, string, entityfolders.Kind, objectids.ObjectID, *string, entityfolders.Placement) error {
	s.calls++
	return nil
}

func (s *entityFolderStub) Pinned(context.Context, string, entityfolders.Kind) ([]objectids.ObjectID, error) {
	s.calls++
	return nil, nil
}

func (s *entityFolderStub) SetPin(context.Context, string, entityfolders.Kind, objectids.ObjectID, bool) error {
	s.calls++
	return nil
}

func entityFolderRouter(gate func(string) func(http.Handler) http.Handler) (chi.Router, *entityFolderStub) {
	stub := &entityFolderStub{}
	r := chi.NewRouter()
	registerEntityFolderRoutes(r, entityfolders.NewHandler(stub), gate)
	return r, stub
}

func serveEntityFolder(r http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(method, path, bytes.NewBufferString(body)))
	return rec
}

// Every kind is gated by the permissions of ITS list, and a write is never gated
// by the list permission: create makes a folder, update does the rest.
func TestEntityFolderRoutesAskEachKindForItsOwnPermission(t *testing.T) {
	var asked []string
	gate := func(permission string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked = append(asked, permission)
				next.ServeHTTP(w, r)
			})
		}
	}
	router, _ := entityFolderRouter(gate)
	for kind, perms := range entityFolderPermissions {
		base := "/entity_folders/prompt_lib/00000000-0000-0000-0000-000000000007/" + string(kind)
		for _, tc := range []struct{ method, path, body, want string }{
			{http.MethodGet, base, "", perms.list},
			{http.MethodPost, base, `{"name":"A"}`, perms.create},
			{http.MethodPut, base + "/3", `{"name":"B"}`, perms.update},
			{http.MethodDelete, base + "/3", "", perms.update},
			{http.MethodPut, base + "/items/00000000-0000-0000-0000-000000000005", `{"folder_id":"00000000-0000-0000-0000-000000000003"}`, perms.update},
		} {
			asked = nil
			rec := serveEntityFolder(router, tc.method, tc.path, tc.body)
			if rec.Code >= 400 {
				t.Fatalf("%s %s: status %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
			}
			if len(asked) != 1 || asked[0] != tc.want {
				t.Fatalf("%s %s asked %v, want exactly [%s]", tc.method, tc.path, asked, tc.want)
			}
		}
	}
}

func TestEntityFolderRoutesPermissionsAreTheListsOwn(t *testing.T) {
	want := map[entityfolders.Kind][3]string{
		entityfolders.KindAgent:    {"models.applications.applications.list", "models.applications.applications.create", "models.applications.application.update"},
		entityfolders.KindPipeline: {"models.applications.applications.list", "models.applications.applications.create", "models.applications.application.update"},
		entityfolders.KindSkill:    {"models.applications.skills.list", "models.applications.skills.create", "models.applications.skills.update"},
		entityfolders.KindToolkit:  {"models.applications.tools.list", "models.applications.tools.create", "models.applications.tool.update"},
		entityfolders.KindMCP:      {"models.applications.tools.list", "models.applications.tools.create", "models.applications.tool.update"},
	}
	if len(entityFolderPermissions) != len(entityfolders.Kinds) {
		t.Fatalf("a kind has no permissions: %d of %d", len(entityFolderPermissions), len(entityfolders.Kinds))
	}
	for kind, perms := range want {
		got := entityFolderPermissions[kind]
		if got.list != perms[0] || got.create != perms[1] || got.update != perms[2] {
			t.Fatalf("%s: %+v, want %v", kind, got, perms)
		}
	}
}

// A denied caller never reaches the handler. An unknown kind is refused by the
// project gate like any other path (a foreign caller learns nothing), and only a
// caller the gate admits gets its 404; neither reaches the repository.
func TestEntityFolderRoutesRefuseBeforeTheHandlerRuns(t *testing.T) {
	deny := func(string) func(http.Handler) http.Handler {
		return func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
		}
	}
	router, stub := entityFolderRouter(deny)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/entity_folders/prompt_lib/00000000-0000-0000-0000-000000000007/agent", ""},
		{http.MethodPost, "/entity_folders/prompt_lib/00000000-0000-0000-0000-000000000007/skill", `{"name":"A"}`},
		{http.MethodPut, "/entity_folders/prompt_lib/00000000-0000-0000-0000-000000000007/mcp/00000000-0000-0000-0000-000000000003", `{"name":"B"}`},
		{http.MethodDelete, "/entity_folders/prompt_lib/00000000-0000-0000-0000-000000000007/toolkit/00000000-0000-0000-0000-000000000003", ""},
		{http.MethodPut, "/entity_folders/prompt_lib/00000000-0000-0000-0000-000000000007/pipeline/items/00000000-0000-0000-0000-000000000005", `{}`},
		{http.MethodPut, "/entity_pins/prompt_lib/00000000-0000-0000-0000-000000000007/skill/00000000-0000-0000-0000-000000000005", `{}`},
	} {
		if rec := serveEntityFolder(router, tc.method, tc.path, tc.body); rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s: status %d, want 403", tc.method, tc.path, rec.Code)
		}
	}
	if stub.calls != 0 {
		t.Fatalf("the repository was reached %d times by denied callers", stub.calls)
	}

	unknownKinds := []string{"/entity_folders/prompt_lib/00000000-0000-0000-0000-000000000007/widget", "/entity_folders/prompt_lib/00000000-0000-0000-0000-000000000007/AGENT"}
	for _, path := range unknownKinds {
		if rec := serveEntityFolder(router, http.MethodGet, path, ""); rec.Code != http.StatusForbidden {
			t.Fatalf("GET %s by a denied caller: status %d, want 403 (the project gate runs before the kind check)", path, rec.Code)
		}
	}

	allow := func(string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler { return next }
	}
	router, stub = entityFolderRouter(allow)
	for _, path := range unknownKinds {
		if rec := serveEntityFolder(router, http.MethodGet, path, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s: status %d, want 404", path, rec.Code)
		}
	}
	if stub.calls != 0 {
		t.Fatalf("an unknown kind reached the repository (%d)", stub.calls)
	}
}
