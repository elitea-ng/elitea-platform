package pipelinetriggers_test

// What an independent review asked for (ADR-0069 decision 14, issues 4587 and
// 4588), against a real PostgreSQL. Requires ELITEA_TEST_DATABASE_URL.
//
//   - a refused or failed grant leaves the old secret working, because the
//     secret and the grant are one write;
//   - a grant is bound to its toolkits by id: a rename, a swap of names and a
//     nested agent end it or refuse it;
//   - the delivery keys are deleted by the scheduled sweep, in batches, and not
//     by every delivery;
//   - the place a delivery took in the hour is given back when the start fails
//     or starts without the grant;
//   - a renewal needs no body, a change of the switch is audited, and the owner
//     is told when an administrator withdraws a grant.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/mandate"
)

// oldSecretStillWorks sends a signed body under the secret the webhook had
// before the refused call, and reads that the secret did not change.
func (h *harness) oldSecretStillWorks(t *testing.T, agent grantedAgent, secret string, rotatedBefore *time.Time) {
	t.Helper()
	if status := h.sendSigned(t, agent.hook.id, secret, `{"input":"the old secret still works"}`); status != http.StatusAccepted {
		t.Fatalf("a delivery under the old secret after a refused grant: status = %d", status)
	}
	var rotatedAfter *time.Time
	var keep bool
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT rotated_at, keys_for_secret_life FROM %s.inbound_webhooks WHERE id = $1::uuid`, homeSchema), agent.hook.id).Scan(&rotatedAfter, &keep); err != nil {
		t.Fatal(err)
	}
	if !sameInstant(rotatedBefore, rotatedAfter) {
		t.Fatal("a refused grant changed the secret of the webhook")
	}
	if keep {
		t.Fatal("a refused grant switched on the long keys")
	}
}

func (h *harness) rotatedAt(t *testing.T, id string) *time.Time {
	t.Helper()
	var at *time.Time
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT rotated_at FROM %s.inbound_webhooks WHERE id = $1::uuid`, homeSchema), id).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

func TestARefusedGrantLeavesTheOldSecretWorking(t *testing.T) {
	good := `"tools":[{"toolkit_name":"github","tool_name":"create_issue","targets":["acme/service"]}],"confirm_private_data_can_leave":true`
	cases := []struct {
		name   string
		body   string
		setup  func(*testing.T, *harness, grantedAgent)
		status int
	}{
		{"an end date in the past", `{` + good + `,"expires_at":"2020-01-01T00:00:00Z"}`, nil, http.StatusBadRequest},
		{"more runs per hour than the platform allows", `{` + good + `,"max_runs_per_hour":100000}`, nil, http.StatusBadRequest},
		{"more uses per day than the platform allows", `{` + good + `,"max_uses_per_day":100000}`, nil, http.StatusBadRequest},
		{"an end date too far away", `{` + good + `,"expires_at":"2099-01-01T00:00:00Z"}`, nil, http.StatusBadRequest},
		{"the switch of the project off", `{` + good + `}`, func(t *testing.T, h *harness, _ grantedAgent) {
			if _, err := h.grantStore().SetProjectSwitch(context.Background(), grantProject, false, ownerUserID); err != nil {
				t.Fatal(err)
			}
		}, http.StatusConflict},
		{"a grant that is already active", `{` + good + `}`, func(t *testing.T, h *harness, agent grantedAgent) {
			id := uuid.MustParse(agent.hook.id)
			if _, err := h.grantStore().Create(context.Background(), grantDraft(agent, id)); err != nil {
				t.Fatal(err)
			}
		}, http.StatusConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newWebhookHarness(t)
			agent := h.seedGrantAgent(t)
			h.allowGrants(t)
			if tc.setup != nil {
				tc.setup(t, h, agent)
			}
			before := h.rotatedAt(t, agent.hook.id)
			response := h.do(t, http.MethodPost, grantPath(agent.hook.id), tc.body, nil)
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d; body = %s", response.Code, tc.status, response.Body.String())
			}
			h.oldSecretStillWorks(t, agent, agent.hook.secret, before)
		})
	}
}

