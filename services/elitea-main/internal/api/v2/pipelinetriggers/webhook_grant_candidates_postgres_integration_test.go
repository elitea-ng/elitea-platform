package pipelinetriggers_test

// The reads behind the Webhooks screens (ADR-0069 decision 14.4, issue 4589),
// against a real PostgreSQL. Requires ELITEA_TEST_DATABASE_URL.
//
// What these tests turn on:
//
//   - the tools that would stop an unattended run are judged by the rules of
//     the create route, so a tool the screen offers is one the route accepts
//     and a tool the screen refuses is one the route refuses, with the same
//     reason;
//   - why a webhook cannot take a grant at all is the reason the create route
//     gives;
//   - a member sees only their own webhooks, runs and old triggers, and a
//     holder of the manage permission sees every one;
//   - only the author of the conversation of a waiting run can answer it.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func candidatesPath(id string) string { return grantPath(id) + "_candidates" }

// setTier gives the agent of a webhook a risk tier.
func (h *harness) setTier(t *testing.T, agent grantedAgent, tier string) {
	t.Helper()
	if _, err := h.pool.Exec(context.Background(),
		`INSERT INTO elitea_lifecycle.agent_registry (tenant_project_id, application_id, risk_tier) VALUES ($1, $2, $3)`,
		homeProjectID, agent.application, tier); err != nil {
		t.Fatalf("set the tier: %v", err)
	}
}

type candidate struct {
	named  bool
	reason string
	stops  []any
	any    bool
	hasTL  bool
	list   []any
}

func readCandidates(t *testing.T, h *harness, id string) (map[string]any, map[string]candidate) {
	t.Helper()
	response := h.do(t, http.MethodGet, candidatesPath(id), "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("candidates: status = %d, body = %s", response.Code, response.Body.String())
	}
	body := decode(t, response)
	tools := map[string]candidate{}
	for _, raw := range body["tools"].([]any) {
		entry := raw.(map[string]any)
		c := candidate{named: entry["can_be_named"] == true, any: entry["any_target"] == true, hasTL: entry["has_target_list"] == true}
		c.reason, _ = entry["reason"].(string)
		c.stops, _ = entry["stops_because"].([]any)
		c.list, _ = entry["targets"].([]any)
		tools[entry["toolkit_name"].(string)+"/"+entry["tool_name"].(string)] = c
	}
	return body, tools
}

func TestTheToolsThatStopARunAreJudgedByTheRulesOfTheCreateRoute(t *testing.T) {
	h := newWebhookHarness(t)
	agent := h.seedGrantAgent(t)
	h.allowGrants(t)
	h.setTier(t, agent, "high")

	body, tools := readCandidates(t, h, agent.hook.id)
	if body["tier"] != "high" || body["can_grant"] != true || body["max_tools"] != float64(16) {
		t.Fatalf("answer = %v", body)
	}
	send := tools["github/comment_on_issue"]
	if !send.named || send.reason != "" || !send.hasTL || len(send.list) != 1 || send.list[0] != "acme/service" {
		t.Fatalf("a send with a list of targets = %+v", send)
	}
	if len(send.stops) != 1 || send.stops[0] != "policy" {
		t.Fatalf("why it stops a run = %v", send.stops)
	}
	if deleted := tools["github/delete_file"]; deleted.named || deleted.reason != "category_not_allowed" {
		t.Fatalf("a delete = %+v", deleted)
	}
	if _, listed := tools["github/get_issue"]; listed {
		t.Fatal("a read that never stops a run is listed")
	}
	limits := body["limits"].(map[string]any)
	if limits["default_days"].(float64) < 1 || limits["max_runs_per_hour"].(float64) < 1 {
		t.Fatalf("limits = %v", limits)
	}

	// What the screen offers is what the route accepts, and what it refuses
	// is refused with the same reason.
	if response := h.do(t, http.MethodPost, grantPath(agent.hook.id),
		`{"tools":[{"toolkit_name":"github","tool_name":"delete_file","targets":["acme/service"]}],"confirm_private_data_can_leave":true}`, nil); response.Code != 422 ||
		decode(t, response)["reason"] != "category_not_allowed" {
		t.Fatalf("the route and the list disagree on a delete: %d %s", response.Code, response.Body.String())
	}
	h.makeGrant(t, agent.hook.id,
		`{"tools":[{"toolkit_name":"github","tool_name":"comment_on_issue","targets":["acme/service"]}],"confirm_private_data_can_leave":true}`)

	// An active grant is the reason a second one cannot be made.
	if body, _ := readCandidates(t, h, agent.hook.id); body["can_grant"] != false || body["blocked_by"] != "webhook_grant_exists" {
		t.Fatalf("after a grant = %v", body)
	}
}

