package applications_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
)

// #3742: the REST routes stored any agent_type, so an agent that the runtime
// refuses to run ("Configuration type is not supported") could be created.
func agentTypeRouter(repo applications.Repository) *chi.Mux {
	r := chi.NewRouter()
	h := handler.NewHandler(repo)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(auth.ContextWithUser(req.Context(),
				auth.User{ID: "00000000-0000-0000-0000-000000000001", UserID: "00000000-0000-0000-0000-000000000001", Email: "one@elitea.ai"})))
		})
	})
	r.Post("/api/v2/projects/{projectID}/applications", h.Create)
	r.Post("/versions/prompt_lib/{projectID}/{applicationID}", h.CreateVersion)
	r.Put("/version/prompt_lib/{projectID}/{applicationID}/{versionID}", h.UpdateVersion)
	return r
}

func sendAgentTypeBody(r http.Handler, method, path string, body map[string]any) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestRESTWritesRefuseUnrunnableAgentType(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		body               map[string]any
	}{
		{"create", "POST", "/api/v2/projects/00000000-0000-0000-0000-000000000001/applications", map[string]any{
			"name": "A", "versions": []any{map[string]any{"name": "base", "agent_type": "react"}}}},
		{"version create", "POST", "/versions/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002", map[string]any{"name": "v2", "agent_type": "react"}},
		{"version update", "PUT", "/version/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003", map[string]any{"agent_type": "react"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &recordingRepo{}
			rec := sendAgentTypeBody(agentTypeRouter(repo), tc.method, tc.path, tc.body)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "openai, pipeline") {
				t.Fatalf("status %d body %s; want 400 naming the allowed values", rec.Code, rec.Body.String())
			}
			if repo.lastUpdate.AgentType != "" {
				t.Errorf("the refused write reached the repository: %+v", repo.lastUpdate)
			}
		})
	}
}

func TestRESTWritesAdmitRunnableAgentType(t *testing.T) {
	for _, agentType := range []string{"openai", "pipeline"} {
		repo := &recordingRepo{}
		rec := sendAgentTypeBody(agentTypeRouter(repo), "PUT", "/version/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003", map[string]any{"agent_type": agentType})
		if rec.Code != http.StatusCreated || repo.lastUpdate.AgentType != agentType {
			t.Errorf("%s: status %d, stored %q", agentType, rec.Code, repo.lastUpdate.AgentType)
		}
	}
}

// `agent` is the runtime's name for the plain agent; the REST routes accept it
// and store `openai`, as import does.
func TestRESTWritesStoreTheRuntimeAliasAsOpenai(t *testing.T) {
	repo := &recordingRepo{}
	rec := sendAgentTypeBody(agentTypeRouter(repo), "PUT", "/version/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003", map[string]any{"agent_type": "agent"})
	if rec.Code != http.StatusCreated || repo.lastUpdate.AgentType != "openai" {
		t.Fatalf("status %d, stored %q; want 201 and openai", rec.Code, repo.lastUpdate.AgentType)
	}
}
