package pipelinetriggers_test

// Story 8 of epic 4546 (issue 4557): the limits of the runs of a webhook, and
// the version and release each run records.

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// callNumbered calls a webhook as a run of its own: every call gets its own
// execution id, as the real start gives.
func (h *harness) callNumbered(t *testing.T, hook seededWebhook, number int) *http.Response {
	t.Helper()
	h.start.mu.Lock()
	h.start.outcome.ExecutionID = fmt.Sprintf("execution-%s-%d", hook.id[:8], number)
	h.start.mu.Unlock()
	response := h.do(t, http.MethodPost, hookTarget(hook.id), `{"input":"go"}`,
		map[string]string{"Authorization": "Bearer " + hook.secret})
	return response.Result()
}

// stream marks the run the last call started as still running.
func (h *harness) stream(t *testing.T) {
	t.Helper()
	request, _ := h.start.last()
	seedStreamingResponse(t, h.pool, homeSchema, request.ConversationUUID)
}

func (h *harness) setOwnLimit(t *testing.T, id, column string, value int) {
	t.Helper()
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
		`UPDATE %s.inbound_webhooks SET %s = $2 WHERE id = $1::uuid`, homeSchema, column), id, value); err != nil {
		t.Fatalf("set %s: %v", column, err)
	}
}

func setPlatformLimit(t *testing.T, h *harness, key string, value int) {
	t.Helper()
	if _, err := h.pool.Exec(context.Background(), `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('approvals', $1, to_jsonb($2::int), now() AT TIME ZONE 'UTC')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value`, key, value); err != nil {
		t.Fatalf("set the platform limit %s: %v", key, err)
	}
}

// Done when: two webhooks on one version have different limits, and a
// pipeline webhook is limited (the seeded version is a pipeline; before this
// story only an agent trigger had a limit).
func TestTwoWebhooksOnOneVersionHaveTheirOwnInFlightLimits(t *testing.T) {
	h := newWebhookHarness(t)
	narrow := h.seedWebhook(t, webhookSeed{name: "Narrow"})
	wide := h.seedWebhook(t, webhookSeed{name: "Wide", version: narrow.version})
	h.setOwnLimit(t, narrow.id, "max_in_flight", 1)

	if got := h.callNumbered(t, narrow, 1).StatusCode; got != http.StatusAccepted {
		t.Fatalf("first run of the narrow webhook: %d", got)
	}
	h.stream(t)
	limited := h.callNumbered(t, narrow, 2)
	if limited.StatusCode != http.StatusTooManyRequests || limited.Header.Get("Retry-After") == "" {
		t.Fatalf("second run of the narrow webhook: status %d, Retry-After %q; want 429 with Retry-After",
			limited.StatusCode, limited.Header.Get("Retry-After"))
	}
	// The wide webhook, on the same version, keeps the platform default of 4.
	for run := 1; run <= 4; run++ {
		if got := h.callNumbered(t, wide, run).StatusCode; got != http.StatusAccepted {
			t.Fatalf("run %d of the wide webhook: %d", run, got)
		}
		h.stream(t)
	}
	if got := h.callNumbered(t, wide, 5).StatusCode; got != http.StatusTooManyRequests {
		t.Fatalf("fifth run of the wide webhook: %d, want 429", got)
	}
}

// A run that waits for an approval is not a run in flight: it is counted by
// the waiting limit, so a webhook with a pause does not block its own next
// delivery.
func TestARunThatWaitsForAnApprovalIsNotInFlight(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{name: "Waits"})
	h.setOwnLimit(t, hook.id, "max_in_flight", 1)
	if got := h.callNumbered(t, hook, 1).StatusCode; got != http.StatusAccepted {
		t.Fatalf("first run: %d", got)
	}
	h.stream(t)
	if got := h.callNumbered(t, hook, 2).StatusCode; got != http.StatusTooManyRequests {
		t.Fatalf("a run is still going: %d, want 429", got)
	}
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
		`UPDATE %s.chat_message_group SET meta = meta || '{"hitl_interrupts":[{"interrupt_id":"i-1"}]}'::jsonb
WHERE is_streaming`, homeSchema)); err != nil {
		t.Fatal(err)
	}
	if got := h.callNumbered(t, hook, 3).StatusCode; got != http.StatusAccepted {
		t.Fatalf("the run waits for an approval: %d, want 202", got)
	}
}

// The window limit answers 429 once a webhook has started its share in ten
// minutes, whether the runs still go or not.
func TestAWebhookIsLimitedPerWindow(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{name: "Chatty"})
	h.setOwnLimit(t, hook.id, "max_per_window", 2)
	for run := 1; run <= 2; run++ {
		if got := h.callNumbered(t, hook, run).StatusCode; got != http.StatusAccepted {
			t.Fatalf("run %d: %d", run, got)
		}
	}
	limited := h.callNumbered(t, hook, 3)
	if limited.StatusCode != http.StatusTooManyRequests || limited.Header.Get("Retry-After") == "" {
		t.Fatalf("third run: status %d, Retry-After %q", limited.StatusCode, limited.Header.Get("Retry-After"))
	}
}

