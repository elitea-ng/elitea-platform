package agentidentity

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentidentity"
)

// choiceReads records what the handler asked the store for.
type choiceReads struct {
	calls []string
	page  domain.ChoicePage
}

func (c *choiceReads) Projects(_ context.Context, query string, limit, offset int) (domain.ChoicePage, error) {
	c.calls = append(c.calls, "projects:"+query+":"+itoa(limit)+":"+itoa(offset))
	return c.page, nil
}

func (c *choiceReads) Agents(_ context.Context, project objectids.ProjectID, query string, limit, offset int) (domain.ChoicePage, error) {
	c.calls = append(c.calls, "agents:"+project.String()+":"+query+":"+itoa(limit)+":"+itoa(offset))
	return c.page, nil
}

func (c *choiceReads) Versions(_ context.Context, project objectids.ProjectID, application objectids.ApplicationID, query string, limit, offset int) (domain.ChoicePage, error) {
	c.calls = append(c.calls, "versions:"+project.String()+":"+application.String()+":"+query+":"+itoa(limit)+":"+itoa(offset))
	return c.page, nil
}

func itoa(n int) string { return strconv.Itoa(n) }

// choiceRouter mounts the route behind the gate router.go uses: any of the
// four read permissions of the identity and mandate pages.
func choiceRouter(t *testing.T, reads Choices, permissions ...string) http.Handler {
	t.Helper()
	h, err := New(&fakeService{})
	if err != nil {
		t.Fatal(err)
	}
	h.WithChoices(reads)
	resolver := grants{userID: objectids.UserIDFromTestNumber(42), permissions: permissions}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: "token-7"})))
		})
	})
	r.Route("/api/v2/console", func(r chi.Router) {
		r.With(apimw.RequireCentralPermissions(resolver, auth.PermissionModeAdministration,
			PermissionBindingsManage, PermissionBindingsApprove, PermissionMandatesManage, PermissionMandatesApprove)).
			Get("/agent_identities/choices", h.ChoicesOf)
	})
	return r
}

const (
	choiceProject = "00000000-0000-4000-8000-000000000007"
	choiceAgent   = "00000000-0000-4000-8000-000000000003"
	choicesPath   = "/api/v2/console/agent_identities/choices"
)

// Each of the four page permissions opens it; a project member's ordinary
// grants, and a caller with none, are refused before the store is asked.
func TestChoicesAreForTheGovernancePagesOnly(t *testing.T) {
	for _, permission := range []string{PermissionBindingsManage, PermissionBindingsApprove, PermissionMandatesManage, PermissionMandatesApprove} {
		reads := &choiceReads{page: domain.ChoicePage{Rows: []domain.Choice{{ID: choiceProject, Name: "Alpha"}}}}
		if got := serve(choiceRouter(t, reads, permission), http.MethodGet, choicesPath+"?kind=project", ""); got.Code != http.StatusOK {
			t.Errorf("%s: %d %s", permission, got.Code, got.Body)
		}
	}
	reads := &choiceReads{}
	for _, held := range [][]string{nil, {"models.applications.applications.view"}, {"models.credentials.governed.manage"}} {
		if got := serve(choiceRouter(t, reads, held...), http.MethodGet, choicesPath+"?kind=project", "").Code; got != http.StatusForbidden {
			t.Errorf("%v: %d, want 403", held, got)
		}
	}
	if len(reads.calls) != 0 {
		t.Fatalf("a refused caller reached the store: %v", reads.calls)
	}
}

