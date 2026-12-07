package eliteacore_test

// The User activity summary over a migrated database (ADR-0058 E10.4b, issue
// 2707): a person's completed model calls per UTC day, across projects, with
// the distinct runs those calls were made for; nobody else's calls, no refused
// call, no call outside the inference routes, no call of a run no person
// started; an empty list for a person with no calls; 404 for a user id with
// no account.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// newSummaryPool is an isolated database with the bootstrap chain and every
// shared migration: the request log (shared 0099), execution_jobs and its
// trigger_origin (shared 0140) and the account table.
func newSummaryPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	const environment = "ELITEA_TEST_DATABASE_URL"
	databaseURL := testpg.DSN(os.Getenv(environment))
	if databaseURL == "" {
		t.Skipf("set %s to run the PostgreSQL user activity summary test", environment)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse %s: %v", environment, err)
	}
	adminConfig.MaxConns = 2
	adminPool, err := pgxpool.NewWithConfig(ctx, adminConfig)
	if err != nil {
		t.Fatalf("open PostgreSQL admin pool: %v", err)
	}
	databaseName := fmt.Sprintf("elitea_activity_summary_%d_%d", os.Getpid(), time.Now().UnixNano())
	quoted := pgx.Identifier{databaseName}.Sanitize()
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+quoted); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated database: %v", err)
	}
	testConfig := adminConfig.Copy()
	testConfig.ConnConfig.Database = databaseName
	testConfig.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, testConfig)
	if err != nil {
		_, _ = adminPool.Exec(context.Background(), "DROP DATABASE "+quoted+" WITH (FORCE)")
		adminPool.Close()
		t.Fatalf("open isolated database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		if _, err := adminPool.Exec(dropCtx, "DROP DATABASE "+quoted+" WITH (FORCE)"); err != nil {
			t.Errorf("drop isolated database: %v", err)
		}
		adminPool.Close()
	})
	if err := db.RunMigrations(ctx, pool); err != nil {
		t.Fatalf("apply bootstrap migrations: %v", err)
	}
	if err := migrate.New(pool, platformmigrations.Files).ApplyShared(ctx); err != nil {
		t.Fatalf("apply shared migrations: %v", err)
	}
	return pool
}

func summaryExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("seed: %v\n%s", err, sql)
	}
}

// plantSummaryCall writes one request-log row as the gateway does.
func plantSummaryCall(t *testing.T, pool *pgxpool.Pool, project, user int64, route string, status int, at time.Time, execution any) {
	t.Helper()
	summaryExec(t, pool, `
INSERT INTO gateway.llm_request_logs
    (occurred_at, project_id, user_id, route, method, status, duration_ms,
     provider, model, prompt_tokens, completion_tokens, execution_id, error_code)
VALUES ($1, $2, $3, $4, 'POST', $5::smallint, 200, 'openai', 'gpt-4o', 10, 10, $6,
        CASE WHEN $5 >= 400 THEN 'upstream_error' ELSE '' END)`,
		at, project, user, route, status, execution)
}

// seedScheduleRun records an unattended run of actor in project 1.
func seedScheduleRun(t *testing.T, pool *pgxpool.Pool, executionID string, actor int64, admitted time.Time) {
	t.Helper()
	summaryExec(t, pool, `
INSERT INTO elitea_runtime.input_bundles
    (input_bundle_id, immutable_version, resource_project_id, media_type,
     manifest_digest, manifest_size, manifest_bytes, created_by)
VALUES ($1, 'admission:'||$1, 1, 'application/x-protobuf',
        decode(repeat('61', 32), 'hex'), 1, decode('00', 'hex'), 'actor-1')`, "bundle-"+executionID)
	summaryExec(t, pool, `
INSERT INTO elitea_runtime.execution_jobs (
    execution_id, generation, command_id, tenant_id, resource_project_id,
    projection_project_id, actor_id, principal_ref, capability_id,
    capability_version, input_bundle_id, request_digest, idempotency_scope,
    idempotency_key, state, desired_state, admitted_at, trigger_origin
) VALUES (
    $1, 1, 'cmd-'||$1, '1', 1, 1, $2, $2,
    'agent.execute.application.v1', 'v1', 'bundle-'||$1,
    decode(repeat('61', 32), 'hex'), 'scope-'||$1, 'key-'||$1, 'SUCCEEDED', 'RUNNING',
    $3, 'schedule'
)`, executionID, fmt.Sprint(actor), admitted)
}

type summaryDay struct {
	Date               string `json:"date"`
	ModelCalls         int64  `json:"model_calls"`
	RunsWithModelCalls int64  `json:"runs_with_model_calls"`
}