// The limit of a whole project counts the runs of all its webhooks.
func TestTheWebhooksOfAProjectShareAProjectLimit(t *testing.T) {
	h := newWebhookHarness(t)
	setPlatformLimit(t, h, "webhook_max_in_flight_per_project", 2)
	first := h.seedWebhook(t, webhookSeed{name: "First"})
	second := h.seedWebhook(t, webhookSeed{name: "Second", version: first.version})
	third := h.seedWebhook(t, webhookSeed{name: "Third", version: first.version})
	for number, hook := range []seededWebhook{first, second} {
		if got := h.callNumbered(t, hook, number).StatusCode; got != http.StatusAccepted {
			t.Fatalf("run of %s: %d", hook.id, got)
		}
		h.stream(t)
	}
	if got := h.callNumbered(t, third, 1).StatusCode; got != http.StatusTooManyRequests {
		t.Fatalf("third webhook: %d, want 429 from the project limit", got)
	}
}

// The ceiling of the platform caps the value a webhook has stored.
func TestAWebhookLimitNeverPassesThePlatformCeiling(t *testing.T) {
	h := newWebhookHarness(t)
	setPlatformLimit(t, h, "webhook_max_in_flight_ceiling", 1)
	hook := h.seedWebhook(t, webhookSeed{name: "Greedy"})
	h.setOwnLimit(t, hook.id, "max_in_flight", 9)
	if got := h.callNumbered(t, hook, 1).StatusCode; got != http.StatusAccepted {
		t.Fatalf("first run: %d", got)
	}
	h.stream(t)
	if got := h.callNumbered(t, hook, 2).StatusCode; got != http.StatusTooManyRequests {
		t.Fatalf("second run: %d, want 429 (ceiling 1)", got)
	}
}

// Done when: a run shows its version and the release id. The answer of the
// call and the row of the delivery list carry both.
func TestARunRecordsTheVersionAndTheReleaseItExecuted(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{name: "Released"})
	executed := objectids.ApplicationVersionIDFromTestNumber(907)
	release := objectids.ReleaseIDFromTestNumber(55)
	h.start.mu.Lock()
	h.start.outcome.VersionID, h.start.outcome.ReleaseID = executed, release
	h.start.mu.Unlock()

	response := h.do(t, http.MethodPost, hookTarget(hook.id), `{"input":"go"}`,
		map[string]string{"Authorization": "Bearer " + hook.secret})
	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d; body = %s", response.Code, response.Body.String())
	}
	body := decode(t, response)
	if body["version_id"] != executed.String() || body["release_id"] != release.String() {
		t.Fatalf("answer version_id = %v, release_id = %v; want %s and %s",
			body["version_id"], body["release_id"], executed, release)
	}
	var version objectids.ApplicationVersionID
	var recorded objectids.ReleaseID
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(`
SELECT version_id, release_id FROM %s.inbound_webhook_deliveries
 WHERE webhook_id = $1::uuid AND execution_id IS NOT NULL ORDER BY seq DESC LIMIT 1`, homeSchema), hook.id,
	).Scan(&version, &recorded); err != nil || version != executed || recorded != release {
		t.Fatalf("delivery row: version %s release %s err %v; want %s and %s", version, recorded, err, executed, release)
	}
}

// A run of a version that is not a release has a version and no release id.
func TestARunOfAVersionRecordsNoRelease(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{name: "Plain"})
	executed := objectids.ApplicationVersionIDFromTestNumber(908)
	h.start.mu.Lock()
	h.start.outcome.VersionID = executed
	h.start.mu.Unlock()
	response := h.do(t, http.MethodPost, hookTarget(hook.id), `{"input":"go"}`,
		map[string]string{"Authorization": "Bearer " + hook.secret})
	body := decode(t, response)
	if _, present := body["release_id"]; present || body["version_id"] != executed.String() {
		t.Fatalf("answer = %v", body)
	}
	var release *objectids.ReleaseID
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(`
SELECT release_id FROM %s.inbound_webhook_deliveries WHERE webhook_id = $1::uuid AND execution_id IS NOT NULL
 ORDER BY seq DESC LIMIT 1`, homeSchema), hook.id).Scan(&release); err != nil || release != nil {
		t.Fatalf("release of the delivery = %v err %v, want none", release, err)
	}
}

// The owner may lower a limit and take the default again with null. Raising
// it is for a project administrator (issue 4554), and the platform ceiling
// stays a ceiling for everybody.
func TestTheOwnerLowersTheLimitsOfAWebhook(t *testing.T) {
	h := newWebhookHarness(t)
	hook := h.seedWebhook(t, webhookSeed{name: "Tuned"})
	patch := func(body string) (int, map[string]any) {
		response := h.do(t, http.MethodPatch, hookPath(hook.id), body, nil)
		if response.Code != http.StatusOK {
			return response.Code, nil
		}
		return response.Code, decode(t, response)
	}
	if code, view := patch(`{"max_in_flight":2,"max_per_window":10}`); code != http.StatusOK ||
		view["max_in_flight"] != float64(2) || view["max_per_window"] != float64(10) || view["max_waiting_approval"] != nil {
		t.Fatalf("lower: status %d view %v", code, view)
	}
	for _, refused := range []string{
		`{"max_in_flight":5}`, `{"max_in_flight":0}`, `{"max_in_flight":"many"}`, `{"max_per_window":1000}`,
		`{"max_waiting_approval":11}`,
	} {
		if code, _ := patch(refused); code != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400", refused, code)
		}
	}
	if code, view := patch(`{"max_in_flight":null}`); code != http.StatusOK || view["max_in_flight"] != nil ||
		view["max_per_window"] != float64(10) {
		t.Fatalf("reset: status %d view %v", code, view)
	}
}
