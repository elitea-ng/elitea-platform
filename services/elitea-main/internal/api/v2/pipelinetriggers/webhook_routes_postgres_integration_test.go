package pipelinetriggers_test

// The webhook routes (ADR-0069, issue 4552), against a real PostgreSQL.
// Requires ELITEA_TEST_DATABASE_URL.
//
// What these tests turn on:
//
//   - a version holds two webhooks with different names, and a third with the
//     same name is refused;
//   - the secret is shown on create and never again;
//   - the old create route answers a typed 409, still rotates a live old
//     trigger, and a revoke through it never touches a webhook;
//   - delete is a revoke: the row stays and the address answers like an
//     unknown one;
//   - only the owner changes a webhook, and a webhook of another project is
//     not found;
//   - Move to version keeps the address and the secret, goes back to
//     pause-and-ask when the tool set differs, and checks the connections;
//   - the connections are checked at create and a refusal writes nothing.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
)

// mountWebhookRoutes mounts the webhook routes as router.go does, without the
// project gates (internal/api pins those).
func mountWebhookRoutes(router *chi.Mux, handler *pipelinetriggers.Handler) {
	router.Get("/api/v2/projects/{projectID}/inbound_webhooks", handler.ListProjectWebhooks)
	router.Get("/api/v2/projects/{projectID}/application_versions/{versionID}/inbound_webhooks", handler.ListVersionWebhooks)
	router.Post("/api/v2/projects/{projectID}/application_versions/{versionID}/inbound_webhooks", handler.CreateWebhook)
	router.Get("/api/v2/projects/{projectID}/inbound_webhooks/{webhookID}", handler.GetWebhook)
	router.Patch("/api/v2/projects/{projectID}/inbound_webhooks/{webhookID}", handler.PatchWebhook)
	router.Delete("/api/v2/projects/{projectID}/inbound_webhooks/{webhookID}", handler.RevokeWebhook)
	router.Post("/api/v2/projects/{projectID}/inbound_webhooks/{id}:pause", handler.PauseWebhook)
	router.Post("/api/v2/projects/{projectID}/inbound_webhooks/{id}:resume", handler.ResumeWebhook)
	router.Post("/api/v2/projects/{projectID}/inbound_webhooks/{id}:move_to_version", handler.MoveWebhookToVersion)
	router.Post("/api/v2/projects/{projectID}/inbound_webhooks/{id}:rotate", handler.RotateWebhook)
	router.Post("/api/v2/projects/{projectID}/inbound_webhooks/{id}:regenerate", handler.RegenerateWebhook)
	router.Get("/api/v2/projects/{projectID}/inbound_webhooks/{webhookID}/deliveries", handler.ListWebhookDeliveries)
	router.Post("/api/v2/projects/{projectID}/inbound_webhooks/{id}:run_with_sample", handler.RunWebhookWithSample)
	router.Post("/api/v2/projects/{projectID}/inbound_webhooks/{id}:change_owner", handler.ChangeWebhookOwner)
	router.Post("/api/v2/projects/{projectID}/inbound_webhooks/{id}:accept_owner", handler.AcceptWebhookOwner)
	router.Post("/api/v2/projects/{projectID}/inbound_webhooks/{id}:decline_owner", handler.DeclineWebhookOwner)
	router.Post("/api/v2/projects/{projectID}/inbound_webhooks/{id}:cancel_owner_change", handler.CancelWebhookOwnerChange)
	router.Get("/api/v2/projects/{projectID}/inbound_webhooks/{webhookID}/owner_change", handler.GetWebhookOwnerChange)
	router.Post("/api/v2/projects/{projectID}/inbound_webhooks/{webhookID}/grant", handler.CreateWebhookGrant)
	router.Get("/api/v2/projects/{projectID}/inbound_webhooks/{webhookID}/grant", handler.GetWebhookGrant)
	router.Post("/api/v2/projects/{projectID}/inbound_webhooks/{webhookID}/grant:renew", handler.RenewWebhookGrant)
	router.Delete("/api/v2/projects/{projectID}/inbound_webhooks/{webhookID}/grant", handler.WithdrawWebhookGrant)
	router.Post("/api/v2/projects/{projectID}/webhook_grants:withdraw_all", handler.WithdrawAllWebhookGrants)
	router.Get("/api/v2/projects/{projectID}/inbound_webhooks/{webhookID}/grant_candidates", handler.GetWebhookGrantCandidates)
	router.Get("/api/v2/projects/{projectID}/webhook_waiting_runs", handler.ListWebhookWaitingRuns)
	router.Get("/api/v2/projects/{projectID}/pipeline_inbound_triggers", handler.ListLegacyTriggers)
	router.Get("/api/v2/projects/{projectID}/webhook_grant_settings", handler.GetWebhookGrantSettings)
	router.Put("/api/v2/projects/{projectID}/webhook_grant_settings", handler.PutWebhookGrantSettings)
}