// An insert that fails inside the write (a race that the early checks cannot
// see) rolls the secret back, and puts the old secret back in the vault.
func TestAGrantInsertThatFailsInTheWriteRestoresTheOldSecret(t *testing.T) {
	h := newWebhookHarness(t)
	agent := h.seedGrantAgent(t)
	h.allowGrants(t)
	for _, statement := range []string{
		fmt.Sprintf(`CREATE FUNCTION %s.refuse_grant_for_test() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused for the test'; END $$`, homeSchema),
		fmt.Sprintf(`CREATE TRIGGER refuse_grant_for_test BEFORE INSERT ON %s.inbound_webhook_grants FOR EACH ROW EXECUTE FUNCTION %s.refuse_grant_for_test()`, homeSchema, homeSchema),
	} {
		if _, err := h.pool.Exec(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
	before := h.rotatedAt(t, agent.hook.id)
	response := h.do(t, http.MethodPost, grantPath(agent.hook.id), goodGrantBody, nil)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body = %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), `"secret"`) {
		t.Fatal("a failed grant showed a secret")
	}
	h.oldSecretStillWorks(t, agent, agent.hook.secret, before)
}

func TestAToolkitThatIsRenamedOrSwappedEndsTheGrant(t *testing.T) {
	h := newWebhookHarness(t)
	agent := h.seedGrantAgent(t)
	h.allowGrants(t)
	// A second toolkit of the same kind, so the swap has two names to exchange.
	var second string
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(`
INSERT INTO %s.elitea_tools (name, type, owner_id, author_id, settings, created_at)
VALUES ('other', 'github', $1, $2, $3::jsonb, now() AT TIME ZONE 'UTC') RETURNING id::text`, homeSchema),
		homeProjectID, ownerUserID, grantToolkitSettings).Scan(&second); err != nil {
		t.Fatal(err)
	}
	var version string
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT entity_version_id::text FROM %s.entity_tool_mapping WHERE tool_id = $1::uuid`, homeSchema), agent.toolID).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(`
INSERT INTO %s.entity_tool_mapping (tool_id, entity_id, entity_version_id, entity_type, selected_tools, created_at)
VALUES ($1::uuid, $2, $3::uuid, 'agent', NULL, now() AT TIME ZONE 'UTC')`, homeSchema), second, agent.application, version); err != nil {
		t.Fatal(err)
	}
	secret := h.makeGrant(t, agent.hook.id, goodGrantBody)
	if status := h.sendSigned(t, agent.hook.id, secret, `{"input":"before"}`); status != http.StatusAccepted || !h.lastStartGrant(t) {
		t.Fatalf("a run before the swap: status = %d, grant = %v", status, h.lastStartGrant(t))
	}
	// The names are exchanged: the toolkit that was "github" is now "other", and
	// "other" is now "github". The toolkit ids, their settings and the digest of
	// the tool set did not change; the name that the run matches did.
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(`
UPDATE %[1]s.elitea_tools SET name = CASE id WHEN $1::uuid THEN 'other' ELSE 'github' END WHERE id IN ($1::uuid, $2::uuid)`, homeSchema),
		agent.toolID, second); err != nil {
		t.Fatal(err)
	}
	if status := h.sendSigned(t, agent.hook.id, secret, `{"input":"after the swap"}`); status != http.StatusAccepted {
		t.Fatalf("a run after the swap: status = %d", status)
	}
	if h.lastStartGrant(t) {
		t.Fatal("a toolkit that took the name of the granted one took the grant")
	}
	grant, err := h.grantStore().Latest(context.Background(), grantProject, uuid.MustParse(agent.hook.id))
	if err != nil || grant.LapseReason != "tools_changed" {
		t.Fatalf("the grant after the swap: %+v, %v; want lapsed with tools_changed", grant, err)
	}
}

func TestAnAgentThatCallsAnotherAgentCannotHaveAGrant(t *testing.T) {
	h := newWebhookHarness(t)
	agent := h.seedGrantAgent(t)
	h.allowGrants(t)
	attachNestedAgent := func() {
		var nested, version string
		if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(`
INSERT INTO %s.elitea_tools (name, type, owner_id, author_id, settings, created_at)
VALUES ('child', 'application', $1, $2, '{}'::jsonb, now() AT TIME ZONE 'UTC') RETURNING id::text`, homeSchema),
			homeProjectID, ownerUserID).Scan(&nested); err != nil {
			t.Fatal(err)
		}
		if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
			`SELECT entity_version_id::text FROM %s.entity_tool_mapping WHERE tool_id = $1::uuid`, homeSchema), agent.toolID).Scan(&version); err != nil {
			t.Fatal(err)
		}
		if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(`
