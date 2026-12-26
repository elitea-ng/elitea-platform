package pipelinetriggers_test

// The grant of "run without asking" for a webhook (ADR-0069 decision 14, issue
// 4587), against a real PostgreSQL. Requires ELITEA_TEST_DATABASE_URL.
//
// What these tests turn on:
//
//   - a grant is made through the route, replaces the secret with no overlap,
//     and a body signed under the old secret is refused afterwards;
//   - every rule of the route is answered with its own typed reason;
//   - before EVERY delivery the server reads the grant again, and when anything
//     it was made for differs, the grant lapses, an audit row and a notice are
//     written, and the run still starts, as a run that asks;
//   - a withdrawal ends the grant and stops the runs that started under it.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

const grantToolkitSettings = `{"allowed_targets":["acme/service"],"pinned_tools":[` +
	`{"name":"drop_repo","category":"delete"},{"name":"charge","category":"payment"},{"name":"run_script","category":"code_execution"}]}`

// grantedAgent is an agent version with one toolkit (github, with a list of
// allowed targets) and a webhook that signs each request.
type grantedAgent struct {
	hook        seededWebhook
	application objectids.ApplicationID
	toolID      string
}

func (h *harness) seedGrantAgent(t *testing.T) grantedAgent {
	return h.seedGrantAgentFor(t, ownerUserID)
}

// seedGrantAgentFor is seedGrantAgent with a chosen owner of the webhook.
func (h *harness) seedGrantAgentFor(t *testing.T, owner objectids.UserID) grantedAgent {
	t.Helper()
	ctx := context.Background()
	version := seedAgent(t, h.pool, homeSchema, "Agent "+uuid.NewString(), ownerUserID)
	var application objectids.ApplicationID
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT application_id FROM %s.application_versions WHERE id = $1`, homeSchema), version).Scan(&application); err != nil {
		t.Fatalf("read the application: %v", err)
	}
	var toolID string
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.elitea_tools (name, type, owner_id, author_id, settings, created_at)
VALUES ('github', 'github', $1, $2, $3::jsonb, now() AT TIME ZONE 'UTC') RETURNING id::text`, homeSchema),
		homeProjectID, ownerUserID, grantToolkitSettings).Scan(&toolID); err != nil {
		t.Fatalf("seed the toolkit: %v", err)
	}
	if _, err := h.pool.Exec(ctx, fmt.Sprintf(`
INSERT INTO %s.entity_tool_mapping (tool_id, entity_id, entity_version_id, entity_type, selected_tools, created_at)
VALUES ($1::uuid, $2, $3, 'agent', NULL, now() AT TIME ZONE 'UTC')`, homeSchema), toolID, application, version); err != nil {
		t.Fatalf("attach the toolkit: %v", err)
	}
	hook := h.seedWebhook(t, webhookSeed{kind: "agent", version: version, authMode: "hmac_sha256", owner: owner})
	return grantedAgent{hook: hook, application: application, toolID: toolID}
}

func (h *harness) allowGrants(t *testing.T) {
	t.Helper()
	h.setWebhookGrantsPlatform(t, platformconfig.WebhookGrantsAllowed)
	if _, err := h.grantStore().SetProjectSwitch(context.Background(), grantProject, true, ownerUserID); err != nil {
		t.Fatalf("project switch: %v", err)
	}
}

func grantPath(id string) string { return hookPath(id) + "/grant" }

const goodGrantBody = `{"tools":[{"toolkit_name":"github","tool_name":"create_issue","targets":["acme/service"]}],` +
	`"confirm_private_data_can_leave":true}`

// markSensitive sets the sensitive tools of the administrators' guardrails: a
// JSON object of toolkit (type or name) to tool names.
func (h *harness) markSensitive(t *testing.T, value string) {
	t.Helper()
	if _, err := h.pool.Exec(context.Background(), `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('guardrails', 'sensitive_tools', $1::jsonb, now() AT TIME ZONE 'UTC')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value`, value); err != nil {
		t.Fatalf("mark the tool as sensitive: %v", err)
	}
}

// makeGrant makes the grant through the route and returns the new secret.
func (h *harness) makeGrant(t *testing.T, id, body string) string {
	t.Helper()
	response := h.do(t, http.MethodPost, grantPath(id), body, nil)
	if response.Code != http.StatusCreated {
		t.Fatalf("make a grant: status = %d, body = %s", response.Code, response.Body.String())
	}
	created := decode(t, response)
	webhook, _ := created["webhook"].(map[string]any)
	secret, _ := webhook["secret"].(string)
	if secret == "" {
		t.Fatalf("the answer has no new secret: %s", response.Body.String())
	}
	return secret
}