func versionHooksPath(versionID objectids.ApplicationVersionID) string {
	return fmt.Sprintf("/api/v2/projects/%s/application_versions/%s/inbound_webhooks", homeProject, versionID)
}

func hookPath(id string) string {
	return fmt.Sprintf("/api/v2/projects/%s/inbound_webhooks/%s", homeProject, id)
}

// fakeConnections answers the connection check.
type fakeConnections struct {
	problems []pipelinetriggers.ConnectionProblem
	calls    []objectids.ApplicationVersionID
}

func (f *fakeConnections) CheckWebhookConnections(
	_ context.Context, _ objectids.ProjectID, versionID objectids.ApplicationVersionID, _ objectids.UserID,
) ([]pipelinetriggers.ConnectionProblem, error) {
	f.calls = append(f.calls, versionID)
	return f.problems, nil
}

// createHook makes a webhook through the route and returns the answer.
func (h *harness) createHook(t *testing.T, versionID objectids.ApplicationVersionID, body string) map[string]any {
	t.Helper()
	response := h.do(t, http.MethodPost, versionHooksPath(versionID), body, nil)
	if response.Code != http.StatusCreated {
		t.Fatalf("create webhook: status = %d, body = %s", response.Code, response.Body.String())
	}
	return decode(t, response)
}

func (h *harness) callHook(t *testing.T, id, secret string) int {
	t.Helper()
	return h.do(t, http.MethodPost, hookTarget(id), `{"input":"go"}`,
		map[string]string{"Authorization": "Bearer " + secret}).Code
}

// seedSecondVersion adds another version to the application of a version.
func (h *harness) seedSecondVersion(t *testing.T, versionID objectids.ApplicationVersionID) objectids.ApplicationVersionID {
	t.Helper()
	h.versions++
	var second objectids.ApplicationVersionID
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(`
INSERT INTO %[1]s.application_versions (application_id, name, status, author_id, agent_type, llm_settings, created_at)
SELECT application_id, 'second-' || $2::int::text, 'published', author_id, agent_type, '{}'::jsonb, now() AT TIME ZONE 'UTC'
  FROM %[1]s.application_versions WHERE id = $1
RETURNING id`, homeSchema), versionID, h.versions).Scan(&second); err != nil {
		t.Fatalf("seed a second version: %v", err)
	}
	return second
}

// seedTool maps a tool to a version, with the tools selected from it.
func (h *harness) seedTool(t *testing.T, versionID objectids.ApplicationVersionID, selected string) {
	t.Helper()
	var tool objectids.ToolkitID
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
		`INSERT INTO %s.elitea_tools (name, type, owner_id, author_id, created_at) VALUES ('files', 'artifact', $1, '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC') RETURNING id`, homeSchema), homeProjectID,
	).Scan(&tool); err != nil {
		t.Fatalf("seed a tool: %v", err)
	}
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
		`INSERT INTO %[1]s.entity_tool_mapping (entity_id, entity_version_id, entity_type, tool_id, selected_tools, created_at)
		 SELECT application_id, id, 'agents', $2, $3::jsonb, now() AT TIME ZONE 'UTC' FROM %[1]s.application_versions WHERE id = $1`,
		homeSchema), versionID, tool, selected); err != nil {
		t.Fatalf("map a tool: %v", err)
	}
}