INSERT INTO %s.entity_tool_mapping (tool_id, entity_id, entity_version_id, entity_type, selected_tools, created_at)
VALUES ($1::uuid, $2, $3::uuid, 'agent', NULL, now() AT TIME ZONE 'UTC')`, homeSchema), nested, agent.application, version); err != nil {
			t.Fatal(err)
		}
	}
	// A grant that is already active ends when the agent gains a nested agent.
	other := h.seedGrantAgent(t)
	secret := h.makeGrant(t, other.hook.id, goodGrantBody)
	var otherVersion string
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT entity_version_id::text FROM %s.entity_tool_mapping WHERE tool_id = $1::uuid`, homeSchema), other.toolID).Scan(&otherVersion); err != nil {
		t.Fatal(err)
	}
	var nested string
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(`
INSERT INTO %s.elitea_tools (name, type, owner_id, author_id, settings, created_at)
VALUES ('child', 'application', $1, $2, '{}'::jsonb, now() AT TIME ZONE 'UTC') RETURNING id::text`, homeSchema),
		homeProjectID, ownerUserID).Scan(&nested); err != nil {
		t.Fatal(err)
	}
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(`
INSERT INTO %s.entity_tool_mapping (tool_id, entity_id, entity_version_id, entity_type, selected_tools, created_at)
VALUES ($1::uuid, $2, $3::uuid, 'agent', NULL, now() AT TIME ZONE 'UTC')`, homeSchema), nested, other.application, otherVersion); err != nil {
		t.Fatal(err)
	}
	if status := h.sendSigned(t, other.hook.id, secret, `{"input":"a nested agent now"}`); status != http.StatusAccepted || h.lastStartGrant(t) {
		t.Fatalf("a run of an agent that gained a nested agent: status = %d, grant = %v", status, h.lastStartGrant(t))
	}
	// A new grant is refused with its own reason.
	attachNestedAgent()
	response := h.do(t, http.MethodPost, grantPath(agent.hook.id), goodGrantBody, nil)
	if response.Code != http.StatusUnprocessableEntity || decode(t, response)["reason"] != "nested_agent" {
		t.Fatalf("a grant for an agent with a nested agent: %d %s", response.Code, response.Body.String())
	}
}

func TestADeliveryThatDoesNotStartTheRunGivesBackItsPlaceInTheHour(t *testing.T) {
	h := newWebhookHarness(t)
	agent := h.seedGrantAgent(t)
	h.allowGrants(t)
	secret := h.makeGrant(t, agent.hook.id, `{"tools":[{"toolkit_name":"github","tool_name":"create_issue","targets":["acme/service"]}],`+
		`"confirm_private_data_can_leave":true,"max_runs_per_hour":1}`)
	runs := func() int {
		return h.count(t, fmt.Sprintf(`SELECT COALESCE(sum(runs), 0) FROM %s.inbound_webhook_grant_usage WHERE period = 'hour'`, homeSchema))
	}
	// The start fails: the sender tries again, and the retry is not counted twice.
	h.start.err = fmt.Errorf("the runtime is down")
	if status := h.sendSigned(t, agent.hook.id, secret, `{"input":"first try"}`); status == http.StatusAccepted {
		t.Fatal("a failed start was accepted")
	}
	if got := runs(); got != 0 {
		t.Fatalf("a delivery whose start failed holds %d places", got)
	}
	h.start.err = nil
	if status := h.sendSigned(t, agent.hook.id, secret, `{"input":"second try"}`); status != http.StatusAccepted || !h.lastStartGrant(t) {
		t.Fatalf("the retry: status = %d, grant = %v", status, h.lastStartGrant(t))
	}
	if got := runs(); got != 1 {
		t.Fatalf("places taken after the retry = %d, want 1", got)
	}
}