func (h *harness) lastStartGrant(t *testing.T) bool {
	t.Helper()
	request, ok := h.start.last()
	if !ok {
		t.Fatal("nothing was started")
	}
	return request.WebhookGrant != nil
}

func TestAGrantReplacesTheSecretAndAnOldSignedBodyIsRefused(t *testing.T) {
	h := newWebhookHarness(t)
	agent := h.seedGrantAgent(t)
	h.allowGrants(t)
	const captured = `{"input":"captured under the old secret"}`
	if status := h.sendSigned(t, agent.hook.id, agent.hook.secret, captured); status != http.StatusAccepted {
		t.Fatalf("a delivery before the grant: status = %d", status)
	}
	if h.lastStartGrant(t) {
		t.Fatal("a run before any grant carried a grant")
	}

	newSecret := h.makeGrant(t, agent.hook.id, goodGrantBody)
	if newSecret == agent.hook.secret {
		t.Fatal("the grant kept the old secret")
	}
	if status := h.sendSigned(t, agent.hook.id, agent.hook.secret, `{"input":"again, old secret"}`); status == http.StatusAccepted {
		t.Fatal("a body signed under the old secret was accepted after the grant")
	}
	if status := h.sendSigned(t, agent.hook.id, agent.hook.secret, captured); status == http.StatusAccepted {
		t.Fatal("the captured body was accepted again after the grant")
	}
	if status := h.sendSigned(t, agent.hook.id, newSecret, `{"input":"under the new secret"}`); status != http.StatusAccepted {
		t.Fatalf("a delivery under the new secret: status = %d", status)
	}
	if !h.lastStartGrant(t) {
		t.Fatal("a run under a valid grant carried no grant")
	}
	request, _ := h.start.last()
	if g := request.WebhookGrant; len(g.Tools) != 1 || g.Tools[0].ToolName != "create_issue" || g.VersionID != agent.hook.version {
		t.Fatalf("the grant of the run = %+v", g)
	}
	// The keys of the webhook are kept for the life of the secret.
	if kept, _ := h.keptKeys(t, agent.hook.id); kept == 0 {
		t.Fatal("the delivery keys of a webhook with a grant are not kept for the life of the secret")
	}
}

