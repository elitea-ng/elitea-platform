package pipelinetriggers_test

// Legacy issue 6656: the inbound trigger starts an ordinary AGENT, not only a
// pipeline. Each test drives the HTTP route against real rows. The shared
// harness is in pipelinetriggers_postgres_integration_test.go.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// seedAgent writes one application and one ordinary AGENT version that
// declares the given variables, and returns the version id.
func seedAgent(t *testing.T, pool *pgxpool.Pool, schema, name string, owner objectids.UserID, variables ...string) objectids.ApplicationVersionID {
	t.Helper()
	ctx := context.Background()
	var applicationID objectids.ApplicationID
	if err := pool.QueryRow(ctx, fmt.Sprintf(
		`INSERT INTO %s.applications (name, description, owner_id, created_at, updated_at) VALUES ($1, '', $2, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`, schema),
		name, projectOfSchema(t, schema)).Scan(&applicationID); err != nil {
		t.Fatalf("seed application: %v", err)
	}
	rows := make([]map[string]string, 0, len(variables))
	for _, variable := range variables {
		rows = append(rows, map[string]string{"name": variable, "value": ""})
	}
	meta, err := json.Marshal(map[string]any{"variables": rows})
	if err != nil {
		t.Fatal(err)
	}
	var versionID objectids.ApplicationVersionID
	if err := pool.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.application_versions (application_id, name, status, author_id, agent_type, llm_settings, meta, created_at)
VALUES ($1, 'latest', 'published', $2, 'openai', '{}'::jsonb, $3::jsonb, now() AT TIME ZONE 'UTC')
RETURNING id`, schema), applicationID, owner, string(meta)).Scan(&versionID); err != nil {
		t.Fatalf("seed agent version: %v", err)
	}
	return versionID
}

// TestTheScheduleStaysPipelineOnly pins the boundary: the trigger opened to
// agents, the schedule did not.
func TestTheScheduleStaysPipelineOnly(t *testing.T) {
	h := newHarness(t)
	versionID := seedAgent(t, h.pool, homeSchema, "Not schedulable", ownerUserID)
	response := h.do(t, http.MethodPut,
		fmt.Sprintf("/api/v2/pipeline_schedules/prompt_lib/%s/%s", homeProject, versionID),
		`{"cron":"0 * * * *","active":true,"input":"hello"}`, nil)
	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body = %s", response.Code, response.Body.String())
	}
}
