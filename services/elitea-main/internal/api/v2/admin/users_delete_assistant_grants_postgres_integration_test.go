package admin_test

// Deleting a person removes the grants of their assistant turns in the same
// transaction (the table has no foreign key to the accounts).

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
)

func TestDeletingAPersonRemovesTheirAssistantGrants(t *testing.T) {
	env := newEscalationEnvironment(t)
	ctx := context.Background()
	target := env.ids[escalationPlainTarget]
	_, grant, err := assistantgrant.Issue(ctx, env.pool, assistantgrant.Request{
		TurnID: "6f4c1e0a-8e0e-4b8e-9a39-0d3a5a8f7c11", Person: target, SessionRef: 1, Lifetime: 10 * time.Minute,
	})
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	expectStatus(t, adminDo(t, env.as(escalationSuper), http.MethodPost, usersAction,
		map[string]any{"action": "delete", "users": []map[string]any{{"id": target}}}), http.StatusOK)
	var rows int
	if err := env.pool.QueryRow(ctx,
		`SELECT count(*) FROM elitea_auth.admin_assistant_grants WHERE turn_id = $1::uuid`, grant.TurnID).Scan(&rows); err != nil {
		t.Fatalf("count: %v", err)
	}
	if rows != 0 {
		t.Fatalf("the grant of a deleted person stays (%d rows)", rows)
	}
}