func TestAGrantIsRefusedWithATypedReasonForEachRule(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		setup  func(*testing.T, *harness, grantedAgent)
		status int
		reason string
	}{
		{"a tool the version does not have", `{"tools":[{"toolkit_name":"slack","tool_name":"post"}],"confirm_private_data_can_leave":true}`,
			nil, 422, "tool_not_resolved"},
		{"a delete tool", `{"tools":[{"toolkit_name":"github","tool_name":"drop_repo","targets":["acme/service"]}],"confirm_private_data_can_leave":true}`,
			nil, 422, "category_not_allowed"},
		{"a payment tool", `{"tools":[{"toolkit_name":"github","tool_name":"charge","targets":["acme/service"]}],"confirm_private_data_can_leave":true}`,
			nil, 422, "category_not_allowed"},
		{"a code execution tool", `{"tools":[{"toolkit_name":"github","tool_name":"run_script","targets":["acme/service"]}],"confirm_private_data_can_leave":true}`,
			nil, 422, "category_not_allowed"},
		{"targets that differ from the list", `{"tools":[{"toolkit_name":"github","tool_name":"create_issue","targets":["acme/other"]}],"confirm_private_data_can_leave":true}`,
			nil, 422, "targets_differ"},
		{"a toolkit with targets and no list", goodGrantBody,
			func(t *testing.T, h *harness, agent grantedAgent) {
				if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
					`UPDATE %s.elitea_tools SET settings = '{}'::jsonb WHERE id = $1::uuid`, homeSchema), agent.toolID); err != nil {
					t.Fatal(err)
				}
			}, 422, "target_list_required"},
		{"the private data is not confirmed", `{"tools":[{"toolkit_name":"github","tool_name":"create_issue","targets":["acme/service"]}]}`,
			nil, 422, "private_data_not_confirmed"},
		{"the critical tier", goodGrantBody,
			func(t *testing.T, h *harness, agent grantedAgent) {
				if _, err := h.pool.Exec(context.Background(),
					`INSERT INTO elitea_lifecycle.agent_registry (tenant_project_id, application_id, risk_tier) VALUES ($1, $2, 'critical')`,
					homeProjectID, agent.application); err != nil {
					t.Fatal(err)
				}
			}, 422, "tier_not_allowed"},
		{"a bearer webhook", goodGrantBody,
			func(t *testing.T, h *harness, agent grantedAgent) {
				if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
					`UPDATE %s.inbound_webhooks SET auth_mode = 'token' WHERE id = $1::uuid`, homeSchema), agent.hook.id); err != nil {
					t.Fatal(err)
				}
			}, 422, "unsigned_mode"},
		{"a webhook that is paused", goodGrantBody,
			func(t *testing.T, h *harness, agent grantedAgent) { h.setWebhookState(t, agent.hook.id, "paused") }, 422, "webhook_not_active"},
		{"the draft version", goodGrantBody,
			func(t *testing.T, h *harness, agent grantedAgent) {
				if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
					`UPDATE %s.application_versions SET name = 'base' WHERE id = $1`, homeSchema), agent.hook.version); err != nil {
					t.Fatal(err)
				}
			}, 422, "base_version"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newWebhookHarness(t)
			agent := h.seedGrantAgent(t)
			h.allowGrants(t)
			if tc.setup != nil {
				tc.setup(t, h, agent)
			}
			var rotatedBefore *time.Time
			if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
				`SELECT rotated_at FROM %s.inbound_webhooks WHERE id = $1::uuid`, homeSchema), agent.hook.id).Scan(&rotatedBefore); err != nil {
				t.Fatal(err)
			}
			response := h.do(t, http.MethodPost, grantPath(agent.hook.id), tc.body, nil)
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d; body = %s", response.Code, tc.status, response.Body.String())
			}
			body := decode(t, response)
			if body["reason"] != tc.reason || body["code"] != "webhook_grant_refused" {
				t.Fatalf("answer = %v, want reason %q", body, tc.reason)
			}
			if _, err := h.grantStore().Active(context.Background(), grantProject, uuid.MustParse(agent.hook.id)); err == nil {
				t.Fatal("a refused grant was stored")
			}
			// A refusal leaves the secret as it was. (A bearer or paused webhook
			// refuses a signed body for its own reason, so it is read from the store.)
			var rotatedAfter *time.Time
			if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
				`SELECT rotated_at FROM %s.inbound_webhooks WHERE id = $1::uuid`, homeSchema), agent.hook.id).Scan(&rotatedAfter); err != nil {
				t.Fatal(err)
			}
			if !sameInstant(rotatedBefore, rotatedAfter) {
				t.Fatal("a refused grant replaced the secret")
			}
		})
	}
}

func TestAGrantNeedsTheSwitchesAndTheOwner(t *testing.T) {
	h := newWebhookHarness(t)
	agent := h.seedGrantAgent(t)
	// Fresh install: the platform allows grants, the project has not turned
	// them on, so none can be made.
	response := h.do(t, http.MethodPost, grantPath(agent.hook.id), goodGrantBody, nil)
	if response.Code != http.StatusConflict || decode(t, response)["code"] != "webhook_grant_project_off" {
		t.Fatalf("with the project off: %d %s", response.Code, response.Body.String())
	}
	h.setWebhookGrantsPlatform(t, platformconfig.WebhookGrantsForbidden)
	response = h.do(t, http.MethodPost, grantPath(agent.hook.id), goodGrantBody, nil)
	if response.Code != http.StatusConflict || decode(t, response)["code"] != "webhook_grant_forbidden" {
		t.Fatalf("with the platform forbidding: %d %s", response.Code, response.Body.String())
	}
	h.setWebhookGrantsPlatform(t, platformconfig.WebhookGrantsAllowed)
	h.allowGrants(t)
	h.makeGrant(t, agent.hook.id, goodGrantBody)
	response = h.do(t, http.MethodPost, grantPath(agent.hook.id), goodGrantBody, nil)
	if response.Code != http.StatusConflict || decode(t, response)["code"] != "webhook_grant_exists" {
		t.Fatalf("a second grant: %d %s", response.Code, response.Body.String())
	}
	// Someone who is not the owner may not make one.
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
		`UPDATE %s.inbound_webhooks SET owner_id = $2 WHERE id = $1::uuid`, homeSchema), agent.hook.id, objectids.UserIDFromTestNumber(99)); err != nil {
		t.Fatal(err)
	}
	response = h.do(t, http.MethodPost, grantPath(agent.hook.id), goodGrantBody, nil)
	if response.Code != http.StatusForbidden {
		t.Fatalf("a caller that is not the owner: %d %s", response.Code, response.Body.String())
	}
}