func TestAVersionHoldsTwoWebhooksAndTheSecretIsShownOnce(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipeline(t, h.pool, homeSchema, "Reports", ownerUserID)

	first := h.createHook(t, version, `{"name":"Alerts","description":"from the monitor"}`)
	second := h.createHook(t, version, `{"name":"Deploys"}`)

	id, _ := first["id"].(string)
	secret, _ := first["secret"].(string)
	if id == "" || secret == "" || first["address"] != "/api/v2/hooks/"+id {
		t.Fatalf("a new webhook is addressed by its GUID and shows its secret once: %v", first)
	}
	if first["owner_id"] != ownerUserID.String() || first["state"] != "active" || first["target_kind"] != "pipeline" {
		t.Fatalf("owner, state and kind: %v", first)
	}
	if second["id"] == first["id"] {
		t.Fatal("two webhooks share an id")
	}

	// The secret is in no read.
	for _, path := range []string{hookPath(id), versionHooksPath(version)} {
		if body := h.do(t, http.MethodGet, path, "", nil).Body.String(); strings.Contains(body, secret) {
			t.Fatalf("GET %s carries the secret", path)
		}
	}
	listed := decode(t, h.do(t, http.MethodGet, versionHooksPath(version), "", nil))["items"].([]any)
	if len(listed) != 2 {
		t.Fatalf("list of the version = %d items, want 2", len(listed))
	}
	inProject := decode(t, h.do(t, http.MethodGet, "/api/v2/projects/"+homeProject+"/inbound_webhooks", "", nil))["items"].([]any)
	if len(inProject) != 2 {
		t.Fatalf("list of the project = %d items, want the caller's 2", len(inProject))
	}

	// The same name, in any case, on the same version is refused and writes nothing.
	vault := h.vault.size()
	response := h.do(t, http.MethodPost, versionHooksPath(version), `{"name":"alerts"}`, nil)
	if response.Code != http.StatusConflict || decode(t, response)["code"] != "webhook_name_taken" {
		t.Fatalf("same name: status = %d, body = %s", response.Code, response.Body.String())
	}
	if h.vault.size() != vault {
		t.Fatal("a refused create left a secret in the vault")
	}
	// The new webhook runs a version, with the secret it was shown.
	if code := h.callHook(t, id, secret); code != http.StatusAccepted {
		t.Fatalf("a call with the shown secret = %d, want 202", code)
	}
}

func TestACreateWithNoNameOrAnUnknownVersionIsRefused(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipeline(t, h.pool, homeSchema, "Reports", ownerUserID)
	for name, body := range map[string]string{
		"no name":          `{}`,
		"blank name":       `{"name":"   "}`,
		"long name":        `{"name":"` + strings.Repeat("n", 129) + `"}`,
		"wrong kind":       `{"name":"x","target_kind":"agent"}`,
		"unknown type":     `{"name":"x","type":"bitbucket"}`,
		"events on custom": `{"name":"x","events":["push"]}`,
	} {
		if code := h.do(t, http.MethodPost, versionHooksPath(version), body, nil).Code; code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", name, code)
		}
	}
	if code := h.do(t, http.MethodPost, versionHooksPath(objectids.ApplicationVersionIDFromTestNumber(999)), `{"name":"x"}`, nil).Code; code != http.StatusNotFound {
		t.Errorf("unknown version: status = %d, want 404", code)
	}
}

