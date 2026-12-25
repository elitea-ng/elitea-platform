package pipelinetriggers_test

// Story 7 of epic 4546 (issue 4555): the delivery list, the replay set and
// run with sample.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
)

func (h *harness) deliveryList(t *testing.T, id string) []map[string]any {
	t.Helper()
	response := h.do(t, http.MethodGet, hookPath(id)+"/deliveries", "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("deliveries: status = %d, body = %s", response.Code, response.Body.String())
	}
	items, _ := decode(t, response)["items"].([]any)
	list := make([]map[string]any, 0, len(items))
	for _, item := range items {
		list = append(list, item.(map[string]any))
	}
	return list
}

// Done when: a rotation keeps the replay set. The replay set is keyed by the
// webhook id and not by the secret, so a signed delivery that was admitted
// before a rotation is still a repeat after it, whichever secret signs it.
func TestARotationKeepsTheReplaySet(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{authMode: pipelinetriggers.AuthModeHMACSHA256})
	body := `{"input":"push"}`
	target := hookTarget(hook.id) + "/github"

	first := h.do(t, http.MethodPost, target, body, signedGitHubHeaders(hook.secret, body, "push"))
	if first.Code != http.StatusAccepted {
		t.Fatalf("first delivery: %d %s", first.Code, first.Body.String())
	}
	rotated := secretOf(t, h.rotate(t, hook.id, ":rotate", `{"overlap_hours":2}`))
	for name, secret := range map[string]string{"previous secret": hook.secret, "new secret": rotated} {
		again := h.do(t, http.MethodPost, target, body, signedGitHubHeaders(secret, body, "push"))
		if again.Code != http.StatusAccepted || again.Body.String() != first.Body.String() {
			t.Fatalf("after a rotation, the %s: %d %s; want the first answer %s",
				name, again.Code, again.Body.String(), first.Body.String())
		}
	}
	regenerated := secretOf(t, h.rotate(t, hook.id, ":regenerate", `{}`))
	again := h.do(t, http.MethodPost, target, body, signedGitHubHeaders(regenerated, body, "push"))
	if again.Code != http.StatusAccepted || again.Body.String() != first.Body.String() {
		t.Fatalf("after a regeneration: %d %s; want the first answer", again.Code, again.Body.String())
	}
	if h.start.count() != 1 {
		t.Fatalf("runs started = %d; the same signed body must start one run through every rotation", h.start.count())
	}
	if rows := h.count(t, fmt.Sprintf(
		`SELECT count(*) FROM %s.pipeline_trigger_deliveries WHERE token_id = $1`, homeSchema), hook.id); rows != 1 {
		t.Fatalf("replay set rows = %d, want the one key under the webhook id", rows)
	}
}

// Done when: a flood of wrong secrets does not push real deliveries out of the
// list. A wrong secret writes no row at all.
func TestAFloodOfWrongSecretsLeavesTheDeliveryListAlone(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{name: "Flooded"})
	for run := 1; run <= 3; run++ {
		if got := h.callNumbered(t, hook, run).StatusCode; got != http.StatusAccepted {
			t.Fatalf("real delivery %d: %d", run, got)
		}
	}
	for flood := 0; flood < 150; flood++ {
		if got := h.callHook(t, hook.id, fmt.Sprintf("wrong-secret-%d", flood)); got != http.StatusUnauthorized {
			t.Fatalf("a wrong secret: %d, want 401", got)
		}
	}
	list := h.deliveryList(t, hook.id)
	if len(list) != 3 {
		t.Fatalf("the list holds %d rows after a flood of wrong secrets, want the 3 real ones", len(list))
	}
	for _, item := range list {
		if item["outcome"] != "accepted" || item["signature_result"] != "not_signed" || item["execution_id"] == "" {
			t.Fatalf("row = %v", item)
		}
		for key := range item {
			if strings.Contains(key, "body") && key != "body_bytes" || strings.Contains(key, "header") {
				t.Fatalf("a row carries %q: the list holds metadata only", key)
			}
		}
	}
	if rows := h.count(t, fmt.Sprintf(
		`SELECT count(*) FROM %s.inbound_webhook_deliveries WHERE webhook_id = $1::uuid`, homeSchema), hook.id); rows != 3 {
		t.Fatalf("stored rows = %d, want 3", rows)
	}
}