// Each change is read again at the next delivery. The grant lapses with its
// reason, an audit row and a notice, and the run STARTS, with no grant: the
// webhook asks again.
func TestEveryChangeLapsesTheGrantAtTheNextDeliveryAndTheRunAsks(t *testing.T) {
	cases := []struct {
		name   string
		change func(*testing.T, *harness, grantedAgent)
		reason string
	}{
		{"the tool set changes", func(t *testing.T, h *harness, agent grantedAgent) {
			if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
				`UPDATE %s.elitea_tools SET settings = '{"allowed_targets":["acme/service","acme/other"]}'::jsonb WHERE id = $1::uuid`, homeSchema), agent.toolID); err != nil {
				t.Fatal(err)
			}
		}, repos.WebhookGrantLapseToolsChanged},
		{"a toolkit is added", func(t *testing.T, h *harness, agent grantedAgent) {
			var extra string
			if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(`
INSERT INTO %s.elitea_tools (name, type, owner_id, author_id, settings, created_at)
VALUES ('mail', 'mail', $1, $2, '{}'::jsonb, now() AT TIME ZONE 'UTC') RETURNING id::text`, homeSchema),
				homeProjectID, ownerUserID).Scan(&extra); err != nil {
				t.Fatal(err)
			}
			if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(`
INSERT INTO %s.entity_tool_mapping (tool_id, entity_id, entity_version_id, entity_type, selected_tools, created_at)
VALUES ($1::uuid, $2, $3, 'agent', NULL, now() AT TIME ZONE 'UTC')`, homeSchema), extra, agent.application, agent.hook.version); err != nil {
				t.Fatal(err)
			}
		}, repos.WebhookGrantLapseToolsChanged},
		{"the secret changes", func(t *testing.T, h *harness, agent grantedAgent) {
			if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
				`UPDATE %s.inbound_webhooks SET rotated_at = rotated_at + interval '1 second' WHERE id = $1::uuid`, homeSchema), agent.hook.id); err != nil {
				t.Fatal(err)
			}
		}, repos.WebhookGrantLapseSecretChanged},
		{"the grant is past its end", func(t *testing.T, h *harness, agent grantedAgent) {
			if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
				`UPDATE %s.inbound_webhook_grants SET expires_at = now() - interval '1 minute' WHERE binding_id = $1::uuid`, homeSchema), agent.hook.id); err != nil {
				t.Fatal(err)
			}
		}, repos.WebhookGrantLapseExpired},
		{"the platform forbids", func(t *testing.T, h *harness, _ grantedAgent) {
			h.setWebhookGrantsPlatform(t, platformconfig.WebhookGrantsForbidden)
		}, repos.WebhookGrantLapsePlatformOff},
		{"the project switch goes off", func(t *testing.T, h *harness, _ grantedAgent) {
			if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
				`UPDATE %s.inbound_webhook_project_settings SET webhook_grants = false`, homeSchema)); err != nil {
				t.Fatal(err)
			}
		}, repos.WebhookGrantLapseProjectOff},
		{"the critical tier", func(t *testing.T, h *harness, agent grantedAgent) {
			if _, err := h.pool.Exec(context.Background(),
				`INSERT INTO elitea_lifecycle.agent_registry (tenant_project_id, application_id, risk_tier) VALUES ($1, $2, 'critical')`,
				homeProjectID, agent.application); err != nil {
				t.Fatal(err)
			}
		}, repos.WebhookGrantLapsePolicyChanged},
		{"an administrator withholds the category", func(t *testing.T, h *harness, _ grantedAgent) {
			if _, err := h.pool.Exec(context.Background(), `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('approvals', 'unattended_withheld_categories', '["write"]'::jsonb, now() AT TIME ZONE 'UTC')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value`); err != nil {
				t.Fatal(err)
			}
		}, repos.WebhookGrantLapsePolicyChanged},
		{"an administrator marks the granted tool as sensitive", func(t *testing.T, h *harness, _ grantedAgent) {
			h.markSensitive(t, `{"github":["create_issue"]}`)
		}, repos.WebhookGrantLapsePolicyChanged},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newWebhookHarness(t)
			agent := h.seedGrantAgent(t)
			h.allowGrants(t)
			secret := h.makeGrant(t, agent.hook.id, goodGrantBody)
			if status := h.sendSigned(t, agent.hook.id, secret, `{"input":"before the change"}`); status != http.StatusAccepted || !h.lastStartGrant(t) {
				t.Fatalf("before the change: status = %d, grant = %v", status, h.lastStartGrant(t))
			}
			tc.change(t, h, agent)
			if status := h.sendSigned(t, agent.hook.id, secret, `{"input":"after the change"}`); status != http.StatusAccepted {
				t.Fatalf("after the change the run must still start and ask: status = %d", status)
			}
			if h.lastStartGrant(t) {
				t.Fatalf("a run after %q carried the grant", tc.name)
			}
			last, err := h.grantStore().Latest(context.Background(), grantProject, uuid.MustParse(agent.hook.id))
			if err != nil || last.State != repos.WebhookGrantLapsed || last.LapseReason != tc.reason {
				t.Fatalf("the grant after the change: %+v, %v; want lapsed for %s", last, err, tc.reason)
			}
			if events := h.grantLapseEvents(); len(events) != 1 || events[0].HTTPRoute != "grant:"+tc.reason {
				t.Fatalf("audit rows: %+v", events)
			}
			if h.grantNotices(t) != 1 {
				t.Fatalf("notices = %d", h.grantNotices(t))
			}
			// The next run asks too, and no second lapse is written.
			if status := h.sendSigned(t, agent.hook.id, secret, `{"input":"a third run"}`); status != http.StatusAccepted || h.lastStartGrant(t) {
				t.Fatalf("a later run: status = %d, grant = %v", status, h.lastStartGrant(t))
			}
			if len(h.grantLapseEvents()) != 1 {
				t.Fatal("a second lapse row was written")
			}
		})
	}
}

