package pipelinetriggers_test

// Rotation with overlap, regeneration and the sweep (ADR-0069 decision 10,
// issue 4556), against a real PostgreSQL. Requires ELITEA_TEST_DATABASE_URL.
//
// What these tests turn on:
//
//   - the previous secret works inside the window and not after it, for a
//     bearer webhook and for a signing one;
//   - one rotation runs at a time, and a regeneration cuts the old secret at
//     once and ends a running rotation;
//   - after the window the sweep removes the vault entry and clears the row;
//   - a GitLab signing token is pasted by the person, not made by the platform;
//   - a suspended webhook is resumed with a new secret and the old one stays dead.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"testing"
)

// endOverlap moves the end of the previous secret into the past, as time does.
func (h *harness) endOverlap(t *testing.T, id string) {
	t.Helper()
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
		`UPDATE %s.inbound_webhooks SET previous_valid_until = now() - interval '1 minute' WHERE id = $1::uuid`, homeSchema), id); err != nil {
		t.Fatalf("end the overlap: %v", err)
	}
}

// secretOf reads the secret out of an answer, and fails with the whole answer
// when it carries none.
func secretOf(t *testing.T, answer map[string]any) string {
	t.Helper()
	secret, _ := answer["secret"].(string)
	if secret == "" {
		t.Fatalf("the answer carries no secret: %v", answer)
	}
	return secret
}

func (h *harness) rotate(t *testing.T, id, action, body string) map[string]any {
	t.Helper()
	response := h.do(t, http.MethodPost, hookPath(id)+action, body, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status = %d, body = %s", action, response.Code, response.Body.String())
	}
	return decode(t, response)
}

func TestThePreviousSecretWorksInsideTheWindowAndNotAfterIt(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipelineVersion(t, h.pool, homeSchema, "Reports", ownerUserID)
	created := h.createHook(t, version, `{"name":"Alerts"}`)
	id, oldSecret := created["id"].(string), created["secret"].(string)

	rotated := h.rotate(t, id, ":rotate", `{"overlap_hours":2}`)
	newSecret := secretOf(t, rotated)
	if newSecret == "" || newSecret == oldSecret || rotated["address"] != created["address"] ||
		rotated["previous_secret_valid_until"] == nil {
		t.Fatalf("rotation: %v", rotated)
	}
	// Inside the window both secrets start a run; the address did not change.
	for name, secret := range map[string]string{"previous": oldSecret, "current": newSecret} {
		if code := h.callHook(t, id, secret); code != http.StatusAccepted {
			t.Fatalf("the %s secret inside the window = %d, want 202", name, code)
		}
	}
	if code := h.callHook(t, id, "wrong"); code != http.StatusUnauthorized {
		t.Fatalf("a wrong secret = %d, want 401", code)
	}
	// The read shows the end of the window and no secret.
	read := h.do(t, http.MethodGet, hookPath(id), "", nil)
	if decode(t, read)["previous_secret_valid_until"] == nil || decode(t, read)["secret"] != nil {
		t.Fatalf("the read of a rotating webhook: %s", read.Body.String())
	}

	// After the window only the current secret works, before any sweep ran.
	h.endOverlap(t, id)
	if code := h.callHook(t, id, oldSecret); code != http.StatusUnauthorized {
		t.Fatalf("the previous secret after the window = %d, want 401", code)
	}
	if code := h.callHook(t, id, newSecret); code != http.StatusAccepted {
		t.Fatalf("the current secret after the window = %d, want 202", code)
	}
}