// A grant that ended between the check of the delivery and the write of the
// chain is refused by the start. The run starts again as a run that asks, and
// the place it took is given back.
func TestAGrantThatEndedBeforeTheStartLeavesARunThatAsks(t *testing.T) {
	h := newWebhookHarness(t)
	agent := h.seedGrantAgent(t)
	h.allowGrants(t)
	secret := h.makeGrant(t, agent.hook.id, goodGrantBody)
	h.start.errFirst = unattended.Refused("webhook_grant", "", unattended.RefusedWebhookGrantGone)
	if status := h.sendSigned(t, agent.hook.id, secret, `{"input":"a withdrawal in between"}`); status != http.StatusAccepted {
		t.Fatalf("status = %d, want the run to start and ask", status)
	}
	if h.lastStartGrant(t) {
		t.Fatal("the run that started again still carried the grant")
	}
	if h.count(t, fmt.Sprintf(`SELECT COALESCE(sum(runs), 0) FROM %s.inbound_webhook_grant_usage WHERE period = 'hour'`, homeSchema)) != 0 {
		t.Fatal("a run without the grant holds a place of the hour")
	}
	// The grant row is the writer's to end; the refusal did not lapse it a second time.
	if _, err := h.grantStore().Active(context.Background(), grantProject, uuid.MustParse(agent.hook.id)); err != nil {
		t.Fatalf("the grant after a refusal that only says it is gone: %v", err)
	}
}

func TestARenewalNeedsNoBodyAndANoticeFollowsAnAdministratorsWithdrawal(t *testing.T) {
	h := newWebhookHarness(t)
	agent := h.seedGrantAgent(t)
	h.allowGrants(t)
	h.makeGrant(t, agent.hook.id, goodGrantBody)
	renew := h.do(t, http.MethodPost, grantPath(agent.hook.id)+":renew", "", nil)
	if renew.Code != http.StatusOK {
		t.Fatalf("a renewal with no body: %d %s", renew.Code, renew.Body.String())
	}
	manager := newManagerHarness(t, h)
	// The owner of the harness is also the caller of the manager harness, so the
	// withdrawal is by the owner and no notice follows. A different owner is
	// seeded for the case that matters.
	other := h.seedGrantAgentFor(t, subjectUserID)
	if _, err := h.grantStore().Create(context.Background(), grantDraftFor(other, uuid.MustParse(other.hook.id), subjectUserID)); err != nil {
		t.Fatal(err)
	}
	if response := manager.do(t, http.MethodDelete, grantPath(other.hook.id), "", nil); response.Code != http.StatusOK {
		t.Fatalf("withdraw: %d %s", response.Code, response.Body.String())
	}
	if h.count(t, `SELECT count(*) FROM centry.notifications WHERE event_type = 'inbound_webhook_grant_ended' AND meta->>'webhook_id' = $1`, other.hook.id) != 1 {
		t.Fatal("the owner was not told that an administrator withdrew the grant")
	}
	if h.count(t, `SELECT count(*) FROM centry.notifications WHERE event_type = 'inbound_webhook_grant_ended' AND meta ? 'ended_by' AND meta->>'ended_by' <> ''`) != 1 {
		t.Fatal("the notice does not say who ended the grant")
	}
}

func TestTheSwitchOfAProjectIsWrittenToTheAuditLog(t *testing.T) {
	h := newWebhookHarness(t)
	h.setWebhookGrantsPlatform(t, "allowed")
	manager := newManagerHarness(t, h)
	path := fmt.Sprintf("/api/v2/projects/%s/webhook_grant_settings", homeProject)
	if response := manager.do(t, http.MethodPut, path, `{"project_enabled":true}`, nil); response.Code != http.StatusOK {
		t.Fatalf("switch on: %d %s", response.Code, response.Body.String())
	}
	found := 0
	for _, event := range h.recorder.all() {
		if event.Action == "inbound_webhook.grant_switch_changed" {
			found++
		}
	}
	if found != 1 {
		t.Fatalf("switch audit rows = %d, want 1", found)
	}
}