// What cannot be reached by a delivery is read through the same check.
func TestTheCheckAlsoCatchesAMovedVersionAChangedModeAndAnOwnerChange(t *testing.T) {
	cases := []struct {
		name   string
		change func(*testing.T, *harness, grantedAgent)
		reason string
	}{
		{"the webhook moves to another version", func(t *testing.T, h *harness, agent grantedAgent) {
			second := h.seedSecondVersion(t, agent.hook.version)
			if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
				`UPDATE %s.inbound_webhooks SET version_id = $2 WHERE id = $1::uuid`, homeSchema), agent.hook.id, second); err != nil {
				t.Fatal(err)
			}
		}, repos.WebhookGrantLapseVersionMoved},
		{"the mode becomes a bearer secret", func(t *testing.T, h *harness, agent grantedAgent) {
			if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
				`UPDATE %s.inbound_webhooks SET auth_mode = 'token' WHERE id = $1::uuid`, homeSchema), agent.hook.id); err != nil {
				t.Fatal(err)
			}
		}, repos.WebhookGrantLapseAuthMode},
		{"the owner changes", func(t *testing.T, h *harness, agent grantedAgent) {
			if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
				`UPDATE %s.inbound_webhooks SET owner_id = $2 WHERE id = $1::uuid`, homeSchema), agent.hook.id, objectids.UserIDFromTestNumber(99)); err != nil {
				t.Fatal(err)
			}
		}, repos.WebhookGrantLapseOwnerChange},
		{"the webhook is suspended", func(t *testing.T, h *harness, agent grantedAgent) { h.setWebhookState(t, agent.hook.id, "suspended") },
			repos.WebhookGrantLapseSuspended},
		{"the webhook is revoked", func(t *testing.T, h *harness, agent grantedAgent) { h.setWebhookState(t, agent.hook.id, "revoked") },
			repos.WebhookGrantLapseRevoked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newWebhookHarness(t)
			agent := h.seedGrantAgent(t)
			h.allowGrants(t)
			h.makeGrant(t, agent.hook.id, goodGrantBody)
			if reason, differs := h.handler.GrantHoldsForTest(context.Background(), grantProject, agent.hook.id); differs || reason != "" {
				t.Fatalf("a fresh grant: %q, %v", reason, differs)
			}
			tc.change(t, h, agent)
			if reason, differs := h.handler.GrantHoldsForTest(context.Background(), grantProject, agent.hook.id); !differs || reason != tc.reason {
				t.Fatalf("after the change: %q, %v; want %s", reason, differs, tc.reason)
			}
		})
	}
}

// An owner who lost access ends the grant at the delivery that finds it.
func TestAnOwnerWhoLostAccessEndsTheGrantAndSuspendsTheWebhook(t *testing.T) {
	h := newWebhookHarness(t)
	agent := h.seedGrantAgent(t)
	h.allowGrants(t)
	secret := h.makeGrant(t, agent.hook.id, goodGrantBody)
	other := objectids.UserIDFromTestNumber(77)
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
		`UPDATE %s.inbound_webhooks SET owner_id = $2, created_by = $2 WHERE id = $1::uuid`, homeSchema), agent.hook.id, other); err != nil {
		t.Fatal(err)
	}
	before := h.start.count()
	if status := h.sendSigned(t, agent.hook.id, secret, `{"input":"the owner left"}`); status == http.StatusAccepted {
		t.Fatal("a run started for an owner with no access")
	}
	if h.start.count() != before {
		t.Fatal("a run started for an owner with no access")
	}
	last, err := h.grantStore().Latest(context.Background(), grantProject, uuid.MustParse(agent.hook.id))
	if err != nil || last.State != repos.WebhookGrantLapsed || last.LapseReason != repos.WebhookGrantLapseOwnerAccess {
		t.Fatalf("the grant after the owner lost access: %+v, %v", last, err)
	}
	if h.webhookState(t, agent.hook.id) != "suspended" {
		t.Fatalf("the webhook is %s", h.webhookState(t, agent.hook.id))
	}
}

