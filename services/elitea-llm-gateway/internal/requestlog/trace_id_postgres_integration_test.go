package requestlog

// trace_id_postgres_integration_test.go sends a traced request through the
// request log's middleware into a REAL PostgreSQL with the SHIPPED DDL
// (shared migrations 0067, 0099, 0084, 0100, 0139, 0225, 0302 and 0359) and
// reads the row back: the row has the trace id of its request (ADR-0058
// E8.12, issue 2448). A fake execer cannot report a wrong column name.
//
// It runs only when ELITEA_TEST_DATABASE_URL names a database. With
// ELITEA_REQUIRE_GATEWAY_POSTGRES_TEST set (CI), a missing database fails it.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgresRequestLogRowCarriesTheTraceIDOfItsRequest(t *testing.T) {
	url := os.Getenv("ELITEA_TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("ELITEA_REQUIRE_GATEWAY_POSTGRES_TEST") != "" {
			t.Fatal("ELITEA_REQUIRE_GATEWAY_POSTGRES_TEST is set, so this Postgres test may not skip")
		}
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the request-log trace id integration test")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	for _, file := range []string{
		"0067_gateway_budget_schema.sql", "0099_gateway_request_logs.sql",
		"0084_budget_usage_dimensions.sql", "0100_gateway_request_log_execution_id.sql",
		"0139_gateway_request_log_credential_owner_and_cache_tokens.sql",
		"0225_model_reasoning_control.sql", "0302_security_signal_event_ids.sql",
		"0359_gateway_request_log_trace_id.sql",
	} {
		path := filepath.Join("..", "..", "..", "elitea-main", "migrations", "shared", file)
		ddl, err := os.ReadFile(path) //nolint:gosec // a fixed in-repo path
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(ddl)); err != nil {
			t.Fatalf("apply %s: %v", file, err)
		}
	}
	execution := "exec-trace-it-" + time.Now().Format("150405.000000000")
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM gateway.llm_request_logs WHERE execution_id = $1`, execution)
	})

	recorder := New(NewStore(pool), quietLogger())
	router := chi.NewRouter()
	router.Use(Middleware(recorder))
	router.Post("/llm/v1/chat/completions", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	traced := withSpanContext(t, httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", nil))
	traced.Header.Set(headerExecutionID, execution)
	router.ServeHTTP(httptest.NewRecorder(), traced)
	untraced := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", nil)
	untraced.Header.Set(headerExecutionID, execution)
	router.ServeHTTP(httptest.NewRecorder(), untraced)
	// Stop drains the queue and returns when the writer has finished: the
	// rows are in the table once it returns.
	recorder.Stop(ctx)
	if recorder.Failed() != 0 {
		t.Fatalf("the writer failed %d batches", recorder.Failed())
	}

	rows, err := pool.Query(ctx, `SELECT trace_id FROM gateway.llm_request_logs WHERE execution_id = $1`, execution)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var traced1, nulls int
	for rows.Next() {
		var traceID *string
		if err := rows.Scan(&traceID); err != nil {
			t.Fatal(err)
		}
		switch {
		case traceID == nil:
			nulls++
		case *traceID == sampleTraceID:
			traced1++
		default:
			t.Fatalf("a row has trace_id %q, want %q or NULL", *traceID, sampleTraceID)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if traced1 != 1 || nulls != 1 {
		t.Fatalf("rows: %d with the trace id, %d NULL; want 1 and 1", traced1, nulls)
	}
}
