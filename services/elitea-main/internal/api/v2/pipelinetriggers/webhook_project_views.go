package pipelinetriggers

// Two reads for the project-wide Webhooks page (ADR-0069, issue 4589): the
// runs that wait for an answer, and the old triggers that end at the switch.
// Both show a member their own and a holder of ManagePermission every one.

import (
	"fmt"
	"net/http"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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

// legacyTriggerView is an old trigger, as the project page lists it: no
// address and no secret, only what tells an administrator which senders have
// not moved yet.
type legacyTriggerView struct {
	ApplicationID   objectids.ApplicationID        `json:"application_id"`
	VersionID       objectids.ApplicationVersionID `json:"version_id"`
	ApplicationName string                         `json:"application_name"`
	VersionName     string                         `json:"version_name"`
	TargetKind      string                         `json:"target_kind"`
	Provider        string                         `json:"provider"`
	AuthMode        string                         `json:"auth_mode"`
	CreatedBy       objectids.UserID               `json:"created_by"`
	CreatedAt       time.Time                      `json:"created_at"`
	LastUsedAt      *time.Time                     `json:"last_used_at,omitempty"`
}

// ListLegacyTriggers lists the old triggers of the project that are not
// revoked, newest first, at most webhookListLimit of them. They keep working
// until the switch to webhooks and end there. A member sees their own; a
// holder of ManagePermission sees every one.
func (h *Handler) ListLegacyTriggers(w http.ResponseWriter, r *http.Request) {
	route, ok := h.routeProject(w, r)
	if !ok {
		return
	}
	caller, ok := h.callerOf(w, r, route)
	if !ok {
		return
	}
	rows, err := h.pool.Query(r.Context(), fmt.Sprintf(`
SELECT trigger.application_id, trigger.version_id, COALESCE(application.name, version.name), version.name,
       trigger.target_kind, trigger.provider, trigger.auth_mode, trigger.created_by, trigger.created_at, trigger.last_used_at
  FROM %[1]s.pipeline_triggers AS trigger
  JOIN %[1]s.application_versions AS version ON version.id = trigger.version_id
  JOIN %[1]s.applications AS application ON application.id = trigger.application_id
 WHERE trigger.revoked_at IS NULL AND ($1 OR trigger.created_by = $2)
 ORDER BY trigger.created_at DESC, trigger.id DESC
 LIMIT %[2]d`, route.schema, webhookListLimit+1), caller.Manages, caller.ID)
	if err != nil {
		if undefinedSchemaOrTable(err) {
			writeJSON(w, http.StatusOK, map[string]any{"items": []legacyTriggerView{}, "truncated": false})
			return
		}
		h.log().Error("pipelinetriggers: list the old triggers", "err", err)
		writeError(w, http.StatusInternalServerError, "the old triggers could not be read")
		return
	}
	defer rows.Close()
	items := []legacyTriggerView{}
	for rows.Next() {
		var item legacyTriggerView
		if err := rows.Scan(&item.ApplicationID, &item.VersionID, &item.ApplicationName, &item.VersionName,
			&item.TargetKind, &item.Provider, &item.AuthMode, &item.CreatedBy, &item.CreatedAt, &item.LastUsedAt); err != nil {
			h.log().Error("pipelinetriggers: read an old trigger", "err", err)
			writeError(w, http.StatusInternalServerError, "the old triggers could not be read")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		h.log().Error("pipelinetriggers: list the old triggers", "err", err)
		writeError(w, http.StatusInternalServerError, "the old triggers could not be read")
		return
	}
	truncated := len(items) > webhookListLimit
	if truncated {
		items = items[:webhookListLimit]
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "truncated": truncated})
}