func TestASigningWebhookTriesThePreviousSecretOnlyInsideTheWindow(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipelineVersion(t, h.pool, homeSchema, "Reports", ownerUserID)
	created := h.createHook(t, version, `{"name":"Hub","type":"github"}`)
	id, oldSecret := created["id"].(string), created["secret"].(string)
	if created["secret_url"] != nil {
		t.Fatal("a signing webhook has no secret_url")
	}
	signed := func(secret string) int {
		body := `{"input":"go"}`
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(body))
		return h.do(t, http.MethodPost, hookTarget(id), body,
			map[string]string{"X-Hub-Signature-256": "sha256=" + hex.EncodeToString(mac.Sum(nil))}).Code
	}
	newSecret := secretOf(t, h.rotate(t, id, ":rotate", `{}`))
	if signed(oldSecret) != http.StatusAccepted || signed(newSecret) != http.StatusAccepted {
		t.Fatal("both signing secrets should work inside the window")
	}
	h.endOverlap(t, id)
	if code := signed(oldSecret); code != http.StatusUnauthorized {
		t.Fatalf("a signature of the previous secret after the window = %d, want 401", code)
	}
	if code := signed(newSecret); code != http.StatusAccepted {
		t.Fatalf("a signature of the current secret after the window = %d, want 202", code)
	}
}

func TestOneRotationRunsAtATimeAndARegenerationCutsTheOldSecretAtOnce(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipelineVersion(t, h.pool, homeSchema, "Reports", ownerUserID)
	created := h.createHook(t, version, `{"name":"Alerts"}`)
	id, first := created["id"].(string), created["secret"].(string)

	second := secretOf(t, h.rotate(t, id, ":rotate", `{}`))
	response := h.do(t, http.MethodPost, hookPath(id)+":rotate", `{}`, nil)
	if response.Code != http.StatusConflict || decode(t, response)["code"] != "webhook_rotation_in_progress" {
		t.Fatalf("a second rotation: %d %s", response.Code, response.Body.String())
	}
	if code := h.callHook(t, id, first); code != http.StatusAccepted {
		t.Fatalf("a refused rotation ended the window: previous = %d", code)
	}

	third := h.rotate(t, id, ":regenerate", `{}`)
	if third["previous_secret_valid_until"] != nil {
		t.Fatalf("a regeneration keeps no previous secret: %v", third)
	}
	for name, secret := range map[string]string{"first": first, "second": second} {
		if code := h.callHook(t, id, secret); code != http.StatusUnauthorized {
			t.Fatalf("the %s secret after a regeneration = %d, want 401", name, code)
		}
	}
	if code := h.callHook(t, id, secretOf(t, third)); code != http.StatusAccepted {
		t.Fatalf("the regenerated secret = %d, want 202", code)
	}
	if h.vault.size() != 1 {
		t.Fatalf("vault entries after a regeneration = %d, want the current one", h.vault.size())
	}
	if code := h.do(t, http.MethodPost, hookPath(id)+":regenerate", `{"overlap_hours":3}`, nil).Code; code != http.StatusBadRequest {
		t.Fatalf("a regeneration with an overlap = %d, want 400", code)
	}
	for _, body := range []string{`{"overlap_hours":0}`, `{"overlap_hours":169}`, `{"secret":"mine"}`} {
		if code := h.do(t, http.MethodPost, hookPath(id)+":rotate", body, nil).Code; code != http.StatusBadRequest {
			t.Errorf("rotate with %s = %d, want 400", body, code)
		}
	}
}

func TestAfterTheWindowTheSweepRemovesTheVaultEntry(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipelineVersion(t, h.pool, homeSchema, "Reports", ownerUserID)
	created := h.createHook(t, version, `{"name":"Alerts"}`)
	id := created["id"].(string)
	h.rotate(t, id, ":rotate", `{}`)
	if h.vault.size() != 2 {
		t.Fatalf("vault entries during a rotation = %d, want the current and the previous", h.vault.size())
	}

	// Inside the window the sweep leaves it alone.
	if ended, err := h.handler.SweepWebhookOverlaps(context.Background()); err != nil || ended != 0 || h.vault.size() != 2 {
		t.Fatalf("sweep inside the window: ended %d, vault %d, err %v", ended, h.vault.size(), err)
	}
	h.endOverlap(t, id)
	ended, err := h.handler.SweepWebhookOverlaps(context.Background())
	if err != nil || ended != 1 {
		t.Fatalf("sweep after the window: ended %d, err %v", ended, err)
	}
	if h.vault.size() != 1 {
		t.Fatalf("vault entries after the sweep = %d, want only the current one", h.vault.size())
	}
	if h.count(t, fmt.Sprintf(`SELECT count(*) FROM %s.inbound_webhooks WHERE id = $1::uuid
		AND previous_secret_name IS NULL AND previous_secret_hash IS NULL AND previous_valid_until IS NULL`, homeSchema), id) != 1 {
		t.Fatal("the sweep left the previous secret on the row")
	}
	// A second pass has nothing to do, and a new rotation can start.
	if ended, _ := h.handler.SweepWebhookOverlaps(context.Background()); ended != 0 {
		t.Fatalf("a second sweep ended %d", ended)
	}
	h.rotate(t, id, ":rotate", `{}`)
}

