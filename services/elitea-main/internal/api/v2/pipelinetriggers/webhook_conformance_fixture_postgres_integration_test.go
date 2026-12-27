package pipelinetriggers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// The fixture of the governed conformance suite (conformance/governed,
// webhooks_test.go) sends these requests to a real stack. This test sends the
// same shapes through the real routes of Main on a real database, so a wrong
// field is found in minutes and not after the hour of the stack run (#4590).

// governedToolkitSettings is the settings the suite posts for its GitHub
// toolkit: the configuration, a default repository, a list of allowed
// targets and the tools it selects.
const governedToolkitSettings = `{"github_configuration":{"elitea_title":"hook-named-ab12","private":false},` +
	`"repository":"acme/service","allowed_targets":["acme/service"],"selected_tools":["comment_on_issue","delete_branch"]}`

func TestTheRequestsOfTheGovernedSuiteMakeAGrantThroughTheRoutes(t *testing.T) {
	h := newWebhookHarness(t)
	ctx := context.Background()
	version := seedAgent(t, h.pool, homeSchema, "Agent "+uuid.NewString(), ownerUserID)

	// The toolkit, named as the suite names it (a title with hyphens).
	var toolID string
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.elitea_tools (name, type, owner_id, author_id, settings, created_at)
VALUES ('hook-named-ab12', 'github', $1, $2, $3::jsonb, now() AT TIME ZONE 'UTC') RETURNING id::text`, homeSchema),
		homeProjectID, ownerUserID, governedToolkitSettings).Scan(&toolID); err != nil {
		t.Fatalf("seed the toolkit: %v", err)
	}
	var application string
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT application_id::text FROM %s.application_versions WHERE id = $1`, homeSchema), version).Scan(&application); err != nil {
		t.Fatal(err)
	}
	if _, err := h.pool.Exec(ctx, fmt.Sprintf(`
INSERT INTO %s.entity_tool_mapping (tool_id, entity_id, entity_version_id, entity_type, selected_tools, created_at)
VALUES ($1::uuid, $2::uuid, $3, 'agent', NULL, now() AT TIME ZONE 'UTC')`, homeSchema), toolID, application, version); err != nil {
		t.Fatalf("attach the toolkit: %v", err)
	}
	h.allowGrants(t)

	// The webhook, created through the route with the body of the suite.
	created := h.do(t, http.MethodPost,
		fmt.Sprintf("/api/v2/projects/%s/application_versions/%s/inbound_webhooks", homeProject, version),
		`{"name":"conformance named","auth_mode":"hmac_sha256","signature_header":"X-Hub-Signature-256","on_approval_required":"notify_and_wait"}`, nil)
	if created.Code != http.StatusCreated {
		t.Fatalf("create the webhook: %d %s", created.Code, created.Body.String())
	}
	var hook struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &hook); err != nil || hook.ID == "" {
		t.Fatalf("the webhook answer has no id: %s", created.Body.String())
	}

	candidates := func() map[string]candidate {
		_, tools := readCandidates(t, h, hook.ID)
		return tools
	}

	// At the lowest tier (the tier of a new agent) no tool stops a run, so the
	// suite must raise the tier of its agent first.
	if tools := candidates(); len(tools) != 0 {
		t.Fatalf("at the low tier the tools offered are %v", tools)
	}
	if _, err := h.pool.Exec(ctx, `
INSERT INTO elitea_lifecycle.agent_registry (tenant_project_id, application_id, risk_tier)
VALUES ($1, $2::uuid, 'high')
ON CONFLICT (tenant_project_id, application_id) DO UPDATE SET risk_tier = 'high'`, homeProjectID, application); err != nil {
		t.Fatalf("raise the tier: %v", err)
	}
	tools := candidates()
	send, ok := tools["hook-named-ab12/comment_on_issue"]
	if !ok || !send.named {
		t.Fatalf("comment_on_issue is not offered as nameable at the high tier: %+v (all: %v)", send, tools)
	}
	if deleted := tools["hook-named-ab12/delete_branch"]; deleted.named {
		t.Fatalf("a delete can be named: %+v", deleted)
	}
	if _, offered := tools["hook-named-ab12/create_issue"]; offered {
		t.Fatal("create_issue is offered: a write never stops a run by the default policy")
	}

	// The grant, with the body of the suite.
	grant := h.do(t, http.MethodPost, grantPath(hook.ID),
		`{"tools":[{"toolkit_name":"hook-named-ab12","tool_name":"comment_on_issue","targets":["acme/service"]}],"confirm_private_data_can_leave":true}`, nil)
	if grant.Code != http.StatusCreated {
		t.Fatalf("make the grant: %d %s", grant.Code, grant.Body.String())
	}

	// The limit of waiting runs, lowered with the body of the suite.
	patched := h.do(t, http.MethodPatch, hookPath(hook.ID), `{"max_waiting_approval":1}`, nil)
	if patched.Code != http.StatusOK {
		t.Fatalf("lower the waiting limit: %d %s", patched.Code, patched.Body.String())
	}
}