func TestARotationAndARevokeAndAMoveLapseTheGrantAtOnce(t *testing.T) {
	for name, act := range map[string]func(*testing.T, *harness, grantedAgent) (string, bool){
		"a rotation": func(t *testing.T, h *harness, agent grantedAgent) (string, bool) {
			response := h.do(t, http.MethodPost, hookPath(agent.hook.id)+":rotate", `{"overlap_hours":1}`, nil)
			return repos.WebhookGrantLapseSecretChanged, response.Code == http.StatusOK
		},
		"a regeneration": func(t *testing.T, h *harness, agent grantedAgent) (string, bool) {
			response := h.do(t, http.MethodPost, hookPath(agent.hook.id)+":regenerate", `{}`, nil)
			return repos.WebhookGrantLapseSecretChanged, response.Code == http.StatusOK
		},
		"a revoke": func(t *testing.T, h *harness, agent grantedAgent) (string, bool) {
			response := h.do(t, http.MethodDelete, hookPath(agent.hook.id), "", nil)
			return repos.WebhookGrantLapseRevoked, response.Code == http.StatusOK
		},
		"a move to another version": func(t *testing.T, h *harness, agent grantedAgent) (string, bool) {
			second := h.seedSecondVersion(t, agent.hook.version)
			response := h.do(t, http.MethodPost, hookPath(agent.hook.id)+":move_to_version",
				fmt.Sprintf(`{"version_id":%q}`, second.String()), nil)
			return repos.WebhookGrantLapseVersionMoved, response.Code == http.StatusOK
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newWebhookHarness(t)
			agent := h.seedGrantAgent(t)
			h.allowGrants(t)
			h.makeGrant(t, agent.hook.id, goodGrantBody)
			reason, ok := act(t, h, agent)
			if !ok {
				t.Fatal("the change was refused")
			}
			last, err := h.grantStore().Latest(context.Background(), grantProject, uuid.MustParse(agent.hook.id))
			if err != nil || last.State != repos.WebhookGrantLapsed || last.LapseReason != reason {
				t.Fatalf("the grant: %+v, %v; want lapsed for %s", last, err, reason)
			}
		})
	}
}

func TestAWithdrawalEndsTheGrantAndAnUntouchedWebhookAsksAgain(t *testing.T) {
	h := newWebhookHarness(t)
	agent := h.seedGrantAgent(t)
	h.allowGrants(t)
	secret := h.makeGrant(t, agent.hook.id, goodGrantBody)
	response := h.do(t, http.MethodDelete, grantPath(agent.hook.id), "", nil)
	if response.Code != http.StatusOK || decode(t, response)["state"] != "withdrawn" {
		t.Fatalf("withdraw: %d %s", response.Code, response.Body.String())
	}
	if status := h.sendSigned(t, agent.hook.id, secret, `{"input":"after the withdrawal"}`); status != http.StatusAccepted || h.lastStartGrant(t) {
		t.Fatalf("after the withdrawal: status = %d, grant = %v", status, h.lastStartGrant(t))
	}
	if response := h.do(t, http.MethodDelete, grantPath(agent.hook.id), "", nil); response.Code != http.StatusNotFound {
		t.Fatalf("a second withdrawal: %d", response.Code)
	}
	if response := h.do(t, http.MethodPost, grantPath(agent.hook.id)+":renew", `{}`, nil); response.Code != http.StatusNotFound {
		t.Fatalf("a renewal of an ended grant: %d", response.Code)
	}
}

