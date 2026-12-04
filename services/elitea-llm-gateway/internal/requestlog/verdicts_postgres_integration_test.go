package requestlog

// verdicts_postgres_integration_test.go runs the verdict INSERT and the prune
// against a REAL PostgreSQL, with the SHIPPED DDL (shared migrations 0214, 0217
// and 0247). A
// unit test with a fake execer cannot report a wrong column name or a value a
// CHECK constraint refuses.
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
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
)

func TestPostgresGuardrailVerdictsInsertAndPrune(t *testing.T) {
	url := os.Getenv("ELITEA_TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("ELITEA_REQUIRE_GATEWAY_POSTGRES_TEST") != "" {
			t.Fatal("ELITEA_REQUIRE_GATEWAY_POSTGRES_TEST is set, so this Postgres test may not skip")
		}
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the guardrail verdict integration test")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	for _, file := range []string{"0214_guardrail_pipeline.sql", "0217_guardrail_cloud_detector_types.sql", "0247_guardrail_warn_action.sql"} {
		path := filepath.Join("..", "..", "..", "elitea-main", "migrations", "shared", file)
		ddl, err := os.ReadFile(path) //nolint:gosec // a fixed in-repo path
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(ddl)); err != nil {
			t.Fatalf("apply %s: %v", file, err)
		}
	}
	execution := "exec-verdict-it-" + time.Now().Format("150405.000000000")
	t.Cleanup(func() {
		_, _ = pool.Exec(t.Context(), `DELETE FROM gateway.guardrail_verdicts WHERE execution_id = $1`, execution)
	})

	store := NewStore(pool)
	old := time.Now().Add(-48 * time.Hour).UTC()
	records := []Record{{
		OccurredAt: old, ProjectID: "3", UserID: "8", Route: "/llm/v1/chat/completions", ExecutionID: execution,
		Guardrails: []guardrail.Verdict{
			{Stage: "output", Row: "no-secrets", Detector: "secrets", DetectorType: "secrets", Action: "mask",
				Outcome: "masked", FailMode: "closed", Labels: []string{"github-token"}, Findings: 1, LatencyMS: 3, Runs: 2},
			{Stage: "input", Row: "adapter", Detector: "http", DetectorType: "http", Action: "flag",
				Outcome: "error_open", FailMode: "open", Labels: []string{"detector_error"}, LatencyMS: 50, Runs: 1},
			{Stage: "input", Row: "cloud", Detector: "azure", DetectorType: guardrail.TypeAzureContentSafety, Action: "block",
				Outcome: "blocked", FailMode: "closed", Labels: []string{guardrail.SlotPromptInjection}, Findings: 1, LatencyMS: 80, Runs: 1},
			// 0247: the warn action and the warned outcome are accepted.
			{Stage: "input", Row: "heads-up", Detector: "pii", DetectorType: guardrail.TypePersonalData, Action: guardrail.ActionWarn,
				Outcome: guardrail.OutcomeWarned, FailMode: "open", Labels: []string{"email"}, Findings: 1, LatencyMS: 1, Runs: 1},
		},
	}}
	if _, err := store.writeVerdicts(ctx, verdictRowsOf(records)); err != nil {
		t.Fatalf("write: %v", err)
	}
	var count int
	var labels []string
	if err := pool.QueryRow(ctx, `SELECT count(*), max(labels::text)::text[] FROM gateway.guardrail_verdicts
		WHERE execution_id = $1 AND project_id = 3 AND user_id = 8`, execution).Scan(&count, &labels); err != nil {
		t.Fatal(err)
	}
	if count != 4 {
		t.Fatalf("stored %d verdicts; want 4", count)
	}
	// 0217 widened detector_type: the longest cloud type is stored whole.
	var cloudType string
	if err := pool.QueryRow(ctx, `SELECT detector_type FROM gateway.guardrail_verdicts
		WHERE execution_id = $1 AND detector = 'azure'`, execution).Scan(&cloudType); err != nil {
		t.Fatal(err)
	}
	if cloudType != guardrail.TypeAzureContentSafety {
		t.Fatalf("detector_type = %q", cloudType)
	}
	if _, err := store.pruneVerdicts(ctx, time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("prune: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM gateway.guardrail_verdicts WHERE execution_id = $1`, execution).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("%d verdicts survived the prune", count)
	}
}

