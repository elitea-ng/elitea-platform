package toolkits_test

// DEFECT: seven 500 answers in handler.go put the raw `err.Error()` in the
// response body. A pgx error names the database user, database, host and port
// when the server is unreachable, and table or constraint names otherwise. The
// caller is a browser, so the string crosses a trust boundary (AGENTS.md,
// "Keep API errors typed and safe for callers").
//
// The eighth site, index_meta_list, was already fixed and carries the same
// note.
//
// This test drives the four routes a mock repository reaches. The other three
// sites, ListTypeSchemas and the two writes in updateToolRelation, need a live
// pool or a broken snapshot.
//
// It fails before the change. Every case reads the seeded marker back.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
)

// databaseSecret stands for what a real pgx failure prints.
const databaseSecret = `dial tcp 10.0.7.3:5432: connect: connection refused (user=elitea db=elitea)`

func toolkitWriteRouter(repo toolkits.Repository) *chi.Mux {
	router := chi.NewRouter()
	handler := toolkits.NewHandlerWithRepo(repo)
	router.With(toolkits.SignedInCaller).Post("/tools/prompt_lib/{projectID}", handler.Create)
	router.Put("/tool/prompt_lib/{projectID}/{toolkitID}", handler.Update)
	router.Delete("/tool/prompt_lib/{projectID}/{toolkitID}", handler.Delete)
	router.Post("/fork_toolkit/prompt_lib/{projectID}", handler.ForkToolkit)
	return router
}

func TestToolkitWriteFailuresHideTheDatabaseError(t *testing.T) {
	cases := []struct {
		name   string
		method string
		target string
		body   string
	}{
		{"create", http.MethodPost, "/tools/prompt_lib/00000000-0000-0000-0000-000000000001", `{"name":"t","type":"custom","settings":{}}`},
		{"update", http.MethodPut, "/tool/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000007", `{"name":"t"}`},
		{"delete", http.MethodDelete, "/tool/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000007", ""},
		{"fork", http.MethodPost, "/fork_toolkit/prompt_lib/00000000-0000-0000-0000-000000000001", `{"source_id":"7"}`},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			router := toolkitWriteRouter(&mockRepo{err: errors.New(databaseSecret)})
			request := httptest.NewRequest(testCase.method, testCase.target,
				strings.NewReader(testCase.body))
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500 (body %s)", recorder.Code, recorder.Body.String())
			}
			body := recorder.Body.String()
			if strings.Contains(body, databaseSecret) || strings.Contains(body, "10.0.7.3") {
				t.Fatalf("the 500 body carries the raw database error: %s", body)
			}
			// The body still names the operation, so the client can report it.
			if !strings.Contains(body, "failed to") {
				t.Fatalf("the 500 body says nothing useful: %s", body)
			}
		})
	}
}

// Review of #2964: a settings update whose stored row cannot be read is not
// an "unknown toolkit type": a missing toolkit is 404, a failed read is 500
// (without the database error), never a 400 that blames the input.
func TestASettingsUpdateReportsTheStoredReadFailure(t *testing.T) {
	for name, testCase := range map[string]struct {
		err  error
		want int
	}{
		"missing":     {pgx.ErrNoRows, http.StatusNotFound},
		"unreachable": {errors.New(databaseSecret), http.StatusInternalServerError},
	} {
		t.Run(name, func(t *testing.T) {
			router := toolkitWriteRouter(&mockRepo{err: testCase.err})
			request := httptest.NewRequest(http.MethodPut, "/tool/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000007",
				strings.NewReader(`{"settings":{"repository":"o/r"}}`))
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, request)
			body := recorder.Body.String()
			if recorder.Code != testCase.want || strings.Contains(body, "unknown toolkit type") || strings.Contains(body, "10.0.7.3") {
				t.Fatalf("status = %d body %s, want %d", recorder.Code, body, testCase.want)
			}
		})
	}
}