// The list is the caller's: the webhook of somebody else is the same 404 as a
// webhook that is not there.
func TestTheDeliveryListOfAnotherMembersWebhookIsNotFound(t *testing.T) {
	h := newWebhookHarness(t)
	theirs := h.seedWebhook(t, webhookSeed{name: "Theirs", owner: objectids.UserIDFromTestNumber(77)})
	if code := h.do(t, http.MethodGet, hookPath(theirs.id)+"/deliveries", "", nil).Code; code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", code)
	}
	sample := h.do(t, http.MethodPost, hookPath(theirs.id)+":run_with_sample", `{"body":{"input":"x"}}`, nil)
	if sample.Code != http.StatusNotFound || h.start.count() != 0 {
		t.Fatalf("sample run of another member's webhook: %d, runs %d", sample.Code, h.start.count())
	}
}

// Done when: a sample run uses the identity of the caller and never a grant.
func TestASampleRunUsesTheCallerAndNeverAGrant(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{name: "Tried"})
	response := h.do(t, http.MethodPost, hookPath(hook.id)+":run_with_sample", `{"body":{"input":"try this"}}`, nil)
	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	request, ok := h.start.last()
	if !ok {
		t.Fatal("no run was started")
	}
	if request.ActorUserID != ownerUserID {
		t.Fatalf("the run's actor = %s, want the caller %s", request.ActorUserID, ownerUserID)
	}
	if request.Unattended != nil || request.AssertedScope != nil || request.UnattendedContinuation != nil {
		t.Fatalf("a sample run carries a grant: %+v", request)
	}
	if request.UserInput != "try this" {
		t.Fatalf("input = %q", request.UserInput)
	}
	meta := h.conversationMeta(t, request.ConversationUUID)
	if meta["trigger_origin"] != "Webhook (sample)" || meta["trigger_id"] != hook.id {
		t.Fatalf("conversation meta = %v", meta)
	}
	// It is not a delivery: no row in the list, no key in the replay set, and
	// the webhook is not marked as used.
	if got := len(h.deliveryList(t, hook.id)); got != 0 {
		t.Fatalf("the list holds %d rows after a sample run, want none", got)
	}
	var usedAt *string
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT last_used_at::text FROM %s.inbound_webhooks WHERE id = $1::uuid`, homeSchema), hook.id).Scan(&usedAt); err != nil || usedAt != nil {
		t.Fatalf("last_used_at = %v (%v), want none", usedAt, err)
	}
}

// A sample run goes through the same admission as a delivery, so the limits of
// the webhook hold for it too.
func TestASampleRunIsLimitedLikeADelivery(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{name: "Tried twice"})
	h.setOwnLimit(t, hook.id, "max_per_window", 1)
	if got := h.do(t, http.MethodPost, hookPath(hook.id)+":run_with_sample", `{"body":{"input":"one"}}`, nil).Code; got != http.StatusAccepted {
		t.Fatalf("first sample: %d", got)
	}
	limited := h.do(t, http.MethodPost, hookPath(hook.id)+":run_with_sample", `{"body":{"input":"two"}}`, nil)
	if limited.Code != http.StatusTooManyRequests || limited.Header().Get("Retry-After") == "" {
		t.Fatalf("second sample: %d, Retry-After %q", limited.Code, limited.Header().Get("Retry-After"))
	}
}

// The body of a sample is at most 512 KB, and it must say what to run.
func TestASampleBodyIsBoundedAndTyped(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{name: "Sampled"})
	run := func(body string) int {
		return h.do(t, http.MethodPost, hookPath(hook.id)+":run_with_sample", body, nil).Code
	}
	big := `{"body":{"input":"` + strings.Repeat("a", 512*1024) + `"}}`
	if got := run(big); got != http.StatusRequestEntityTooLarge {
		t.Fatalf("a body over 512 KB: %d, want 413", got)
	}
	for _, bad := range []string{``, `[]`, `{}`, `{"event":"push"}`, `not json`} {
		if got := run(bad); got != http.StatusBadRequest {
			t.Fatalf("body %q: %d, want 400", bad, got)
		}
	}
	if h.start.count() != 0 {
		t.Fatalf("a refused sample started %d runs", h.start.count())
	}
}