// TestPostgresEventIDsLinkVerdictsToTheirRequestLogRow is ADR-0058 E1.1
// (#2342) against the shipped DDL (shared 0302 on top of the request-log and
// verdict migrations): a request served through the middleware writes one
// request-log row and its verdict rows, each with a unique event_id, and each
// verdict's request_event_id is the request-log row's event_id.
func TestPostgresEventIDsLinkVerdictsToTheirRequestLogRow(t *testing.T) {
	url := os.Getenv("ELITEA_TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("ELITEA_REQUIRE_GATEWAY_POSTGRES_TEST") != "" {
			t.Fatal("ELITEA_REQUIRE_GATEWAY_POSTGRES_TEST is set, so this Postgres test may not skip")
		}
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the event id integration test")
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
		"0225_model_reasoning_control.sql", "0243_gateway_image_pricing.sql",
		"0214_guardrail_pipeline.sql", "0217_guardrail_cloud_detector_types.sql", "0247_guardrail_warn_action.sql",
		"0302_security_signal_event_ids.sql",
	} {
		path := filepath.Join("..", "..", "..", "elitea-main", "migrations", "shared", file)
		ddl, err := os.ReadFile(path) //nolint:gosec // a fixed in-repo path
		if err != nil {
			t.Fatal(err)
		}
		// Applied twice: every statement must be idempotent.
		for range 2 {
			if _, err := pool.Exec(ctx, string(ddl)); err != nil {
				t.Fatalf("apply %s: %v", file, err)
			}
		}
	}
	execution := "exec-event-id-it-" + time.Now().Format("150405.000000000")
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM gateway.guardrail_verdicts WHERE execution_id = $1`, execution)
		_, _ = pool.Exec(context.Background(), `DELETE FROM gateway.llm_request_logs WHERE execution_id = $1`, execution)
	})

	recorder := New(NewStore(pool), nil)
	router := chi.NewRouter()
	router.Use(Middleware(recorder))
	router.Post("/llm/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		FromContext(r.Context()).SetGuardrailVerdicts([]guardrail.Verdict{
			{Stage: "input", Row: "a", Detector: "secrets", DetectorType: "secrets", Action: "block",
				Outcome: "blocked", FailMode: "closed", Labels: []string{}, Runs: 1, EventID: uuid.New()},
			{Stage: "input", Row: "b", Detector: "pii", DetectorType: guardrail.TypePersonalData, Action: "flag",
				Outcome: "pass", FailMode: "open", Labels: []string{}, Runs: 1, EventID: uuid.New()},
		})
		w.WriteHeader(http.StatusForbidden)
	})
	for range 2 {
		request := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", nil)
		request.Header.Set(headerProjectID, "3")
		request.Header.Set(headerExecutionID, execution)
		router.ServeHTTP(httptest.NewRecorder(), request)
	}
	stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	recorder.Stop(stop)

	var logs, distinctLogIDs, nullLogIDs int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(DISTINCT event_id), count(*) - count(event_id)
		FROM gateway.llm_request_logs WHERE execution_id = $1`, execution).Scan(&logs, &distinctLogIDs, &nullLogIDs); err != nil {
		t.Fatal(err)
	}
	if logs != 2 || distinctLogIDs != 2 || nullLogIDs != 0 {
		t.Fatalf("request-log rows = %d, distinct ids = %d, null ids = %d; want 2 rows with 2 distinct ids", logs, distinctLogIDs, nullLogIDs)
	}
	var verdicts, distinctVerdictIDs, linked int
	if err := pool.QueryRow(ctx, `
SELECT count(*), count(DISTINCT v.event_id), count(l.event_id)
  FROM gateway.guardrail_verdicts v
  LEFT JOIN gateway.llm_request_logs l
    ON l.event_id = v.request_event_id AND l.execution_id = $1
 WHERE v.execution_id = $1`, execution).Scan(&verdicts, &distinctVerdictIDs, &linked); err != nil {
		t.Fatal(err)
	}
	if verdicts != 4 || distinctVerdictIDs != 4 || linked != 4 {
		t.Fatalf("verdict rows = %d, distinct ids = %d, linked to their request-log row = %d; want 4, 4, 4", verdicts, distinctVerdictIDs, linked)
	}
	// No id is shared between a verdict and a request-log row.
	var shared int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM gateway.guardrail_verdicts v
		JOIN gateway.llm_request_logs l ON l.event_id = v.event_id WHERE v.execution_id = $1`, execution).Scan(&shared); err != nil {
		t.Fatal(err)
	}
	if shared != 0 {
		t.Fatalf("%d verdict rows reuse a request-log event id", shared)
	}
	// Each request's two verdicts name that request's row, not the other's.
	var perRequest int
	if err := pool.QueryRow(ctx, `SELECT count(DISTINCT request_event_id) FROM gateway.guardrail_verdicts WHERE execution_id = $1`, execution).Scan(&perRequest); err != nil {
		t.Fatal(err)
	}
	if perRequest != 2 {
		t.Fatalf("verdicts name %d request-log rows, want 2", perRequest)
	}
}
