package applications_test

// ADR-0050 amendment 3, decision 8: a save audits a change of "Use project
// skills" against what is stored, never a value that stays the same: an
// update against the version's stored value, a new version against the
// application's latest one.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/projectskills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

func TestUpdateVersionAuditsOnlyAChangeOfTheStoredSetting(t *testing.T) {
	pool := newHandlerTestPool(t)
	seedHandlerUser(t, pool, objectids.UserIDFromTestNumber(1), "one@elitea.ai")
	sink := &auditSink{}
	h := handler.NewHandler(repos.NewApplicationsRepo(pool), pool).WithAuditRecorder(sink)
	user := auth.User{ID: "00000000-0000-0000-0000-000000000001", UserID: "00000000-0000-0000-0000-000000000001", Email: "one@elitea.ai"}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(auth.ContextWithUser(req.Context(), user)))
		})
	})
	r.Post("/applications/prompt_lib/{projectID}", h.Create)
	r.Post("/versions/prompt_lib/{projectID}/{applicationID}", h.CreateVersion)
	r.Put("/version/prompt_lib/{projectID}/{applicationID}/{versionID}", h.UpdateVersion)

	// A new agent's first draft is on (the server's default).
	recorder, created := do(t, r, http.MethodPost, "/applications/prompt_lib/00000000-0000-0000-0000-000000000001", map[string]any{
		"name": "skills-agent", "description": "agent", "type": "interface",
		"versions": []any{map[string]any{"name": "base", "agent_type": "agent", "instructions": "Help."}},
	})
	if recorder.Code != http.StatusCreated {
		t.Fatalf("create: %d %v", recorder.Code, created)
	}
	appID := created["id"].(string)
	versionID := created["version_details"].(map[string]any)["id"].(string)
	base := len(sink.events)

	// Saving the stored value again is not a change.
	path := "/version/prompt_lib/00000000-0000-0000-0000-000000000001/" + appID + "/" + versionID
	if rec, body := do(t, r, http.MethodPut, path, map[string]any{"meta": map[string]any{projectskills.MetaKey: true}}); rec.Code >= 300 {
		t.Fatalf("update: %d %v", rec.Code, body)
	}
	if len(sink.events) != base {
		t.Fatalf("an unchanged setting was audited: %+v", sink.events[base:])
	}
	// Turning it off is.
	do(t, r, http.MethodPut, path, map[string]any{"meta": map[string]any{projectskills.MetaKey: false}})
	if len(sink.events) != base+1 || !strings.Contains(sink.events[base].Action, "Turned off") {
		t.Fatalf("events = %+v", sink.events[base:])
	}

	// A new version that keeps the latest's value (off) is not a change;
	// one that turns it on is.
	if rec, body := do(t, r, http.MethodPost, "/versions/prompt_lib/00000000-0000-0000-0000-000000000001/"+appID, map[string]any{"name": "v2", "meta": map[string]any{projectskills.MetaKey: false}}); rec.Code != http.StatusCreated {
		t.Fatalf("create version: %d %v", rec.Code, body)
	}
	if len(sink.events) != base+1 {
		t.Fatalf("a copy that keeps the value was audited: %+v", sink.events[base+1:])
	}
	do(t, r, http.MethodPost, "/versions/prompt_lib/00000000-0000-0000-0000-000000000001/"+appID, map[string]any{"name": "v3", "meta": map[string]any{projectskills.MetaKey: true}})
	if len(sink.events) != base+2 || !strings.Contains(sink.events[base+1].Action, "Turned on") {
		t.Fatalf("events = %+v", sink.events[base+1:])
	}
}