func TestTheOldCreateRouteAnswersATypedConflictAndStillRotatesALiveTrigger(t *testing.T) {
	h := newWebhookHarness(t)
	// Seed an old trigger the way every older test does, then close the route.
	version, tokenID, oldSecret := h.mintTrigger(t, homeProject, homeSchema, "Old", ownerUserID)
	pipelinetriggers.SetLegacyCreateForTest(t, false)

	// A version with no old trigger: a new old-style trigger is refused.
	fresh := seedPipeline(t, h.pool, homeSchema, "Fresh", ownerUserID)
	target := fmt.Sprintf("/api/v2/pipeline_triggers/prompt_lib/%s/%s", homeProject, fresh)
	response := h.do(t, http.MethodPost, target, "", nil)
	body := decode(t, response)
	if response.Code != http.StatusConflict || body["code"] != "webhook_legacy_create_refused" ||
		body["webhooks_url"] != versionHooksPath(fresh) {
		t.Fatalf("old create on a fresh version: status = %d, body = %s", response.Code, response.Body.String())
	}
	if n := h.count(t, fmt.Sprintf(`SELECT count(*) FROM %s.pipeline_triggers WHERE version_id = $1`, homeSchema), fresh); n != 0 {
		t.Fatalf("the refused create wrote %d old trigger rows", n)
	}

	// A live old trigger is rotated: the old address stays, the secret changes.
	rotated := h.do(t, http.MethodPost, fmt.Sprintf("/api/v2/pipeline_triggers/prompt_lib/%s/%s", homeProject, version), "", nil)
	if rotated.Code != http.StatusOK {
		t.Fatalf("rotation of a live old trigger = %d, body = %s", rotated.Code, rotated.Body.String())
	}
	answer := decode(t, rotated)
	newSecret, _ := answer["secret"].(string)
	newToken, _ := answer["token_id"].(string)
	if newSecret == "" || newSecret == oldSecret || newToken == "" {
		t.Fatalf("the rotation did not make a new secret: %v", answer)
	}
	_ = tokenID
	if code := h.do(t, http.MethodPost, inboundTarget(homeProject, newToken), `{"input":"x"}`,
		map[string]string{"Authorization": "Bearer " + newSecret}).Code; code != http.StatusAccepted {
		t.Fatalf("the trigger address with the new secret = %d, want 202", code)
	}

	// Once it is revoked, a create is a NEW trigger again and is refused.
	h.do(t, http.MethodDelete, fmt.Sprintf("/api/v2/pipeline_triggers/prompt_lib/%s/%s", homeProject, version), "", nil)
	again := h.do(t, http.MethodPost, fmt.Sprintf("/api/v2/pipeline_triggers/prompt_lib/%s/%s", homeProject, version), "", nil)
	if again.Code != http.StatusConflict {
		t.Fatalf("create over a revoked old trigger = %d, want 409", again.Code)
	}
}

func TestARevokeThroughTheOldRouteStopsTheOldAddressAndLeavesWebhooksAlone(t *testing.T) {
	h := newWebhookHarness(t)
	oldVersion, tokenID, oldSecret := h.mintTrigger(t, homeProject, homeSchema, "Both", ownerUserID)
	version := oldVersion
	created := h.createHook(t, version, `{"name":"New"}`)
	id, secret := created["id"].(string), created["secret"].(string)

	if code := h.do(t, http.MethodDelete,
		fmt.Sprintf("/api/v2/pipeline_triggers/prompt_lib/%s/%s", homeProject, version), "", nil).Code; code != http.StatusOK {
		t.Fatalf("old revoke = %d", code)
	}
	if code := h.do(t, http.MethodPost, inboundTarget(homeProject, tokenID), `{"input":"x"}`,
		map[string]string{"Authorization": "Bearer " + oldSecret}).Code; code != http.StatusUnauthorized {
		t.Fatalf("the old address after the old revoke = %d, want 401", code)
	}
	if state := h.webhookState(t, id); state != "active" {
		t.Fatalf("the webhook is %s after the old revoke, want active", state)
	}
	if code := h.callHook(t, id, secret); code != http.StatusAccepted {
		t.Fatalf("the webhook after the old revoke = %d, want 202", code)
	}
}