// The scheduled sweep deletes the keys that are past their retention, and the
// delivery itself does not.
func TestTheSweepDeletesExpiredDeliveryKeysInBatches(t *testing.T) {
	h := newWebhookHarness(t)
	agent := h.seedGrantAgent(t)
	insert := func(key, retain, received string) {
		if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(`
INSERT INTO %s.pipeline_trigger_deliveries (token_id, delivery_key, received_at, retain_until)
VALUES ($1, $2, now() - $3::interval, CASE WHEN $4 = '' THEN NULL ELSE $4::timestamptz END)`, homeSchema),
			agent.hook.id, key, received, retain); err != nil {
			t.Fatal(err)
		}
	}
	insert("old-default", "", "100 hours")             // the 72-hour rule: past
	insert("new-default", "", "1 hour")                // the 72-hour rule: not yet
	insert("kept", "infinity", "1000 hours")           // kept for the life of the secret
	insert("ended", "2020-01-01T00:00:00Z", "5 hours") // an end of its own: past
	if status := h.sendSigned(t, agent.hook.id, agent.hook.secret, `{"input":"a delivery"}`); status != http.StatusAccepted {
		t.Fatalf("a delivery: %d", status)
	}
	if got := h.count(t, fmt.Sprintf(`SELECT count(*) FROM %s.pipeline_trigger_deliveries WHERE delivery_key IN ('old-default','ended')`, homeSchema)); got != 2 {
		t.Fatalf("a delivery pruned %d keys; only the sweep deletes", 2-got)
	}
	deleted, err := h.handler.SweepDeliveryKeys(context.Background())
	if err != nil || deleted < 2 {
		t.Fatalf("sweep = %d, %v; want at least the two expired keys", deleted, err)
	}
	if got := h.count(t, fmt.Sprintf(`SELECT count(*) FROM %s.pipeline_trigger_deliveries WHERE delivery_key IN ('new-default','kept')`, homeSchema)); got != 2 {
		t.Fatalf("the sweep deleted a key that was still held: %d of 2 left", got)
	}
	if got := h.count(t, fmt.Sprintf(`SELECT count(*) FROM %s.pipeline_trigger_deliveries WHERE delivery_key IN ('old-default','ended')`, homeSchema)); got != 0 {
		t.Fatalf("%d expired keys are left", got)
	}
}

// Credential governance (ADR-0069 decision 14, rule 11): a grant lives inside the
// mandate of the webhook, never outlasts it, and ends with it.
func TestAGrantUnderCredentialGovernanceLivesInsideTheMandate(t *testing.T) {
	g := newGovernedHarness(t)
	agent := g.seedGrantAgent(t)
	g.allowGrants(t)
	// No mandate on the webhook: no grant.
	response := g.do(t, http.MethodPost, grantPath(agent.hook.id), goodGrantBody, nil)
	if response.Code != http.StatusUnprocessableEntity || decode(t, response)["reason"] != "mandate_required" {
		t.Fatalf("a grant for a webhook with no mandate: %d %s", response.Code, response.Body.String())
	}
	g.mandates.PutBinding("binding-1", grantProject, agent.hook.version)
	g.mandates.PutMandate("hook-mandate", grantProject, mandate.KindDelegatedBackground, "binding-1", subjectUserID)
	if _, err := g.pool.Exec(context.Background(), fmt.Sprintf(
		`UPDATE %s.inbound_webhooks SET mandate_id = 'hook-mandate' WHERE id = $1::uuid`, homeSchema), agent.hook.id); err != nil {
		t.Fatal(err)
	}
	response = g.do(t, http.MethodPost, grantPath(agent.hook.id), goodGrantBody, nil)
	if response.Code != http.StatusCreated {
		t.Fatalf("a grant inside an active mandate: %d %s", response.Code, response.Body.String())
	}
	grant, err := g.grantStore().Active(context.Background(), grantProject, uuid.MustParse(agent.hook.id))
	if err != nil {
		t.Fatal(err)
	}
	// The default period is 30 days; the mandate lasts an hour.
	if grant.ExpiresAt.After(time.Now().Add(61 * time.Minute)) {
		t.Fatalf("the grant ends at %s, later than its mandate", grant.ExpiresAt)
	}
	// The mandate is revoked: the sweep ends the grant, with its own reason.
	g.mandates.Update("hook-mandate", func(m *mandate.Mandate) { m.State = mandate.StateRevoked })
	if _, err := g.handler.SweepWebhookGrants(context.Background()); err != nil {
		t.Fatal(err)
	}
	last, err := g.grantStore().Latest(context.Background(), grantProject, uuid.MustParse(agent.hook.id))
	if err != nil || last.LapseReason != "mandate_ended" {
		t.Fatalf("the grant after the mandate ended: %+v, %v", last, err)
	}
}