// The page is bounded: a limit over the bound, a negative offset and a long
// search are refused, and the store gets exactly what was asked.
func TestChoicesArePagedAndBounded(t *testing.T) {
	reads := &choiceReads{page: domain.ChoicePage{Rows: []domain.Choice{}, HasMore: true}}
	router := choiceRouter(t, reads, PermissionBindingsManage)
	for _, query := range []string{"kind=project&limit=51", "kind=project&limit=0", "kind=project&offset=-1", "kind=project&limit=x",
		"kind=project&q=" + strings.Repeat("a", 101), "kind=nothing", ""} {
		if got := serve(router, http.MethodGet, choicesPath+"?"+query, "").Code; got != http.StatusBadRequest {
			t.Errorf("%q = %d, want 400", query, got)
		}
	}
	if len(reads.calls) != 0 {
		t.Fatalf("a refused request reached the store: %v", reads.calls)
	}
	rec := serve(router, http.MethodGet, choicesPath+"?kind=project&q=al&limit=50&offset=50", "")
	if rec.Code != http.StatusOK || len(reads.calls) != 1 || reads.calls[0] != "projects:al:50:50" {
		t.Fatalf("%d %s %v", rec.Code, rec.Body, reads.calls)
	}
	var page domain.ChoicePage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || !page.HasMore || page.Rows == nil {
		t.Fatalf("a page says has_more and never a null list: %s", rec.Body)
	}
	serve(router, http.MethodGet, choicesPath+"?kind=project", "")
	if reads.calls[1] != "projects::25:0" {
		t.Fatalf("the default page is 25 from the start: %v", reads.calls)
	}
}

// An agent is read inside the one project that is named, a version inside the
// one agent: ids that are not GUIDs answer an empty page and never a 500, and
// the store is not asked for them.
func TestChoicesStayInsideTheNamedProjectAndAgent(t *testing.T) {
	reads := &choiceReads{page: domain.ChoicePage{Rows: []domain.Choice{{ID: choiceAgent, Name: "Writer"}}}}
	router := choiceRouter(t, reads, PermissionMandatesApprove)
	if got := serve(router, http.MethodGet, choicesPath+"?kind=agent&project_id="+choiceProject, ""); got.Code != http.StatusOK || reads.calls[0] != "agents:"+choiceProject+"::25:0" {
		t.Fatalf("%d %v", got.Code, reads.calls)
	}
	if got := serve(router, http.MethodGet, choicesPath+"?kind=version&project_id="+choiceProject+"&application_id="+choiceAgent, ""); got.Code != http.StatusOK || reads.calls[1] != "versions:"+choiceProject+":"+choiceAgent+"::25:0" {
		t.Fatalf("%d %v", got.Code, reads.calls)
	}
	before := len(reads.calls)
	for _, query := range []string{"kind=agent&project_id=7", "kind=agent&project_id=not-a-guid", "kind=version&project_id=" + choiceProject + "&application_id=5", "kind=version&project_id=x&application_id=" + choiceAgent} {
		rec := serve(router, http.MethodGet, choicesPath+"?"+query, "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"rows":[]`) {
			t.Errorf("%q = %d %s, want an empty page", query, rec.Code, rec.Body)
		}
	}
	for _, query := range []string{"kind=agent", "kind=version&project_id=" + choiceProject} {
		if got := serve(router, http.MethodGet, choicesPath+"?"+query, "").Code; got != http.StatusBadRequest {
			t.Errorf("%q = %d, want 400", query, got)
		}
	}
	if len(reads.calls) != before {
		t.Fatalf("an unknown id reached the store: %v", reads.calls[before:])
	}
}

// A row has an id, a name and one word, and nothing that could carry a
// credential or a definition.
func TestChoiceRowsCarryNoSettings(t *testing.T) {
	reads := &choiceReads{page: domain.ChoicePage{Rows: []domain.Choice{{ID: choiceAgent, Name: "Writer", Detail: "published"}}}}
	rec := httptest.NewRecorder()
	choiceRouter(t, reads, PermissionBindingsManage).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, choicesPath+"?kind=agent&project_id="+choiceProject, nil))
	var body struct {
		Rows []map[string]any `json:"rows"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Rows) != 1 {
		t.Fatalf("%s", rec.Body)
	}
	for key := range body.Rows[0] {
		if key != "id" && key != "name" && key != "detail" {
			t.Errorf("a row has a %q field", key)
		}
	}
}
