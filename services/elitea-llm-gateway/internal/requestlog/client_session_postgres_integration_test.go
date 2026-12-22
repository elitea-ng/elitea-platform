package requestlog

// The client session label through the middleware into the SHIPPED DDL (#4298).
// A fake execer cannot report a wrong column name. It runs when
// ELITEA_TEST_DATABASE_URL names a database (required in CI).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestPostgresRequestLogRowCarriesTheClientSession(t *testing.T) {
	pool := gatewayPostgres(t, "set ELITEA_TEST_DATABASE_URL to run the request-log client session integration test")
	execution := "exec-session-it-" + time.Now().Format("150405.000000000")
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM gateway.llm_request_logs WHERE execution_id = $1`, execution)
	})
	recorder := New(NewStore(pool), quietLogger())
	router := chi.NewRouter()
	router.Use(Middleware(recorder))
	router.Post("/llm/v1/chat/completions", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, label := range []string{sampleClientSession, "not a label"} {
		request := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", nil)
		request.Header.Set(headerExecutionID, execution)
		request.Header.Set(headerClientSession, label)
		router.ServeHTTP(httptest.NewRecorder(), request)
	}
	recorder.Stop(t.Context())
	if recorder.Failed() != 0 {
		t.Fatalf("the writer failed %d batches", recorder.Failed())
	}
	var labelled, null int
	if err := pool.QueryRow(t.Context(), `
SELECT count(*) FILTER (WHERE client_session = $2), count(*) FILTER (WHERE client_session IS NULL)
  FROM gateway.llm_request_logs WHERE execution_id = $1`, execution, sampleClientSession).Scan(&labelled, &null); err != nil {
		t.Fatal(err)
	}
	if labelled != 1 || null != 1 {
		t.Fatalf("rows: %d with the label, %d NULL; want 1 and 1", labelled, null)
	}
}
