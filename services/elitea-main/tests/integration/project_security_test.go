package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	v2toolkits "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/savedvalue"
)

func seedProjectMember(t *testing.T, db *dbtest.Database, projectID objectids.ProjectID, userID int64) {
	t.Helper()
	db.CreateProject(t, projectID, "integration-project")
	var roleID int
	if err := db.Pool.QueryRow(t.Context(), `
		INSERT INTO auth_core__project_role (project_id, name) VALUES ($1, 'editor')
		ON CONFLICT (project_id, name) DO UPDATE SET name = EXCLUDED.name
		RETURNING id`, projectID).Scan(&roleID); err != nil {
		t.Fatalf("seed project role: %v", err)
	}
	db.Exec(t, `
		INSERT INTO auth_core__project_user_role (project_id, user_id, role_id)
		VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, projectID, userID, roleID)
}

func requestWithUser(method, path, userID string) *http.Request {
	req := httptest.NewRequest(method, path, nil)
	return req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: userID}))
}

func TestProjectAuthorizationAndToolkitRedaction(t *testing.T) {
	db := dbtest.New(t)
	pool := db.Pool
	project := objectids.ProjectIDFromTestNumber(2)
	member := db.SeedUser(t, "integration@example.test", "Integration User")
	memberID := strconv.FormatInt(member, 10)
	seedProjectMember(t, db, project, member)

	r := chi.NewRouter()
	r.With(apimw.RequireProjectAccess(pool)).Get("/projects/{projectID}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	allowed := httptest.NewRecorder()
	r.ServeHTTP(allowed, requestWithUser(http.MethodGet, "/projects/"+project.String(), memberID))
	if allowed.Code != http.StatusNoContent {
		t.Fatalf("member status = %d, want %d", allowed.Code, http.StatusNoContent)
	}

	denied := httptest.NewRecorder()
	r.ServeHTTP(denied, requestWithUser(http.MethodGet, "/projects/"+dbtest.DefaultProject.String(), memberID))
	if denied.Code != http.StatusForbidden {
		t.Fatalf("cross-project status = %d, want %d", denied.Code, http.StatusForbidden)
	}

	db.SeedToolkit(t, project, dbtest.ToolkitSeed{
		Name:     "private-toolkit",
		Settings: json.RawMessage(`{"repository":"EliteaAI/elitea-platform","access_token":"must-not-leak"}`),
		AuthorID: member,
	})
	h := v2toolkits.NewHandler(pool)
	toolkitRouter := chi.NewRouter()
	toolkitRouter.Get("/tools/{projectID}", h.List)
	result := httptest.NewRecorder()
	toolkitRouter.ServeHTTP(result, httptest.NewRequest(http.MethodGet, "/tools/"+project.String(), nil))
	if result.Code != http.StatusOK {
		t.Fatalf("toolkit listing status = %d, want %d", result.Code, http.StatusOK)
	}
	var body struct {
		Rows []struct {
			Settings map[string]any `json:"settings"`
		} `json:"rows"`
	}
	if strings.Contains(result.Body.String(), "must-not-leak") {
		t.Fatal("toolkit access token leaked in listing")
	}
	if err := json.NewDecoder(result.Body).Decode(&body); err != nil {
		t.Fatalf("decode toolkit listing: %v", err)
	}
	if len(body.Rows) != 1 || body.Rows[0].Settings["repository"] != "EliteaAI/elitea-platform" {
		t.Fatalf("unexpected toolkit listing: %#v", body)
	}
	if token := body.Rows[0].Settings["access_token"]; token != savedvalue.Mark {
		t.Fatalf("access_token = %v, want the mark of a saved value", token)
	}
}