func TestDeleteIsARevokeTheRowStaysAndTheAddressAnswersLikeAnUnknownOne(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipeline(t, h.pool, homeSchema, "Reports", ownerUserID)
	created := h.createHook(t, version, `{"name":"Alerts"}`)
	id, secret := created["id"].(string), created["secret"].(string)

	response := h.do(t, http.MethodDelete, hookPath(id), "", nil)
	if response.Code != http.StatusOK || decode(t, response)["state"] != "revoked" {
		t.Fatalf("delete: status = %d, body = %s", response.Code, response.Body.String())
	}
	if h.count(t, fmt.Sprintf(`SELECT count(*) FROM %s.inbound_webhooks WHERE id = $1::uuid AND revoked_at IS NOT NULL`, homeSchema), id) != 1 {
		t.Fatal("the row of a revoked webhook is gone")
	}
	if h.vault.size() != 0 {
		t.Fatalf("a revoked webhook leaves %d vault entries", h.vault.size())
	}

	// The address of a revoked webhook answers exactly as an unknown one does.
	revoked := h.do(t, http.MethodPost, hookTarget(id), `{"input":"go"}`, map[string]string{"Authorization": "Bearer " + secret})
	unknown := h.do(t, http.MethodPost, hookTarget("6ba7b810-9dad-41d1-80b4-00c04fd430c8"), `{"input":"go"}`,
		map[string]string{"Authorization": "Bearer " + secret})
	if revoked.Code != http.StatusUnauthorized || revoked.Code != unknown.Code || revoked.Body.String() != unknown.Body.String() {
		t.Fatalf("revoked = %d %s, unknown = %d %s", revoked.Code, revoked.Body.String(), unknown.Code, unknown.Body.String())
	}
	// A second delete is the same answer, and the name is free again.
	if code := h.do(t, http.MethodDelete, hookPath(id), "", nil).Code; code != http.StatusOK {
		t.Fatalf("second delete = %d, want 200", code)
	}
	h.createHook(t, version, `{"name":"Alerts"}`)
	// A revoked webhook cannot be changed.
	if code := h.do(t, http.MethodPatch, hookPath(id), `{"name":"Again"}`, nil).Code; code != http.StatusConflict {
		t.Fatalf("change of a revoked webhook = %d, want 409", code)
	}
}

func TestPauseStopsTheAddressAndResumeStartsIt(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipeline(t, h.pool, homeSchema, "Reports", ownerUserID)
	created := h.createHook(t, version, `{"name":"Alerts"}`)
	id, secret := created["id"].(string), created["secret"].(string)

	if code := h.do(t, http.MethodPost, hookPath(id)+":pause", "", nil).Code; code != http.StatusOK {
		t.Fatalf("pause = %d", code)
	}
	if code := h.callHook(t, id, secret); code != http.StatusUnauthorized {
		t.Fatalf("a call to a paused webhook = %d, want 401", code)
	}
	if code := h.do(t, http.MethodPost, hookPath(id)+":pause", "", nil).Code; code != http.StatusOK {
		t.Fatalf("pause of a paused webhook = %d, want 200", code)
	}
	if code := h.do(t, http.MethodPost, hookPath(id)+":resume", "", nil).Code; code != http.StatusOK {
		t.Fatalf("resume = %d", code)
	}
	if code := h.callHook(t, id, secret); code != http.StatusAccepted {
		t.Fatalf("a call to a resumed webhook = %d, want 202", code)
	}
}

func TestOnlyTheOwnerChangesAWebhookAndAnotherProjectSeesNothing(t *testing.T) {
	h := newWebhookHarness(t)
	theirs := h.seedWebhook(t, webhookSeed{name: "Theirs", owner: plainMember})
	for method, target := range map[string]string{
		http.MethodPatch:  hookPath(theirs.id),
		http.MethodDelete: hookPath(theirs.id),
	} {
		response := h.do(t, method, target, `{"name":"mine"}`, nil)
		if response.Code != http.StatusForbidden || decode(t, response)["code"] != "webhook_not_owner" {
			t.Errorf("%s by a member who is not the owner: %d %s", method, response.Code, response.Body.String())
		}
	}
	for _, action := range []string{":pause", ":resume", ":rotate", ":regenerate", ":move_to_version"} {
		if code := h.do(t, http.MethodPost, hookPath(theirs.id)+action, `{"version_id":"00000000-0000-4000-8000-000000000001"}`, nil).Code; code != http.StatusForbidden {
			t.Errorf("%s by a member who is not the owner = %d, want 403", action, code)
		}
	}
	if state := h.webhookState(t, theirs.id); state != "active" {
		t.Fatalf("a refused change moved the webhook to %s", state)
	}
	// Not in the caller's own list of the project.
	items := decode(t, h.do(t, http.MethodGet, "/api/v2/projects/"+homeProject+"/inbound_webhooks", "", nil))["items"].([]any)
	if len(items) != 0 {
		t.Fatalf("the project list shows %d webhooks of other owners", len(items))
	}
	// Nor in the version list, and not readable by id.
	versionItems := decode(t, h.do(t, http.MethodGet, versionHooksPath(theirs.version), "", nil))["items"].([]any)
	if len(versionItems) != 0 {
		t.Fatalf("the version list shows %d webhooks of other owners", len(versionItems))
	}
	// A version that is not in this project is not found, not an empty list.
	if code := h.do(t, http.MethodGet, versionHooksPath(objectids.ApplicationVersionIDFromTestNumber(987654)), "", nil).Code; code != http.StatusNotFound {
		t.Errorf("the list of an unknown version = %d, want 404", code)
	}
	// The same id named under another project, and a malformed id: not found.
	for _, target := range []string{
		hookPath(theirs.id),
		fmt.Sprintf("/api/v2/projects/2/inbound_webhooks/%s", theirs.id),
		hookPath("not-a-uuid"),
		hookPath("6ba7b810-9dad-41d1-80b4-00c04fd430c8"),
	} {
		if code := h.do(t, http.MethodGet, target, "", nil).Code; code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", target, code)
		}
	}
}

