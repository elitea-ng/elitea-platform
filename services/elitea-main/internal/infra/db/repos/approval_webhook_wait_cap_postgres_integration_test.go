package repos

import "testing"

const capWebhookID = "00000000-0000-4000-8000-0000000000c1"

// seedCappedWebhook makes the chat of the harness the chat of a webhook, and
// gives the webhook its own limit of waiting runs.
func (h *interruptHarness) seedCappedWebhook(own *int) {
	h.t.Helper()
	h.exec(`
INSERT INTO p_00000000000000000000000000000001.inbound_webhooks
    (id, name, application_id, version_id, target_kind, owner_id, secret_name, secret_hash, created_by,
     max_waiting_approval)
VALUES ($1::uuid, 'cap', '00000000-0000-4000-8000-000000000001', '00000000-0000-0000-0000-000000000041', 'agent',
        '00000000-0000-0000-0000-000000000008', 'secret', decode(repeat('ab', 32), 'hex'),
        '00000000-0000-0000-0000-000000000008', $2)`, capWebhookID, own)
	h.exec(`UPDATE p_00000000000000000000000000000001.chat_conversations
SET meta = meta || jsonb_build_object('trigger_id', $2::text) WHERE id = $1`, h.conversationID, capWebhookID)
}

// The waiting limit of a webhook (issue 4557): with room for one waiting
// run, the first run waits and the second ends as failed, with a message that
// says why. Without the limit the second run would wait as well.
func TestApprovalWaitLimitOfAWebhookEndsTheNextRunAsFailed(t *testing.T) {
	h := newInterruptHarnessIn(t, auditedProject)
	one := 1
	h.seedCappedWebhook(&one)
	first, second := h.newResponse(), h.newResponse()
	for _, response := range []string{first, second} {
		h.makeUnattended(response, "webhook")
	}
	h.setRunPolicy("notify_and_wait")
	if outcome := h.pauseRootResponse(first); outcome != rootPauseWaits {
		t.Fatalf("first outcome = %v, want it to wait", outcome)
	}
	if outcome := h.pauseRootResponse(second); outcome != rootPauseFailedWaitLimit {
		t.Fatalf("second outcome = %v, want the wait limit", outcome)
	}
	meta := h.responseMeta(second)
	if meta["error_code"] != ApprovalRequiredUnattendedCode || meta["error"] != approvalWaitLimitMessage {
		t.Fatalf("second response meta = %v", meta)
	}
	var waiting int
	if err := h.pool.QueryRow(t.Context(), `SELECT count(DISTINCT execution_id)
FROM elitea_runtime.unattended_approval_actions WHERE state = 'WAITING'`).Scan(&waiting); err != nil || waiting != 1 {
		t.Fatalf("waiting runs = %d err=%v, want 1", waiting, err)
	}
}

// A webhook with room for two lets the second run wait, so the limit above is
// the webhook's own value and not a fixed one.
func TestApprovalWaitLimitOfAWebhookFollowsItsOwnValue(t *testing.T) {
	h := newInterruptHarnessIn(t, auditedProject)
	two := 2
	h.seedCappedWebhook(&two)
	first, second := h.newResponse(), h.newResponse()
	for _, response := range []string{first, second} {
		h.makeUnattended(response, "webhook")
	}
	h.setRunPolicy("notify_and_wait")
	for _, response := range []string{first, second} {
		if outcome := h.pauseRootResponse(response); outcome != rootPauseWaits {
			t.Fatalf("outcome = %v, want it to wait", outcome)
		}
	}
}
