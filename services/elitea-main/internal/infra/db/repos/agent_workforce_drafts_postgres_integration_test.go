package repos

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentworkforce"
)

// Issue 2557: a demotion narrows every draft version, not the newest one. An
// MCP update writes a backup draft that is newer than the working draft; a
// publish of the working draft must not bring the wide setting back.
func TestWorkforceDemoteNarrowsEveryDraftVersion(t *testing.T) {
	pool := newAuditedPool(t)
	seedCurrentAgentContinuationSchemaIn(t, pool, auditedProject)
	seedWorkforceReleases(t, pool)
	now := time.Now().UTC()
	store := workforceStore(t, pool, &now)
	ctx := context.Background()
	const app int64 = 991712
	meta := `{"capabilities":{"can_propose_agents":true,"can_review_agents":true}}`
	_, working := seedWorkforceAgent(t, pool, app, "low", meta)
	backup := app*10 + 3
	wfExec(t, pool, `
INSERT INTO p_00000000000040008000000000000001.application_versions (id, application_id, name, status, author_id, llm_settings, instructions,
    conversation_starters, welcome_message, agent_type, meta, pipeline_settings, created_at)
VALUES ($1, $2, 'mcp-backup', 'draft', '00000000-0000-0000-0000-000000000004', '{}'::jsonb, 'x', '[]'::json, '', 'agent', $3::jsonb, '{}'::jsonb,
        now() AT TIME ZONE 'UTC' + interval '1 minute')`, wfVer(backup), wfApp(app), meta)

	decided := approve(t, store, propose(t, store, app, agentworkforce.StageDemote, agentworkforce.Narrowing{
		RemoveCapabilities: []string{"can_review_agents"},
	}), false)
	if decided.Applied["draft_version_id"] != wfVer(backup).String() {
		t.Fatalf("applied = %v, want the newest draft %s", decided.Applied, wfVer(backup))
	}
	for name, id := range map[string]int64{"working draft": working, "backup draft": backup} {
		var got string
		if err := pool.QueryRow(ctx, `SELECT meta::text FROM p_00000000000040008000000000000001.application_versions WHERE id = $1`, wfVer(id)).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(got, "can_review_agents") || !strings.Contains(got, "can_propose_agents") {
			t.Fatalf("%s meta = %s, want the narrowing applied", name, got)
		}
	}
}