func TestAToolOfAFamilyWithTargetsAndNoListCannotBeNamed(t *testing.T) {
	h := newWebhookHarness(t)
	agent := h.seedGrantAgent(t)
	h.allowGrants(t)
	h.setTier(t, agent, "high")
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
		`UPDATE %s.elitea_tools SET settings = '{}'::jsonb WHERE id = $1::uuid`, homeSchema), agent.toolID); err != nil {
		t.Fatal(err)
	}
	_, tools := readCandidates(t, h, agent.hook.id)
	if send := tools["github/comment_on_issue"]; send.named || send.reason != "target_list_required" {
		t.Fatalf("a send with no list of targets = %+v", send)
	}
	if response := h.do(t, http.MethodPost, grantPath(agent.hook.id),
		`{"tools":[{"toolkit_name":"github","tool_name":"comment_on_issue"}],"confirm_private_data_can_leave":true}`, nil); response.Code != 422 ||
		decode(t, response)["reason"] != "target_list_required" {
		t.Fatalf("the route and the list disagree: %d %s", response.Code, response.Body.String())
	}
}

func TestAWebhookThatCannotTakeAGrantSaysWhyInTheReasonOfTheCreateRoute(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(*testing.T, *harness, grantedAgent)
		status int
		reason string // the reason of the create route, and of blocked_by
	}{
		{"a paused webhook", func(t *testing.T, h *harness, a grantedAgent) { h.setWebhookState(t, a.hook.id, "paused") }, 422, "webhook_not_active"},
		{"a bearer webhook", func(t *testing.T, h *harness, a grantedAgent) {
			if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
				`UPDATE %s.inbound_webhooks SET auth_mode = 'token' WHERE id = $1::uuid`, homeSchema), a.hook.id); err != nil {
				t.Fatal(err)
			}
		}, 422, "unsigned_mode"},
		{"the draft version", func(t *testing.T, h *harness, a grantedAgent) {
			if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
				`UPDATE %s.application_versions SET name = 'base' WHERE id = $1`, homeSchema), a.hook.version); err != nil {
				t.Fatal(err)
			}
		}, 422, "base_version"},
		{"the platform forbids it", func(t *testing.T, h *harness, a grantedAgent) { h.setWebhookGrantsPlatform(t, "forbidden") }, 409, "webhook_grant_forbidden"},
		{"the project has it off", func(t *testing.T, h *harness, a grantedAgent) {
			if _, err := h.grantStore().SetProjectSwitch(context.Background(), grantProject, false, ownerUserID); err != nil {
				t.Fatal(err)
			}
		}, 409, "webhook_grant_project_off"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newWebhookHarness(t)
			agent := h.seedGrantAgent(t)
			h.allowGrants(t)
			tc.setup(t, h, agent)
			body, _ := readCandidates(t, h, agent.hook.id)
			if body["can_grant"] != false || body["blocked_by"] != tc.reason {
				t.Fatalf("candidates = %v, want blocked by %s", body, tc.reason)
			}
			response := h.do(t, http.MethodPost, grantPath(agent.hook.id), goodGrantBody, nil)
			got := decode(t, response)
			code, _ := got["code"].(string)
			reason, _ := got["reason"].(string)
			if response.Code != tc.status || (reason != tc.reason && code != tc.reason) {
				t.Fatalf("the create route = %d %v, want %d %s", response.Code, got, tc.status, tc.reason)
			}
		})
	}
}