// A sweep that listed a webhook before a new rotation started must not delete
// the previous secret that rotation wrote under the same vault name.
func TestASweepWithAStaleListLeavesANewRotationAlone(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipelineVersion(t, h.pool, homeSchema, "Reports", ownerUserID)
	id := h.createHook(t, version, `{"name":"Alerts"}`)["id"].(string)
	h.rotate(t, id, ":rotate", `{}`)
	h.endOverlap(t, id)
	h.rotate(t, id, ":rotate", `{}`) // the window of the first rotation had ended
	if h.vault.size() != 2 {
		t.Fatalf("vault entries = %d, want the current and the new previous one", h.vault.size())
	}
	cleared, err := h.handler.EndOneOverlapForTest(context.Background(), homeSchema, id)
	if err != nil || cleared {
		t.Fatalf("a stale sweep cleared = %v, err %v; want it to leave the new window alone", cleared, err)
	}
	if h.vault.size() != 2 {
		t.Fatalf("the stale sweep deleted a vault entry: %d left", h.vault.size())
	}
}

func TestARevokeEndsARunningRotationAndRemovesBothSecrets(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipelineVersion(t, h.pool, homeSchema, "Reports", ownerUserID)
	id := h.createHook(t, version, `{"name":"Alerts"}`)["id"].(string)
	h.rotate(t, id, ":rotate", `{}`)
	if code := h.do(t, http.MethodDelete, hookPath(id), "", nil).Code; code != http.StatusOK {
		t.Fatalf("revoke = %d", code)
	}
	if h.vault.size() != 0 {
		t.Fatalf("vault entries after a revoke = %d, want none", h.vault.size())
	}
	if code := h.do(t, http.MethodPost, hookPath(id)+":rotate", `{}`, nil).Code; code != http.StatusConflict {
		t.Fatalf("a rotation of a revoked webhook = %d, want 409", code)
	}
}

// A revoke whose vault delete fails keeps the names on the revoked row, and the
// sweep removes the entries once the vault answers again.
func TestARevokeWithADownVaultKeepsTheNamesAndTheSweepRetriesThem(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipelineVersion(t, h.pool, homeSchema, "Reports", ownerUserID)
	id := h.createHook(t, version, `{"name":"Alerts"}`)["id"].(string)
	h.rotate(t, id, ":rotate", `{}`)

	h.vault.failDelete = true
	if code := h.do(t, http.MethodDelete, hookPath(id), "", nil).Code; code != http.StatusOK {
		t.Fatalf("revoke = %d", code)
	}
	if h.vault.size() != 2 {
		t.Fatalf("vault entries after a failed delete = %d, want both", h.vault.size())
	}
	pending := fmt.Sprintf(`SELECT count(*) FROM %s.inbound_webhooks WHERE id = $1::uuid
		AND state = 'revoked' AND previous_secret_name IS NOT NULL`, homeSchema)
	if h.count(t, pending, id) != 1 {
		t.Fatal("the revoked row lost the names before the delete worked")
	}
	if ended, err := h.handler.SweepWebhookOverlaps(context.Background()); err != nil || ended != 0 || h.vault.size() != 2 {
		t.Fatalf("sweep with the vault down: ended %d, vault %d, err %v", ended, h.vault.size(), err)
	}

	h.vault.failDelete = false
	if ended, err := h.handler.SweepWebhookOverlaps(context.Background()); err != nil || ended != 1 {
		t.Fatalf("sweep with the vault back: ended %d, err %v", ended, err)
	}
	if h.vault.size() != 0 {
		t.Fatalf("vault entries after the retry = %d, want none", h.vault.size())
	}
	if h.count(t, pending, id) != 0 {
		t.Fatal("the names stayed on the row after the delete worked")
	}
}

