package credentialgrants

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
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentidentity"
)

type toolkitReads struct {
	calls []string
	page  agentidentity.ChoicePage
}

func (t *toolkitReads) Toolkits(_ context.Context, project objectids.ProjectID, query string, limit, offset int) (agentidentity.ChoicePage, error) {
	t.calls = append(t.calls, project.String()+":"+query+":"+strconv.Itoa(limit)+":"+strconv.Itoa(offset))
	return t.page, nil
}

func toolkitRouter(reads ToolkitChoices) chi.Router {
	h := &Handler{}
	h.WithToolkitChoices(reads)
	r := chi.NewRouter()
	r.Get("/projects/{projectID}/credential_grants/toolkits", h.ToolkitsOf)
	return r
}

const toolkitProject = "00000000-0000-4000-8000-000000000007"

// Only the project of the path is read, and the page is bounded: the gate of
// the route (the grant list's) resolves the caller's permission in that same
// project, so a project the caller cannot see is refused before this runs.
func TestToolkitChoicesReadOnlyThePathProjectInBoundedPages(t *testing.T) {
	reads := &toolkitReads{page: agentidentity.ChoicePage{Rows: []agentidentity.Choice{{ID: toolkitProject, Name: "Jira", Detail: "jira"}}, HasMore: true}}
	router := toolkitRouter(reads)
	do := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	rec := do("/projects/" + toolkitProject + "/credential_grants/toolkits?q=ji&limit=50&offset=100")
	if rec.Code != http.StatusOK || len(reads.calls) != 1 || reads.calls[0] != toolkitProject+":ji:50:100" {
		t.Fatalf("%d %s %v", rec.Code, rec.Body, reads.calls)
	}
	var page agentidentity.ChoicePage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || !page.HasMore || page.Rows[0].Detail != "jira" {
		t.Fatalf("%s", rec.Body)
	}
	for _, query := range []string{"limit=51", "limit=0", "offset=-1", "limit=x", "q=" + strings.Repeat("a", 101)} {
		if got := do("/projects/" + toolkitProject + "/credential_grants/toolkits?" + query).Code; got != http.StatusBadRequest {
			t.Errorf("%q = %d, want 400", query, got)
		}
	}
	// A project that is not a GUID answers an empty page and never asks the store.
	for _, project := range []string{"7", "not-a-guid"} {
		got := do("/projects/" + project + "/credential_grants/toolkits")
		if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"rows":[]`) {
			t.Errorf("project %q = %d %s", project, got.Code, got.Body)
		}
	}
	if len(reads.calls) != 1 {
		t.Fatalf("a refused or unknown request reached the store: %v", reads.calls)
	}
	// The default page, and a handler without the picker.
	do("/projects/" + toolkitProject + "/credential_grants/toolkits")
	if reads.calls[1] != toolkitProject+"::25:0" {
		t.Fatalf("default page: %v", reads.calls)
	}
	bare := chi.NewRouter()
	bare.Get("/projects/{projectID}/credential_grants/toolkits", (&Handler{}).ToolkitsOf)
	rec = httptest.NewRecorder()
	bare.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/projects/"+toolkitProject+"/credential_grants/toolkits", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("without the picker: %d", rec.Code)
	}
}