func TestAMemberReadsTheToolsOfOwnWebhooksOnlyAndAnAdministratorReadsEvery(t *testing.T) {
	h := newWebhookHarness(t)
	other := h.seedGrantAgentFor(t, subjectUserID)
	h.allowGrants(t)
	if response := h.do(t, http.MethodGet, candidatesPath(other.hook.id), "", nil); response.Code != http.StatusNotFound {
		t.Fatalf("another member's webhook: %d, want 404", response.Code)
	}
	manager := newManagerHarness(t, h)
	response := manager.do(t, http.MethodGet, candidatesPath(other.hook.id), "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("an administrator reads it: %d %s", response.Code, response.Body.String())
	}
	// Reading is not owning: only the owner makes a grant, and the answer says so.
	if body := decode(t, response); body["caller_is_owner"] != false || body["can_grant"] != false || body["blocked_by"] != "webhook_not_owner" {
		t.Fatalf("an administrator who is not the owner: %v", body)
	}
	if response := manager.do(t, http.MethodPost, grantPath(other.hook.id), goodGrantBody, nil); response.Code != http.StatusForbidden {
		t.Fatalf("the create route agrees: %d", response.Code)
	}
	if response := h.do(t, http.MethodGet, candidatesPath(uuid.NewString()), "", nil); response.Code != http.StatusNotFound {
		t.Fatalf("an unknown webhook: %d", response.Code)
	}
}

func TestAListOfWebhooksNamesWhatEachRunsAndWhetherItHoldsAGrant(t *testing.T) {
	h := newWebhookHarness(t)
	agent := h.seedGrantAgent(t)
	plain := h.seedGrantAgent(t)
	h.allowGrants(t)
	h.makeGrant(t, agent.hook.id, goodGrantBody)
	response := h.do(t, http.MethodGet, fmt.Sprintf("/api/v2/projects/%s/inbound_webhooks", homeProject), "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("list: %d %s", response.Code, response.Body.String())
	}
	found := map[string]map[string]any{}
	for _, raw := range decode(t, response)["items"].([]any) {
		item := raw.(map[string]any)
		found[item["id"].(string)] = item
	}
	granted := found[agent.hook.id]
	if granted["caller_is_owner"] != true {
		t.Fatalf("the owner is not told they own it: %v", granted)
	}
	if granted == nil || granted["application_name"] == "" || granted["application_name"] == nil || granted["version_name"] == nil {
		t.Fatalf("the row has no names: %v", granted)
	}
	summary, _ := granted["grant"].(map[string]any)
	if summary["state"] != "active" || summary["tool_count"] != float64(1) {
		t.Fatalf("the grant summary = %v", granted["grant"])
	}
	if _, has := found[plain.hook.id]["grant"]; has {
		t.Fatal("a webhook that never had a grant shows one")
	}
}

func TestAnOldTriggerIsListedWithoutAddressOrSecretAndEndsTheListWhenRevoked(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipeline(t, h.pool, homeSchema, "Old report", ownerUserID)
	target := fmt.Sprintf("/api/v2/pipeline_triggers/prompt_lib/%s/%s", homeProject, version)
	if response := h.do(t, http.MethodPost, target, "", nil); response.Code >= 300 {
		t.Fatalf("make an old trigger: %d %s", response.Code, response.Body.String())
	}
	list := fmt.Sprintf("/api/v2/projects/%s/pipeline_inbound_triggers", homeProject)
	response := h.do(t, http.MethodGet, list, "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("list: %d %s", response.Code, response.Body.String())
	}
	if text := response.Body.String(); strings.Contains(text, "secret") || strings.Contains(text, "token_id") || strings.Contains(text, "url") {
		t.Fatalf("the list carries an address or a secret: %s", text)
	}
	items := decode(t, response)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["version_id"] != version.String() {
		t.Fatalf("items = %v", items)
	}
	// A manager sees triggers of others; a member does not.
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
		`UPDATE %s.pipeline_triggers SET created_by = $1 WHERE version_id = $2`, homeSchema), subjectUserID, version); err != nil {
		t.Fatal(err)
	}
	if items := decode(t, h.do(t, http.MethodGet, list, "", nil))["items"].([]any); len(items) != 0 {
		t.Fatalf("a member sees another member's old trigger: %v", items)
	}
	if items := decode(t, newManagerHarness(t, h).do(t, http.MethodGet, list, "", nil))["items"].([]any); len(items) != 1 {
		t.Fatalf("an administrator sees %d old triggers, want 1", len(items))
	}
	if response := h.do(t, http.MethodDelete, target, "", nil); response.Code >= 300 {
		t.Fatalf("revoke: %d", response.Code)
	}
	if items := decode(t, newManagerHarness(t, h).do(t, http.MethodGet, list, "", nil))["items"].([]any); len(items) != 0 {
		t.Fatalf("a revoked trigger is listed: %v", items)
	}
}