func TestARenewalMovesTheEndAndRefusesAGrantThatNoLongerHolds(t *testing.T) {
	h := newWebhookHarness(t)
	agent := h.seedGrantAgent(t)
	h.allowGrants(t)
	h.makeGrant(t, agent.hook.id, goodGrantBody)
	end := time.Now().Add(10 * 24 * time.Hour).UTC().Format(time.RFC3339)
	response := h.do(t, http.MethodPost, grantPath(agent.hook.id)+":renew", fmt.Sprintf(`{"expires_at":%q}`, end), nil)
	if response.Code != http.StatusOK || decode(t, response)["renewed_at"] == nil {
		t.Fatalf("renew: %d %s", response.Code, response.Body.String())
	}
	tooFar := time.Now().Add(400 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if response := h.do(t, http.MethodPost, grantPath(agent.hook.id)+":renew", fmt.Sprintf(`{"expires_at":%q}`, tooFar), nil); response.Code != http.StatusBadRequest {
		t.Fatalf("an end past the maximum: %d", response.Code)
	}
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
		`UPDATE %s.elitea_tools SET settings = '{"allowed_targets":["acme/service","acme/other"]}'::jsonb WHERE id = $1::uuid`, homeSchema), agent.toolID); err != nil {
		t.Fatal(err)
	}
	response = h.do(t, http.MethodPost, grantPath(agent.hook.id)+":renew", `{}`, nil)
	if response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), "no_longer_holds") {
		t.Fatalf("a renewal after the tools changed: %d %s", response.Code, response.Body.String())
	}
	// The refusal says what changed, so a screen can tell the owner.
	if got := decode(t, response)["lapse_reason"]; got != repos.WebhookGrantLapseToolsChanged {
		t.Fatalf("lapse_reason of the refused renewal = %v, want %s", got, repos.WebhookGrantLapseToolsChanged)
	}
	last, err := h.grantStore().Latest(context.Background(), grantProject, uuid.MustParse(agent.hook.id))
	if err != nil || last.State != repos.WebhookGrantLapsed || last.LapseReason != repos.WebhookGrantLapseToolsChanged {
		t.Fatalf("the grant after the refused renewal: %+v, %v", last, err)
	}
}

// At a limit the grant stops for the period: the next delivery starts and asks,
// the owner is told once, and the grant itself stays active for the next period.
func TestAtALimitTheNextDeliveryAsksAndTheOwnerIsToldOnce(t *testing.T) {
	cases := map[string]struct {
		body  string
		limit string
		seed  func(*testing.T, *harness, string)
	}{
		"uses per day": {
			`{"tools":[{"toolkit_name":"github","tool_name":"create_issue","targets":["acme/service"]}],"confirm_private_data_can_leave":true,"max_uses_per_day":1}`,
			"uses_per_day",
			func(t *testing.T, h *harness, grantID string) {
				if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(`
INSERT INTO %s.inbound_webhook_grant_usage (grant_id, period, period_start, uses)
VALUES ($1::uuid, 'day', date_trunc('day', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', 1)`, homeSchema), grantID); err != nil {
					t.Fatal(err)
				}
			},
		},
		"runs per hour": {
			`{"tools":[{"toolkit_name":"github","tool_name":"create_issue","targets":["acme/service"]}],"confirm_private_data_can_leave":true,"max_runs_per_hour":1}`,
			"runs_per_hour",
			func(*testing.T, *harness, string) {},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newWebhookHarness(t)
			agent := h.seedGrantAgent(t)
			h.allowGrants(t)
			response := h.do(t, http.MethodPost, grantPath(agent.hook.id), tc.body, nil)
			if response.Code != http.StatusCreated {
				t.Fatalf("make a grant: %d %s", response.Code, response.Body.String())
			}
			created := decode(t, response)
			secret := created["webhook"].(map[string]any)["secret"].(string)
			grantID := created["grant"].(map[string]any)["id"].(string)
			if name == "runs per hour" {
				// The first run takes the only place of the hour.
				if status := h.sendSigned(t, agent.hook.id, secret, `{"input":"first"}`); status != http.StatusAccepted || !h.lastStartGrant(t) {
					t.Fatalf("the first run: status = %d, grant = %v", status, h.lastStartGrant(t))
				}
			}
			tc.seed(t, h, grantID)
			for i := range 2 {
				if status := h.sendSigned(t, agent.hook.id, secret, fmt.Sprintf(`{"input":"at the limit %d"}`, i)); status != http.StatusAccepted {
					t.Fatalf("a delivery at the limit must start and ask: status = %d", status)
				}
				if h.lastStartGrant(t) {
					t.Fatal("a run at the limit carried the grant")
				}
			}
			if got := h.count(t, `SELECT count(*) FROM centry.notifications WHERE event_type = 'inbound_webhook_grant_limit'`); got != 1 {
				t.Fatalf("limit notices = %d, want 1 for the period", got)
			}
			last, err := h.grantStore().Active(context.Background(), grantProject, uuid.MustParse(agent.hook.id))
			if err != nil || last.State != repos.WebhookGrantActive {
				t.Fatalf("the grant after the limit: %+v, %v; it stays active for the next period", last, err)
			}
		})
	}
}

