package pipelinetriggers_test

// Replay keys that live as long as the secret (ADR-0069 decision 14, issue
// 4559), against a real PostgreSQL. Requires ELITEA_TEST_DATABASE_URL.
//
// What these tests turn on:
//
//   - a webhook that keeps its keys for the life of the secret still refuses a
//     copy of a signed delivery after 72 hours, and a webhook that does not
//     keep them forgets the key after 72 hours (the old rule is unchanged);
//   - a rotation keeps the key until the overlap of the old secret ends, a
//     regeneration forgets it at once, and a revoke forgets it at once;
//   - the keys of a webhook that never kept them are not touched by a rotation.

import (
	"context"
	"fmt"
	"net/http"
	"testing"
)

// signedGitHubHook makes a signing webhook and returns its id and secret. The
// flag keys_for_secret_life is set when keep is true, as a grant sets it.
func (h *harness) signedGitHubHook(t *testing.T, keep bool) (id, secret string) {
	t.Helper()
	version := seedPipeline(t, h.pool, homeSchema, "Reports", ownerUserID)
	created := h.createHook(t, version, `{"name":"Hub","type":"github"}`)
	id, secret = created["id"].(string), created["secret"].(string)
	if keep {
		if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
			`UPDATE %s.inbound_webhooks SET keys_for_secret_life = true WHERE id = $1::uuid`, homeSchema), id); err != nil {
			t.Fatalf("set the flag: %v", err)
		}
	}
	return id, secret
}

func (h *harness) sendSigned(t *testing.T, id, secret, body string) int {
	t.Helper()
	return h.do(t, http.MethodPost, hookTarget(id), body,
		map[string]string{"X-Hub-Signature-256": githubSignature(secret, body)}).Code
}

// ageDeliveries moves the receipt of every key of the webhook into the past, as
// time does.
func (h *harness) ageDeliveries(t *testing.T, id string, hours int) {
	t.Helper()
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
		`UPDATE %s.pipeline_trigger_deliveries SET received_at = received_at - make_interval(hours => $2) WHERE token_id = $1`,
		homeSchema), id, hours); err != nil {
		t.Fatalf("age the keys: %v", err)
	}
}

func (h *harness) keptKeys(t *testing.T, id string) (kept, forgettable int) {
	t.Helper()
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(`
SELECT count(*) FILTER (WHERE retain_until = 'infinity'),
       count(*) FILTER (WHERE retain_until IS NOT NULL AND retain_until <> 'infinity')
  FROM %s.pipeline_trigger_deliveries WHERE token_id = $1`, homeSchema), id).Scan(&kept, &forgettable); err != nil {
		t.Fatalf("read the keys: %v", err)
	}
	return kept, forgettable
}

func TestAKeptKeyStillRefusesACopyAfterSeventyTwoHours(t *testing.T) {
	h := newWebhookHarness(t)
	id, secret := h.signedGitHubHook(t, true)
	body := `{"ref":"refs/heads/main","after":"0a1b2c"}`
	if code := h.sendSigned(t, id, secret, body); code != http.StatusAccepted {
		t.Fatalf("first = %d, want 202", code)
	}
	h.ageDeliveries(t, id, 24*30)
	if code := h.sendSigned(t, id, secret, body); code != http.StatusAccepted {
		t.Fatalf("the copy = %d, want 202 (answered with the first run)", code)
	}
	if h.start.count() != 1 {
		t.Fatalf("runs started = %d, want 1: a copy of a signed body after 30 days must start no run", h.start.count())
	}
	if kept, _ := h.keptKeys(t, id); kept != 1 {
		t.Fatalf("kept keys = %d, want 1", kept)
	}
}

