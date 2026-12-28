package pipelinetriggers

// The read of the project-wide Webhooks page (ADR-0069, issue 4589): the runs
// that wait for an answer. It shows a member their own and a holder of
// ManagePermission every one.

import (
	"fmt"
	"net/http"
	"time"
)

// webhookWaitingListLimit is the most waiting runs one answer lists.
const webhookWaitingListLimit = 100

// waitingRunView is a run of a webhook that waits for a person to answer.
type waitingRunView struct {
	WebhookID      string `json:"webhook_id"`
	WebhookName    string `json:"webhook_name"`
	ConversationID string `json:"conversation_id"`
	// WaitingSince is when the run stopped to ask. ExpiresAt is when the wait
	// ends without an answer.
	WaitingSince time.Time  `json:"waiting_since"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	// CanAnswer is whether the caller is the one the server lets decide the
	// run: the author of its conversation, who is the owner of the webhook.
	// Anyone else sees the run and cannot answer it.
	CanAnswer bool `json:"can_answer"`
}

// ListWebhookWaitingRuns lists the runs of webhooks that wait for an approval.
// A member sees those of their own webhooks; a holder of ManagePermission sees
// every one, and CanAnswer says which of them are theirs to answer.
func (h *Handler) ListWebhookWaitingRuns(w http.ResponseWriter, r *http.Request) {
	route, ok := h.routeProject(w, r)
	if !ok {
		return
	}
	caller, ok := h.callerOf(w, r, route)
	if !ok {
		return
	}
	rows, err := h.pool.Query(r.Context(), fmt.Sprintf(`
SELECT DISTINCT ON (conversation.id) webhook.id::text, webhook.name, conversation.id::text, intent.created_at, intent.expires_at,
       conversation.author_id = $3
  FROM elitea_runtime.unattended_approval_actions AS intent
  JOIN %[1]s.chat_conversations AS conversation ON conversation.id = intent.conversation_uuid
  JOIN %[1]s.inbound_webhooks AS webhook ON webhook.id::text = conversation.meta ->> 'trigger_id'
 WHERE intent.project_id = $1 AND intent.state = 'WAITING'
   AND ($2 OR webhook.owner_id = $3)
 ORDER BY conversation.id, intent.created_at
 LIMIT %[2]d`, route.schema, webhookWaitingListLimit), route.projectID, caller.Manages, caller.ID)
	if err != nil {
		if undefinedSchemaOrTable(err) {
			writeJSON(w, http.StatusOK, map[string]any{"items": []waitingRunView{}})
			return
		}
		h.log().Error("pipelinetriggers: list the waiting runs of webhooks", "err", err)
		writeError(w, http.StatusInternalServerError, "the waiting runs could not be read")
		return
	}
	defer rows.Close()
	items := []waitingRunView{}
	for rows.Next() {
		var item waitingRunView
		if err := rows.Scan(&item.WebhookID, &item.WebhookName, &item.ConversationID, &item.WaitingSince, &item.ExpiresAt, &item.CanAnswer); err != nil {
			h.log().Error("pipelinetriggers: read a waiting run of a webhook", "err", err)
			writeError(w, http.StatusInternalServerError, "the waiting runs could not be read")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		h.log().Error("pipelinetriggers: list the waiting runs of webhooks", "err", err)
		writeError(w, http.StatusInternalServerError, "the waiting runs could not be read")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