func TestAProjectAdministratorWithdrawsEveryGrantAtOnce(t *testing.T) {
	h := newWebhookHarness(t)
	first, second := h.seedGrantAgent(t), h.seedGrantAgent(t)
	h.allowGrants(t)
	h.makeGrant(t, first.hook.id, goodGrantBody)
	h.makeGrant(t, second.hook.id, goodGrantBody)
	path := fmt.Sprintf("/api/v2/projects/%s/webhook_grants:withdraw_all", homeProject)
	// The owner of the harness holds no manage permission.
	if response := h.do(t, http.MethodPost, path, "", nil); response.Code != http.StatusForbidden {
		t.Fatalf("a caller without the manage permission: %d", response.Code)
	}
	manager := newManagerHarness(t, h)
	response := manager.do(t, http.MethodPost, path, "", nil)
	if response.Code != http.StatusOK || decode(t, response)["withdrawn"] != float64(2) {
		t.Fatalf("withdraw all: %d %s", response.Code, response.Body.String())
	}
	for _, id := range []string{first.hook.id, second.hook.id} {
		if _, err := h.grantStore().Active(context.Background(), grantProject, uuid.MustParse(id)); err == nil {
			t.Fatalf("webhook %s still has an active grant", id)
		}
	}
	// And the switch of the project: only a manager reads it, and off ends grants.
	settings := fmt.Sprintf("/api/v2/projects/%s/webhook_grant_settings", homeProject)
	if response := h.do(t, http.MethodGet, settings, "", nil); response.Code != http.StatusForbidden {
		t.Fatalf("settings without the manage permission: %d", response.Code)
	}
	if response := manager.do(t, http.MethodPut, settings, `{"project_enabled":false}`, nil); response.Code != http.StatusOK ||
		decode(t, response)["project_enabled"] != false {
		t.Fatalf("switch off: %d %s", response.Code, response.Body.String())
	}
	if response := h.do(t, http.MethodPost, grantPath(first.hook.id), goodGrantBody, nil); response.Code != http.StatusConflict {
		t.Fatalf("a grant with the project off: %d", response.Code)
	}
}

// newManagerHarness is the same database with a caller who also holds the
// manage permission of the webhooks.
func newManagerHarness(t *testing.T, h *harness) *harness {
	t.Helper()
	handler := pipelinetriggers.NewPlatformHandler(
		h.pool, h.start, h.vault,
		fixedPermissions{
			userID: ownerUserID, projectID: homeProject,
			permissions: []string{pipelinetriggers.RunPermission, pipelinetriggers.ManagePermission},
		},
		h.recorder, nil, nil, nil,
	)
	return &harness{pool: h.pool, start: h.start, vault: h.vault, recorder: h.recorder, handler: handler, router: mountRoutes(handler)}
}

// The grant is audited with the annotation the audit middleware turns into a row.
func TestMakingAGrantIsAnnotatedForTheAuditLog(t *testing.T) {
	h := newWebhookHarness(t)
	agent := h.seedGrantAgent(t)
	h.allowGrants(t)
	ctx, slot := audit.ContextWithAnnotationSlot(context.Background())
	request := httptest.NewRequest(http.MethodPost, grantPath(agent.hook.id), strings.NewReader(goodGrantBody)).WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	h.router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("make a grant: %d %s", recorder.Code, recorder.Body.String())
	}
	got, ok := slot.Read()
	if !ok || got.Action != "inbound_webhook.grant_created" || got.EntityName != agent.hook.id {
		t.Fatalf("annotation = %+v, %v", got, ok)
	}
}

func sameInstant(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// grantDraft is a grant of the agent that the store would accept.
func grantDraft(agent grantedAgent, webhook uuid.UUID) repos.NewWebhookGrant {
	return grantDraftFor(agent, webhook, ownerUserID)
}

func grantDraftFor(agent grantedAgent, webhook uuid.UUID, owner objectids.UserID) repos.NewWebhookGrant {
	return repos.NewWebhookGrant{
		ProjectID: grantProject, WebhookID: webhook, VersionID: agent.hook.version, OwnerID: owner, CreatedBy: owner,
		Tools: []repos.WebhookGrantTool{{
			ToolkitName: "github", ToolkitID: agent.toolID, ToolName: "create_issue", Category: "write", Targets: []string{"acme/service"},
		}},
		ToolSetDigest: "sha256:draft", ExpiresAt: time.Now().Add(48 * time.Hour), SecretRotatedAt: time.Now(),
	}
}
