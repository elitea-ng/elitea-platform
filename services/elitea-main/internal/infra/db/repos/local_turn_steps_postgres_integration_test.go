package repos

// The step record outcome kinds of a desktop local turn (ADR-0058 E9.8a)
// against a REAL database (ELITEA_TEST_DATABASE_URL): the records are written
// in the commit's transaction, a valid outcome_kind is kept in the stored
// summary, and an unknown one is dropped and counted without refusing the
// commit.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestPostgresLocalTurnStepsKeepValidOutcomeKinds(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	calls, err := decodeOrderedCurrentAgentToolCalls(json.RawMessage(`{
		"run-1": {"tool_name": "computer_type",
			"computer_step": {"v": 1, "tool": "computer_type", "outcome": "secure_field", "outcome_kind": "refused_secure_field"}},
		"run-2": {"tool_name": "shell",
			"local_step": {"v": 1, "tool": "shell", "outcome_kind": "rejected"}},
		"run-3": {"tool_name": "browser_click",
			"browser_step": {"v": 1, "tool": "browser_click", "outcome": "ok", "outcome_kind": "teleported"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	scope := localTurnStepScope{executionID: strings.Repeat("c", 32), projectID: objectids.ProjectIDFromTestNumber(1), actorUserID: objectids.UserIDFromTestNumber(4601)}
	before := LocalTurnOutcomeKindsDropped()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := appendLocalTurnSteps(ctx, tx, scope, calls); err != nil {
		t.Fatalf("an unknown outcome kind must not refuse the commit: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if dropped := LocalTurnOutcomeKindsDropped() - before; dropped != 1 {
		t.Fatalf("dropped outcome kinds = %d, want 1", dropped)
	}

	rows, err := pool.Query(ctx, `
SELECT toolkit_id, summary::text FROM elitea_runtime.run_steps
WHERE run_id = $1::text AND kind = 'tool_call' ORDER BY seq`, scope.executionID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var toolkit, summary string
		if err := rows.Scan(&toolkit, &summary); err != nil {
			t.Fatal(err)
		}
		var object map[string]any
		if err := json.Unmarshal([]byte(summary), &object); err != nil {
			t.Fatal(err)
		}
		kind, _ := object["outcome_kind"].(string)
		got = append(got, toolkit+":"+kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "computer:refused_secure_field,local:rejected,browser:" {
		t.Fatalf("stored steps = %v, want the two valid kinds kept and the unknown one dropped", got)
	}
}