func readSummary(t *testing.T, pool *pgxpool.Pool, user int64, from, to time.Time) (int, []summaryDay, map[string]any) {
	t.Helper()
	router := userActivitySummaryRouter(eliteacore.NewHandler(pool))
	target := fmt.Sprintf("%s?user_id=%d&date_from=%s&date_to=%s", userActivitySummaryPath, user,
		from.Format(time.RFC3339), to.Format(time.RFC3339))
	recorder := auditGet(t, router, target)
	var raw map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &raw)
	var body struct {
		Days []summaryDay `json:"days"`
	}
	_ = json.Unmarshal(recorder.Body.Bytes(), &body)
	return recorder.Code, body.Days, raw
}

func TestUserActivitySummaryCountsOnePersonsCallsPerDayAcrossProjects(t *testing.T) {
	pool := newSummaryPool(t)
	const ana, bo, cy, gone = 12, 13, 14, 99
	for id, email := range map[int64]string{ana: "ana.lopez@example.com", bo: "bo@example.com", cy: "cy@example.com"} {
		summaryExec(t, pool, `INSERT INTO public.auth_core__user (id, email, name) VALUES ($1, $2, '')
ON CONFLICT (id) DO UPDATE SET email = EXCLUDED.email`, id, email)
	}

	today := time.Now().UTC().Truncate(24 * time.Hour)
	day1, day2 := today.Add(-2*24*time.Hour), today.Add(-24*time.Hour)
	at1, at2 := day1.Add(10*time.Hour), day2.Add(10*time.Hour)
	const chat = "/llm/v1/chat/completions"

	// Day 1, project 1: two calls of one run.
	plantSummaryCall(t, pool, 1, ana, chat, 200, at1, "run-a1")
	plantSummaryCall(t, pool, 1, ana, chat, 200, at1.Add(time.Minute), "run-a1")
	// Day 2, project 2: one call of another run and one with no run.
	plantSummaryCall(t, pool, 2, ana, chat, 200, at2, "run-a2")
	plantSummaryCall(t, pool, 2, ana, "/llm/v1/completions", 200, at2.Add(time.Minute), nil)
	// Not counted: a refused call, the model listing, and a call of a
	// schedule run that executes as ana.
	plantSummaryCall(t, pool, 1, ana, chat, 500, at2, "run-a2")
	plantSummaryCall(t, pool, 1, ana, "/llm/v1/models", 200, at2, nil)
	seedScheduleRun(t, pool, "run-cron", ana, at1.Add(-time.Minute))
	plantSummaryCall(t, pool, 1, ana, chat, 200, at1, "run-cron")
	// Somebody else's call on the same day, and a deleted person's.
	plantSummaryCall(t, pool, 1, bo, chat, 200, at1, "run-b1")
	plantSummaryCall(t, pool, 1, gone, chat, 200, at1, "run-g1")

	from, to := day1, today.Add(24*time.Hour)

	status, days, raw := readSummary(t, pool, ana, from, to)
	if status != http.StatusOK {
		t.Fatalf("ana: status %d: %v", status, raw)
	}
	want := []summaryDay{
		{Date: day1.Format("2006-01-02"), ModelCalls: 2, RunsWithModelCalls: 1},
		{Date: day2.Format("2006-01-02"), ModelCalls: 2, RunsWithModelCalls: 1},
	}
	if !reflect.DeepEqual(days, want) {
		t.Fatalf("ana's days = %+v, want %+v", days, want)
	}
	// The answer has exactly the keys of the contract example and validates
	// against the operation's schema.
	contract := loadUserActivitySummaryContract(t)
	if err := contract.schema.VisitJSON(raw); err != nil {
		t.Errorf("the answer does not match its schema: %v", err)
	}
	for name, example := range contract.examples {
		sameKeys(t, "getUserActivitySummary/"+name, example, raw)
	}

	// A person with no calls: an empty list, not an error.
	status, days, raw = readSummary(t, pool, cy, from, to)
	if status != http.StatusOK || days == nil || len(days) != 0 {
		t.Fatalf("cy: status %d, days %+v (%v); want 200 and an empty list", status, days, raw)
	}

	// A user id with no account: 404, never the counts the log still holds.
	status, days, raw = readSummary(t, pool, gone, from, to)
	if status != http.StatusNotFound || raw["code"] != "audit.activity_user_not_found" || len(days) != 0 {
		t.Fatalf("deleted person: status %d, body %v; want 404 audit.activity_user_not_found", status, raw)
	}

	// The window is half-open: ending at day 2's midnight leaves day 2 out.
	_, days, _ = readSummary(t, pool, ana, from, day2)
	if len(days) != 1 || days[0].Date != day1.Format("2006-01-02") {
		t.Fatalf("window ending at day 2 = %+v, want day 1 only", days)
	}

	// A deployment without the request log names the absence, not a failure.
	summaryExec(t, pool, `DROP TABLE gateway.llm_request_logs CASCADE`)
	status, _, raw = readSummary(t, pool, ana, from, to)
	if status != http.StatusNotImplemented || raw["code"] != "audit.activity_source_absent" {
		t.Fatalf("no request log: status %d, body %v; want 501 audit.activity_source_absent", status, raw)
	}
}