func TestAGitLabSigningTokenIsPastedAndNotMadeByThePlatform(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipelineVersion(t, h.pool, homeSchema, "Reports", ownerUserID)
	const first = "whsec_c2lnbmluZy10b2tlbi1vZi10aGUtY3JlYXRl"
	for body, want := range map[string]string{
		`{"name":"Lab","type":"gitlab","auth_mode":"standard_webhooks_hmac"}`:                                 "webhook_secret_required",
		`{"name":"Lab","type":"gitlab","auth_mode":"standard_webhooks_hmac","secret":"whsec_!!not base64!!"}`: "",
		`{"name":"Lab","type":"github","secret":"` + first + `"}`:                                             "",
	} {
		response := h.do(t, http.MethodPost, versionHooksPath(version), body, nil)
		if code, _ := decode(t, response)["code"].(string); response.Code != http.StatusBadRequest || (want != "" && code != want) {
			t.Fatalf("create with %s: %d %s", body, response.Code, response.Body.String())
		}
	}
	created := h.createHook(t, version,
		`{"name":"Lab","type":"gitlab","auth_mode":"standard_webhooks_hmac","secret":"`+first+`"}`)
	if created["secret"] != first {
		t.Fatalf("the pasted secret is not the one in use after the create: %v", created["secret"])
	}
	id := created["id"].(string)

	for _, action := range []string{":rotate", ":regenerate"} {
		response := h.do(t, http.MethodPost, hookPath(id)+action, `{}`, nil)
		if response.Code != http.StatusBadRequest || decode(t, response)["code"] != "webhook_secret_required" {
			t.Fatalf("%s with no secret: %d %s", action, response.Code, response.Body.String())
		}
	}
	if code := h.do(t, http.MethodPost, hookPath(id)+":rotate", `{"secret":"whsec_!!not base64!!"}`, nil).Code; code != http.StatusBadRequest {
		t.Fatalf("a prefixed secret that is not base64 = %d, want 400", code)
	}
	const pasted = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
	if got := h.rotate(t, id, ":rotate", `{"secret":"`+pasted+`"}`)["secret"]; got != pasted {
		t.Fatalf("the pasted secret is not the one in use: %v", got)
	}
}

func TestASuspendedWebhookIsResumedWithANewSecretAndTheOldOneStaysDead(t *testing.T) {
	h := newWebhookHarness(t)
	version := seedPipelineVersion(t, h.pool, homeSchema, "Reports", ownerUserID)
	created := h.createHook(t, version, `{"name":"Alerts"}`)
	id, oldSecret := created["id"].(string), created["secret"].(string)
	h.setWebhookState(t, id, "suspended")

	// A rotation of a suspended webhook is refused: only a resume repairs it.
	if code := h.do(t, http.MethodPost, hookPath(id)+":rotate", `{}`, nil).Code; code != http.StatusConflict {
		t.Fatalf("rotate of a suspended webhook = %d, want 409", code)
	}
	resumed := h.rotate(t, id, ":resume", `{}`)
	newSecret, _ := resumed["secret"].(string)
	if resumed["state"] != "active" || newSecret == "" || newSecret == oldSecret || resumed["suspended_reason"] != nil {
		t.Fatalf("resume of a suspended webhook: %v", resumed)
	}
	if code := h.callHook(t, id, oldSecret); code != http.StatusUnauthorized {
		t.Fatalf("the secret held while the webhook was suspended = %d, want 401", code)
	}
	if code := h.callHook(t, id, newSecret); code != http.StatusAccepted {
		t.Fatalf("the new secret = %d, want 202", code)
	}
}