func TestAKeyOfAWebhookWithoutTheFlagIsForgottenAfterSeventyTwoHours(t *testing.T) {
	h := newWebhookHarness(t)
	id, secret := h.signedGitHubHook(t, false)
	body := `{"ref":"refs/heads/main","after":"0a1b2c"}`
	if code := h.sendSigned(t, id, secret, body); code != http.StatusAccepted {
		t.Fatalf("first = %d, want 202", code)
	}
	h.ageDeliveries(t, id, 73)
	if code := h.sendSigned(t, id, secret, body); code != http.StatusAccepted {
		t.Fatalf("second = %d, want 202", code)
	}
	if h.start.count() != 2 {
		t.Fatalf("runs started = %d, want 2: the 72-hour rule is unchanged for a webhook that keeps nothing longer", h.start.count())
	}
	if kept, forgettable := h.keptKeys(t, id); kept != 0 || forgettable != 0 {
		t.Fatalf("keys = %d kept, %d with an end; a webhook without the flag has neither", kept, forgettable)
	}
}

func TestARotationKeepsTheKeyUntilTheOverlapEndsAndACutForgetsItAtOnce(t *testing.T) {
	h := newWebhookHarness(t)
	id, oldSecret := h.signedGitHubHook(t, true)
	body := `{"ref":"refs/heads/main","after":"0a1b2c"}`
	if code := h.sendSigned(t, id, oldSecret, body); code != http.StatusAccepted {
		t.Fatalf("first = %d, want 202", code)
	}

	// A rotation with an overlap: the old secret still works for two hours, so
	// its key stays until then, and no longer for the life of the new secret.
	h.rotate(t, id, ":rotate", `{"overlap_hours":2}`)
	if kept, forgettable := h.keptKeys(t, id); kept != 0 || forgettable != 1 {
		t.Fatalf("after a rotation: %d kept, %d with an end; want 0 and 1", kept, forgettable)
	}
	var untilOverlap bool
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(`
SELECT d.retain_until = w.previous_valid_until
  FROM %[1]s.pipeline_trigger_deliveries d JOIN %[1]s.inbound_webhooks w ON w.id::text = d.token_id
 WHERE d.token_id = $1`, homeSchema), id).Scan(&untilOverlap); err != nil || !untilOverlap {
		t.Fatalf("the key must end with the overlap: %v %v", untilOverlap, err)
	}
	// Inside the overlap a copy under the old secret is still a copy.
	if code := h.sendSigned(t, id, oldSecret, body); code != http.StatusAccepted || h.start.count() != 1 {
		t.Fatalf("a copy inside the overlap = %d, runs = %d; want 202 and 1", code, h.start.count())
	}

	// A regeneration cuts the old secret at once: it is dead, and so is its key.
	next := secretOf(t, h.rotate(t, id, ":regenerate", `{}`))
	other := `{"ref":"refs/heads/main","after":"3d4e5f"}`
	if code := h.sendSigned(t, id, next, other); code != http.StatusAccepted {
		t.Fatalf("a delivery under the new secret = %d, want 202", code)
	}
	if kept, _ := h.keptKeys(t, id); kept != 1 {
		t.Fatalf("kept keys = %d, want 1 (the key of the new secret)", kept)
	}
	h.rotate(t, id, ":regenerate", `{}`)
	if kept, _ := h.keptKeys(t, id); kept != 0 {
		t.Fatalf("after a regeneration the old secret is dead and its keys with it, kept = %d", kept)
	}
}

func TestARevokeForgetsTheKeptKeys(t *testing.T) {
	h := newWebhookHarness(t)
	id, secret := h.signedGitHubHook(t, true)
	if code := h.sendSigned(t, id, secret, `{"after":"1"}`); code != http.StatusAccepted {
		t.Fatalf("first = %d, want 202", code)
	}
	if code := h.do(t, http.MethodDelete, hookPath(id), "", nil).Code; code != http.StatusOK {
		t.Fatalf("revoke = %d, want 200", code)
	}
	if kept, _ := h.keptKeys(t, id); kept != 0 {
		t.Fatalf("a revoked webhook keeps no key for ever, kept = %d", kept)
	}
}