// waitingRun seeds a run that waits for an answer in a conversation that the
// webhook started and `author` wrote.
func (h *harness) waitingRun(t *testing.T, hook seededWebhook, author objectids.UserID) string {
	t.Helper()
	ctx := context.Background()
	installWaitingTable(t, h)
	var conversation string
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.chat_conversations (name, is_private, author_id, meta, source, created_at)
VALUES ('Run', TRUE, $1, jsonb_build_object('trigger_id', $2::text), 'elitea', now() AT TIME ZONE 'UTC')
RETURNING id::text`, homeSchema), author, hook.id).Scan(&conversation); err != nil {
		t.Fatalf("seed the conversation: %v", err)
	}
	if _, err := h.pool.Exec(ctx, `
INSERT INTO elitea_runtime.unattended_approval_actions
    (execution_id, interrupt_id, project_id, response_message_id, conversation_uuid, path, action, owner_user_id, trigger_origin, state, expires_at)
VALUES ($1, 'i1', $2, $3, $4::uuid, 'root', 'notify_and_wait', $5, 'webhook', 'WAITING', now() + interval '1 day')`,
		uuid.NewString(), homeProjectID, uuid.NewString(), conversation, author); err != nil {
		t.Fatalf("seed the waiting run: %v", err)
	}
	return conversation
}

func installWaitingTable(t *testing.T, h *harness) {
	t.Helper()
	installApprovalTables(t, h.pool)
	if _, err := h.pool.Exec(context.Background(), `CREATE TABLE IF NOT EXISTS elitea_runtime.unattended_approval_actions (
    execution_id text NOT NULL, interrupt_id text NOT NULL, project_id uuid NOT NULL, response_message_id text NOT NULL,
    conversation_uuid uuid NOT NULL, path text NOT NULL, action text NOT NULL, owner_user_id uuid NOT NULL,
    trigger_origin text NOT NULL, state text NOT NULL, expires_at timestamptz, created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (execution_id, interrupt_id))`); err != nil {
		t.Fatalf("install the waiting table: %v", err)
	}
}

func TestAWaitingRunIsAnsweredByItsOwnerAndByNobodyElse(t *testing.T) {
	h := newWebhookHarness(t)
	mine := h.seedGrantAgent(t)
	theirs := h.seedGrantAgentFor(t, subjectUserID)
	ownConversation := h.waitingRun(t, mine.hook, ownerUserID)
	otherConversation := h.waitingRun(t, theirs.hook, subjectUserID)
	list := fmt.Sprintf("/api/v2/projects/%s/webhook_waiting_runs", homeProject)

	member := decode(t, h.do(t, http.MethodGet, list, "", nil))["items"].([]any)
	if len(member) != 1 {
		t.Fatalf("a member sees %d waiting runs, want only their own: %v", len(member), member)
	}
	run := member[0].(map[string]any)
	if run["conversation_id"] != ownConversation || run["can_answer"] != true || run["webhook_id"] != mine.hook.id {
		t.Fatalf("own run = %v", run)
	}

	admin := decode(t, newManagerHarness(t, h).do(t, http.MethodGet, list, "", nil))["items"].([]any)
	if len(admin) != 2 {
		t.Fatalf("an administrator sees %d waiting runs, want 2", len(admin))
	}
	for _, raw := range admin {
		run := raw.(map[string]any)
		want := run["conversation_id"] == ownConversation
		if run["conversation_id"] == otherConversation && run["can_answer"] != false {
			t.Fatalf("an administrator who is not the owner may answer another's run: %v", run)
		}
		if run["can_answer"] != want {
			t.Fatalf("can_answer = %v for %v", run["can_answer"], run)
		}
	}
}
