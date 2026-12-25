package toolkits_test

// Who an Inventory toolkit's automatic refresh runs as, on every write path
// that goes through the toolkit handler (issue 4213, review round 1): the
// person who saved it, as the authenticated principal, never a client field.

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	refreshapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/inventoryrefresh"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// grantStore is the table of confirmations, in memory.
type grantStore struct {
	mu     sync.Mutex
	grants map[refreshapp.Key]refreshapp.Grant
}

func (g *grantStore) Grant(_ context.Context, key refreshapp.Key) (refreshapp.Grant, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	grant, ok := g.grants[key]
	return grant, ok, nil
}
func (g *grantStore) Put(_ context.Context, grant refreshapp.Grant) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.grants[grant.Key] = grant
	return nil
}
func (g *grantStore) Keep(_ context.Context, project objectids.ProjectID, toolkit objectids.ToolkitID, keep []objectids.ToolkitID) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	for key := range g.grants {
		if key.ProjectID != project || key.ToolkitID != toolkit {
			continue
		}
		kept := false
		for _, id := range keep {
			kept = kept || id == key.SourceID
		}
		if !kept {
			delete(g.grants, key)
		}
	}
	return nil
}
func (g *grantStore) SourceRow(context.Context, objectids.ProjectID, objectids.ToolkitID) (string, map[string]any, bool, error) {
	return "github", map[string]any{"repository": "o/r"}, true, nil
}

// inventoryRepo keeps one Inventory toolkit row.
type inventoryRepo struct {
	toolkits.Repository
	settings map[string]any
}

func (r *inventoryRepo) CreateToolkit(_ context.Context, _ string, body map[string]any) (map[string]any, error) {
	r.settings, _ = body["settings"].(map[string]any)
	return map[string]any{"id": objectids.ToolkitIDFromTestNumber(40).String(), "type": "inventory", "settings": r.settings}, nil
}
func (r *inventoryRepo) UpdateToolkit(_ context.Context, _, _ string, body map[string]any) (map[string]any, error) {
	if settings, ok := body["settings"].(map[string]any); ok {
		r.settings = settings
	}
	return map[string]any{"id": objectids.ToolkitIDFromTestNumber(40).String(), "type": "inventory", "settings": r.settings}, nil
}
func (r *inventoryRepo) GetToolkit(_ context.Context, _, _ string) (map[string]any, error) {
	return map[string]any{"id": objectids.ToolkitIDFromTestNumber(40).String(), "type": "inventory", "settings": r.settings}, nil
}

// inventorySchemas describes the Inventory type the way the provider hub does.
type inventorySchemas struct{}

func (inventorySchemas) ListToolkitTypeSchemas(context.Context) (map[string]map[string]any, error) {
	return map[string]map[string]any{"inventory": {"properties": map[string]any{
		"sources": map[string]any{"type": "array"}, "source_configs": map[string]any{"type": "object"}}}}, nil
}

func newGrantRouter(t *testing.T) (http.Handler, *grantStore) {
	t.Helper()
	store := &grantStore{grants: map[refreshapp.Key]refreshapp.Grant{}}
	recorder := refreshapp.Recorder{Store: store, Now: func() time.Time { return time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC) }}
	handler := toolkits.NewHandlerWithRepo(&inventoryRepo{}, toolkits.WithCatalogue(pinnedCatalogue(t)),
		toolkits.WithDynamicTypeSchemas(inventorySchemas{}), toolkits.WithInventoryRefreshGrants(recorder))
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.Header.Get("X-Test-User")
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), auth.User{ID: id, UserID: id, AuthType: "user"})))
		})
	})
	router.With(toolkits.SignedInCaller).Post("/tools/prompt_lib/{projectID}", handler.Create)
	router.Put("/tool/prompt_lib/{projectID}/{toolkitID}", handler.Update)
	router.Patch("/tool/prompt_lib/{projectID}/{toolkitID}", handler.Update)
	return router, store
}