func TestAChangeKeepsTheAddressAndRefusesWhatCannotChange(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipeline(t, h.pool, homeSchema, "Reports", ownerUserID)
	first := h.createHook(t, version, `{"name":"Alerts"}`)
	h.createHook(t, version, `{"name":"Deploys"}`)
	id := first["id"].(string)

	response := h.do(t, http.MethodPatch, hookPath(id),
		`{"name":"Nightly","description":"every night","allow_variable_overrides":true,"on_approval_required":"skip"}`, nil)
	body := decode(t, response)
	if response.Code != http.StatusOK || body["name"] != "Nightly" || body["description"] != "every night" ||
		body["allow_variable_overrides"] != true || body["on_approval_required"] != "skip" || body["address"] != first["address"] {
		t.Fatalf("change: status = %d, body = %s", response.Code, response.Body.String())
	}
	for name, patch := range map[string]string{
		"a name that is taken":    `{"name":"deploys"}`,
		"events on a custom hook": `{"events":["push"]}`,
		"an empty name":           `{"name":""}`,
		"a wrong approval":        `{"on_approval_required":"ignore"}`,
	} {
		code := h.do(t, http.MethodPatch, hookPath(id), patch, nil).Code
		want := http.StatusBadRequest
		if name == "a name that is taken" {
			want = http.StatusConflict
		}
		if code != want {
			t.Errorf("%s: status = %d, want %d", name, code, want)
		}
	}
	// The version cannot change through a change.
	other := h.seedSecondVersion(t, version)
	h.do(t, http.MethodPatch, hookPath(id), fmt.Sprintf(`{"version_id":"%s"}`, other), nil)
	if got := decode(t, h.do(t, http.MethodGet, hookPath(id), "", nil))["version_id"]; got != version.String() {
		t.Fatalf("a change moved the version to %v", got)
	}
}

func TestMoveToVersionKeepsAddressAndSecretAndAsksAgainWhenTheToolsDiffer(t *testing.T) {
	h := newWebhookHarness(t)
	connections := &fakeConnections{}
	h.handler.UseConnectionChecker(connections)
	version := seedPipeline(t, h.pool, homeSchema, "Reports", ownerUserID)
	same := h.seedSecondVersion(t, version)
	different := h.seedSecondVersion(t, version)
	h.seedTool(t, different, `["read"]`)
	created := h.createHook(t, version, `{"name":"Alerts","on_approval_required":"fail"}`)
	id, secret := created["id"].(string), created["secret"].(string)

	// Same tool set (none and none): the setting stays.
	moved := decode(t, h.do(t, http.MethodPost, hookPath(id)+":move_to_version", fmt.Sprintf(`{"version_id":"%s"}`, same), nil))
	if moved["version_id"] != same.String() || moved["address"] != created["address"] || moved["on_approval_required"] != "fail" {
		t.Fatalf("move to a version with the same tools: %v", moved)
	}
	if code := h.callHook(t, id, secret); code != http.StatusAccepted {
		t.Fatalf("the shown secret after a move = %d, want 202", code)
	}
	// A different tool set: the setting goes back to pause-and-ask.
	moved = decode(t, h.do(t, http.MethodPost, hookPath(id)+":move_to_version", fmt.Sprintf(`{"version_id":"%s"}`, different), nil))
	if moved["version_id"] != different.String() || moved["on_approval_required"] != "notify_and_wait" {
		t.Fatalf("move to a version with other tools: %v", moved)
	}
	if len(connections.calls) != 3 || connections.calls[1] != same || connections.calls[2] != different {
		t.Fatalf("the connections were checked for %v, want the create and both moves", connections.calls)
	}
}

