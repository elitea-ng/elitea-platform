package mcp

// FU-244, review item 2: the internal MCP writers of a version (the instruction
// patch and an agent_type update) carry the same composition check as the REST
// writes: a refused write changes and backs up nothing.

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// seedComposedApplication seeds one application version and answers its ids.
func seedComposedApplication(t *testing.T, pool *pgxpool.Pool, name, agentType, instructions string) (objectids.ApplicationID, objectids.ApplicationVersionID) {
	t.Helper()
	ctx := context.Background()
	var applicationID objectids.ApplicationID
	var versionID objectids.ApplicationVersionID
	if err := pool.QueryRow(ctx, `INSERT INTO p_00000000000000000000000000000001.applications (id, name, description, owner_id, meta, created_at, updated_at)
		VALUES (gen_random_uuid(), $1, 'fixture', $2, '{}'::jsonb, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`, name, dbtest.DefaultProject).Scan(&applicationID); err != nil {
		t.Fatalf("seed application: %v", err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO p_00000000000000000000000000000001.application_versions (id, application_id, name, status, author_id, agent_type, instructions, created_at)
		VALUES (gen_random_uuid(), $1, 'base', 'draft', '00000000-0000-0000-0000-000000000007', $2, $3, now() AT TIME ZONE 'UTC') RETURNING id`, applicationID, agentType, instructions).Scan(&versionID); err != nil {
		t.Fatalf("seed version: %v", err)
	}
	return applicationID, versionID
}

// attachComposed writes the reference pair Main's relation route writes.
func attachComposed(t *testing.T, pool *pgxpool.Pool, parentApp objectids.ApplicationID, parentVersion objectids.ApplicationVersionID, childApp objectids.ApplicationID, childVersion objectids.ApplicationVersionID, alias string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
WITH tool AS (
  INSERT INTO p_00000000000000000000000000000001.elitea_tools (id, name, type, description, settings, meta, owner_id, author_id, created_at)
  VALUES (gen_random_uuid(), $1, 'application', '', jsonb_build_object('application_id', ($2::uuid)::text, 'application_version_id', ($3::uuid)::text), '{}'::jsonb, $6, '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC')
  RETURNING id)
INSERT INTO p_00000000000000000000000000000001.entity_tool_mapping (entity_version_id, entity_type, tool_id, entity_id, created_at)
SELECT $4, 'agent', tool.id, $5, now() AT TIME ZONE 'UTC' FROM tool`, alias, childApp, childVersion, parentVersion, parentApp, dbtest.DefaultProject); err != nil {
		t.Fatalf("attach %s: %v", alias, err)
	}
}

const reviewerNode = "state:\n  answer: str\n  messages: list\nentry_point: delegate\nnodes:\n  - id: delegate\n    type: agent\n    tool: Reviewer\n    input_mapping:\n      task: {type: fixed, value: 'Summarize'}\n    output: [answer, messages]\n    transition: END\n"

func TestInternalWritesRefuseABrokenComposition(t *testing.T) {
	pool := newInternalApplicationsPool(t)
	ctx := context.Background()
	approvalApp, approvalVersion := seedComposedApplication(t, pool, "Approval", "pipeline",
		"state:\n  messages: list\nentry_point: a\ninterrupt_before: [a]\nnodes:\n  - id: a\n    type: llm\n    transition: END\n")
	reviewerApp, reviewerVersion := seedComposedApplication(t, pool, "Reviewer", "agent", "review")
	attachComposed(t, pool, reviewerApp, reviewerVersion, approvalApp, approvalVersion, "Approval")
	executor := newPostgresInternalApplicationExecutor(pool)
	refused := func(name string, status int, body string) {
		t.Helper()
		if status != 400 || !strings.Contains(body, applicationcomposition.Code) || !strings.Contains(body, `Pipeline \"Approval\"`) {
			t.Fatalf("%s: status=%d body=%.400s", name, status, body)
		}
	}
	stored := func(versionID objectids.ApplicationVersionID) (string, string) {
		var agentType, instructions string
		if err := pool.QueryRow(ctx, `SELECT agent_type, instructions FROM p_00000000000000000000000000000001.application_versions WHERE id = $1`, versionID).Scan(&agentType, &instructions); err != nil {
			t.Fatal(err)
		}
		return agentType, instructions
	}

	// The instruction patch adds an Agent node running Reviewer, whose pausing
	// pipeline tool a pipeline root cannot continue.
	flowApp, flowVersion := seedComposedApplication(t, pool, "Flow", "pipeline", "First rule.")
	attachComposed(t, pool, flowApp, flowVersion, reviewerApp, reviewerVersion, "Reviewer")
	result, err := executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalPatchInstructions, map[string]any{
		"application_id": flowApp.String(), "version_id": flowVersion.String(),
		"expected_instructions_sha256": instructionsSHA256("First rule."),
		"replace_all":                  true, "replacement": reviewerNode,
	})
	if err != nil {
		t.Fatal(err)
	}
	refused("patch", result.status, string(result.body))
	if _, instructions := stored(flowVersion); instructions != "First rule." {
		t.Fatal("a refused patch changed the instructions")
	}

	// An agent whose stored instructions run Reviewer becomes a pipeline.
	switchApp, switchVersion := seedComposedApplication(t, pool, "Switcher", "agent", reviewerNode)
	attachComposed(t, pool, switchApp, switchVersion, reviewerApp, reviewerVersion, "Reviewer")
	result, err = executor.Execute(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalUpdateVersion, map[string]any{
		"application_id": switchApp.String(), "version_id": switchVersion.String(), "agent_type": "pipeline",
	})
	if err != nil {
		t.Fatal(err)
	}
	refused("update", result.status, string(result.body))
	if agentType, _ := stored(switchVersion); agentType != "agent" {
		t.Fatalf("a refused update stored %q", agentType)
	}
	var backups int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.application_versions WHERE name LIKE 'mcp-backup-%'`).Scan(&backups); err != nil || backups != 0 {
		t.Fatalf("a refused write created %d backups (%v)", backups, err)
	}
}

// Review round 2 (D): an agent switched to a pipeline by the MCP update has its
// stored text bounded first, as the REST write does; an over-bound text is
// refused, not walked as a pipeline without nodes.
func TestInternalAgentTypeSwitchBoundsTheStoredText(t *testing.T) {
	pool := newInternalApplicationsPool(t)
	applicationID, versionID := seedComposedApplication(t, pool, "Big switcher", "agent", limitYAML(pipelinelimits.MaxNodes+1, 0))
	executor := newPostgresInternalApplicationExecutor(pool)
	result, err := executor.Execute(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(73), internalUpdateVersion, map[string]any{
		"application_id": applicationID.String(), "version_id": versionID.String(), "agent_type": "pipeline",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.status != 400 || !strings.Contains(string(result.body), "128 nodes") {
		t.Fatalf("status=%d body=%.300s", result.status, result.body)
	}
	var agentType string
	if err := pool.QueryRow(context.Background(), `SELECT agent_type FROM p_00000000000000000000000000000001.application_versions WHERE id = $1`, versionID).Scan(&agentType); err != nil {
		t.Fatal(err)
	}
	if agentType != "agent" {
		t.Fatalf("a refused switch stored %q", agentType)
	}
}
