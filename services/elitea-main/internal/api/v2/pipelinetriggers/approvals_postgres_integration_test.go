package pipelinetriggers_test

// on_approval_required on schedules and triggers, and the run snapshot
// (ADR-0041 decision 5, #1491). Requires ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// installApprovalTables applies the two 0211 tables this package writes,
// taken from the shipped migration (the package's database has the tenant
// corpus only).
func installApprovalTables(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	migration, err := platformmigrations.Files.ReadFile("shared/0211_approval_ledger.sql")
	if err != nil {
		t.Fatal(err)
	}
	text := string(migration)
	statements := []string{"CREATE SCHEMA IF NOT EXISTS elitea_runtime"}
	for _, table := range []string{"unattended_run_policies", "unattended_approval_settings"} {
		start := strings.Index(text, "CREATE TABLE IF NOT EXISTS elitea_runtime."+table+" (")
		if start < 0 {
			t.Fatalf("0211 has no %s", table)
		}
		end := strings.Index(text[start:], "\n);")
		statements = append(statements, text[start:start+end+3])
	}
	for _, statement := range statements {
		if _, err := pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("install %q: %v", statement[:40], err)
		}
	}
}

func TestScheduleOnApprovalRequiredIsSavedValidatedAndDefaulted(t *testing.T) {
	h := newHarness(t)
	installApprovalTables(t, h.pool)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
	target := fmt.Sprintf("/api/v2/pipeline_schedules/prompt_lib/%s/%s", homeProject, versionID)

	h.saveSchedule(t, versionID, "0 3 * * *", true)
	if got := h.readSchedule(t, versionID)["on_approval_required"]; got != "fail" {
		t.Fatalf("default on_approval_required = %v, want fail", got)
	}
	for _, refused := range []string{`"auto_approve"`, `"approve"`, `7`} {
		response := h.do(t, http.MethodPut, target,
			`{"cron":"0 3 * * *","active":true,"on_approval_required":`+refused+`}`, nil)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("on_approval_required %s: status = %d, want 400", refused, response.Code)
		}
	}
	response := h.do(t, http.MethodPut, target, `{"cron":"0 3 * * *","active":true,"on_approval_required":"skip"}`, nil)
	if response.Code != http.StatusOK || decode(t, response)["on_approval_required"] != "skip" {
		t.Fatalf("save skip: status = %d, body = %s", response.Code, response.Body.String())
	}
	// A save that does not name it keeps it.
	h.saveSchedule(t, versionID, "0 4 * * *", true)
	if got := h.readSchedule(t, versionID)["on_approval_required"]; got != "skip" {
		t.Fatalf("after a save without the field = %v, want skip", got)
	}
	// The platform default applies when the schedule has no value.
	if _, err := h.pool.Exec(context.Background(), `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('approvals', 'unattended_default', '"notify_and_wait"', now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatal(err)
	}
	if response := h.do(t, http.MethodDelete, target, "", nil); response.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", response.Code, response.Body.String())
	}
	h.saveSchedule(t, versionID, "0 3 * * *", true)
	if got := h.readSchedule(t, versionID)["on_approval_required"]; got != "notify_and_wait" {
		t.Fatalf("platform default = %v, want notify_and_wait", got)
	}
}