func TestMoveToVersionRefusesAnotherAgentAnotherKindAndBadConnections(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipeline(t, h.pool, homeSchema, "Reports", ownerUserID)
	created := h.createHook(t, version, `{"name":"Alerts"}`)
	id := created["id"].(string)
	foreign := seedPipeline(t, h.pool, homeSchema, "Other", ownerUserID)
	if response := h.do(t, http.MethodPost, hookPath(id)+":move_to_version", fmt.Sprintf(`{"version_id":"%s"}`, foreign), nil); response.Code != http.StatusUnprocessableEntity ||
		decode(t, response)["code"] != "webhook_version_other_application" {
		t.Fatalf("move to another agent: %d %s", response.Code, response.Body.String())
	}
	if code := h.do(t, http.MethodPost, hookPath(id)+":move_to_version", `{"version_id":"00000000-0000-4000-8000-000000999999"}`, nil).Code; code != http.StatusNotFound {
		t.Fatalf("move to an unknown version = %d, want 404", code)
	}
	if code := h.do(t, http.MethodPost, hookPath(id)+":move_to_version", `{}`, nil).Code; code != http.StatusBadRequest {
		t.Fatalf("move with no version = %d, want 400", code)
	}

	// A version the connections refuse is not moved to.
	target := h.seedSecondVersion(t, version)
	h.handler.UseConnectionChecker(&fakeConnections{problems: []pipelinetriggers.ConnectionProblem{
		{ToolID: objectids.ToolkitIDFromTestNumber(7), ToolkitType: "github", Reason: pipelinetriggers.ConnectionNotResolved, Message: "This credential could not be resolved."},
	}})
	response := h.do(t, http.MethodPost, hookPath(id)+":move_to_version", fmt.Sprintf(`{"version_id":"%s"}`, target), nil)
	if response.Code != http.StatusUnprocessableEntity || decode(t, response)["code"] != "webhook_connections_refused" {
		t.Fatalf("move with bad connections: %d %s", response.Code, response.Body.String())
	}
	if got := decode(t, h.do(t, http.MethodGet, hookPath(id), "", nil))["version_id"]; got != version.String() {
		t.Fatalf("a refused move bound the webhook to version %v", got)
	}
}

func TestTheConnectionsAreCheckedAtCreateAndARefusalWritesNothing(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipeline(t, h.pool, homeSchema, "Reports", ownerUserID)
	h.handler.UseConnectionChecker(&fakeConnections{problems: []pipelinetriggers.ConnectionProblem{
		{ToolID: objectids.ToolkitIDFromTestNumber(3), ToolkitType: "mcp", Reason: pipelinetriggers.ConnectionSignInNeeded, Message: "This toolkit needs a person to sign in."},
	}})
	response := h.do(t, http.MethodPost, versionHooksPath(version), `{"name":"Alerts"}`, nil)
	body := decode(t, response)
	if response.Code != http.StatusUnprocessableEntity || body["code"] != "webhook_connections_refused" {
		t.Fatalf("create with bad connections: %d %s", response.Code, response.Body.String())
	}
	problems, _ := body["connections"].([]any)
	if len(problems) != 1 || problems[0].(map[string]any)["reason"] != "sign_in_needed" {
		t.Fatalf("the answer does not name the connection: %v", body)
	}
	if h.count(t, fmt.Sprintf(`SELECT count(*) FROM %s.inbound_webhooks`, homeSchema)) != 0 ||
		h.count(t, `SELECT count(*) FROM elitea_runtime.inbound_webhook_directory`) != 0 || h.vault.size() != 0 {
		t.Fatal("a refused create left a row, a directory row or a secret")
	}
}