func send(t *testing.T, router http.Handler, method, path, user, payload string) {
	t.Helper()
	request := httptest.NewRequest(method, path, bytes.NewBufferString(payload))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Test-User", user)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code >= 300 {
		t.Fatalf("%s %s = %d: %s", method, path, recorder.Code, recorder.Body.String())
	}
}

func inventoryBody(entry string) string {
	source := objectids.ToolkitIDFromTestNumber(41).String()
	return `{"name":"kg","type":"inventory","settings":{"sources":["` + source + `"],"source_configs":{"` + source + `":` + entry + `}}}`
}

var refreshKey = refreshapp.Key{ProjectID: objectids.ProjectIDFromTestNumber(7), ToolkitID: objectids.ToolkitIDFromTestNumber(40), SourceID: objectids.ToolkitIDFromTestNumber(41)}

func actorOf(store *grantStore) objectids.UserID {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.grants[refreshKey].ActorUserID
}

// Create, PUT and PATCH (the web app, API tokens and the administration MCP
// share this handler) record the person who saved with the switch on, and a
// client field that names a person is not read.
func TestEveryWriteThroughTheHandlerRecordsThePersonWhoSavedIt(t *testing.T) {
	for _, method := range []string{http.MethodPut, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			router, store := newGrantRouter(t)
			// Create by 100 with a client that tries to name someone else.
			send(t, router, http.MethodPost, "/tools/prompt_lib/00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000100",
				inventoryBody(`{"auto_refresh":true,"actor_user_id":"00000000-0000-0000-0000-000000000001","enabled_by":1,"author_id":"00000000-0000-0000-0000-000000000001"}`))
			if got := actorOf(store); got != objectids.UserIDFromTestNumber(100) {
				t.Fatalf("created by 100, runs as %s", got)
			}
			// Saved by 200 without changing what is read: still 100.
			send(t, router, method, "/tool/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000040", "00000000-0000-0000-0000-000000000200",
				inventoryBody(`{"auto_refresh":true,"actor_user_id":"00000000-0000-0000-0000-000000000001","enabled_by":1,"author_id":"00000000-0000-0000-0000-000000000001"}`))
			if got := actorOf(store); got != objectids.UserIDFromTestNumber(100) {
				t.Fatalf("a save that changed nothing moved the authority to %s", got)
			}
			// Saved by 200 with another branch: 200 is the person it runs as.
			send(t, router, method, "/tool/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000040", "00000000-0000-0000-0000-000000000200", inventoryBody(`{"auto_refresh":true,"branch":"other"}`))
			if got := actorOf(store); got != objectids.UserIDFromTestNumber(200) {
				t.Fatalf("a branch change by 200 runs as %s", got)
			}
			// 300 switches it off and 400 on again: 400.
			send(t, router, method, "/tool/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000040", "00000000-0000-0000-0000-000000000300", inventoryBody(`{"auto_refresh":false,"branch":"other"}`))
			if got := actorOf(store); got != (objectids.UserID{}) {
				t.Fatalf("a source switched off kept %s", got)
			}
			send(t, router, method, "/tool/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000040", "00000000-0000-0000-0000-000000000400", inventoryBody(`{"auto_refresh":true,"branch":"other"}`))
			if got := actorOf(store); got != objectids.UserIDFromTestNumber(400) {
				t.Fatalf("switched on again by 400, runs as %s", got)
			}
		})
	}
}

// A rename carries no settings and records nothing.
func TestARenameRecordsNobody(t *testing.T) {
	router, store := newGrantRouter(t)
	send(t, router, http.MethodPost, "/tools/prompt_lib/00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000100", inventoryBody(`{"auto_refresh":true}`))
	send(t, router, http.MethodPatch, "/tool/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000040", "00000000-0000-0000-0000-000000000200", `{"name":"renamed"}`)
	if got := actorOf(store); got != objectids.UserIDFromTestNumber(100) {
		t.Fatalf("a rename by 200 moved the authority to %s", got)
	}
}
