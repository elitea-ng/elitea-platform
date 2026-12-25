package pipelinetriggers

// The change of owner (ADR-0069 decision 7a, issue 4554).
//
// A webhook runs with the authority of its owner, so nobody's authority is
// attached to a webhook without their say.
//
//   - Only a holder of ManagePermission (a project administrator) changes an
//     owner. The owner cannot hand a webhook to another member.
//   - The member who is made owner must ACCEPT. Until then the state is
//     pending_acceptance and the webhook runs for nobody, the former owner
//     included (the inbound path refuses every state but active).
//   - An administrator who makes THEMSELF the owner needs no acceptance.
//   - When the change takes effect, at acceptance or at once for an
//     administrator, four things happen in one step, whoever the new owner is:
//     every connection is checked against the new owner; the approval setting
//     goes back to notify_and_wait (pause and ask); every grant of the webhook
//     is void; and the secret is regenerated with no overlap and shown once to
//     the new owner. The former owner and everyone they told hold the old
//     secret, and it must not start runs with the new owner's authority.
//   - A decline or a cancel returns the webhook to the state it had, when its
//     former owner still has access, and to suspended when not. Nothing is
//     regenerated, because nothing changed hands.
//   - A request does not expire. Each step is an audit event: requested,
//     accepted, declined, cancelled, and the regeneration.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The audit actions of a change of owner.
const (
	webhookActionOwnerRequested = "inbound_webhook.owner_change_requested"
	webhookActionOwnerAccepted  = "inbound_webhook.owner_change_accepted"
	webhookActionOwnerDeclined  = "inbound_webhook.owner_change_declined"
	webhookActionOwnerCancelled = "inbound_webhook.owner_change_cancelled"
)

// GrantVoider voids every grant a webhook has (ADR-0069 decision 14). The
// grant store comes with stories 11 to 13; until it is composed there is
// nothing to void and this is not set. The voider is called BEFORE the owner
// changes, so a failure leaves the owner as it was, and a grant that was voided
// when the change then failed is the safe direction.
type GrantVoider interface {
	VoidWebhookGrants(ctx context.Context, projectID objectids.ProjectID, webhookID uuid.UUID, reason string) error
}

// UseGrantVoider composes the grant store's void operation. Nil is ignored.
func (h *Handler) UseGrantVoider(voider GrantVoider) {
	if h != nil && present(voider) {
		h.grants = voider
	}
}

// grantVoidReasonOwnerChange is the reason a change of owner gives for voiding.
const grantVoidReasonOwnerChange = "owner_change"

// ownerBody is the body of a change of owner.
type ownerBody struct {
	OwnerID objectids.UserID `json:"owner_id"`
}

// ChangeWebhookOwner asks for a change of owner, or makes it at once when the
// administrator makes themself the owner.
func (h *Handler) ChangeWebhookOwner(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	caller, ok := h.seesWebhook(w, r, route, hook)
	if !ok {
		return
	}
	if !caller.Manages {
		writeCodedError(w, http.StatusForbidden, codeManageRequired,
			"only a project administrator may change the owner of a webhook")
		return
	}
	raw, err := readSettingsBody(r)
	var body ownerBody
	if err != nil || len(raw) == 0 || json.Unmarshal(raw, &body) != nil || !body.OwnerID.Valid() {
		writeError(w, http.StatusBadRequest, "`owner_id` must be the id of a member of the project")
		return
	}
	switch {
	case hook.State == webhookStateRevoked:
		writeCodedError(w, http.StatusConflict, codeRevoked, "the webhook is revoked and cannot be changed")
		return
	case hook.State == webhookStatePendingAcceptance:
		writeCodedError(w, http.StatusConflict, codeOwnerChangePending,
			"the webhook already waits for a new owner to accept; cancel the request first")
		return
	case body.OwnerID == hook.OwnerID:
		writeCodedError(w, http.StatusConflict, codeOwnerUnchanged, "this member is already the owner of the webhook")
		return
	}
	if !h.memberMayRun(w, r, route, body.OwnerID) {
		return
	}
	if body.OwnerID == caller.ID {
		// The administrator takes the webhook: no acceptance. The body is read
		// again for the secret a GitLab webhook needs.
		r.Body = io.NopCloser(bytes.NewReader(raw))
		h.takeOwnership(w, r, route, hook, caller.ID, takeOptions{audit: webhookActionOwnerAccepted})
		return
	}
	requested, err := h.requestOwnerChange(r.Context(), route.schema, hook.ID, body.OwnerID, caller.ID)
	if h.failWebhookWrite(w, err, "ask for a change of owner") {
		return
	}
	h.annotateWebhook(r, webhookActionOwnerRequested, requested, route.projectID)
	h.writeWebhook(w, r, http.StatusOK, requested)
}

// memberMayRun checks that the member who would own the webhook holds the run
// permission. It answers the refusal itself.
func (h *Handler) memberMayRun(w http.ResponseWriter, r *http.Request, route webhookRoute, member objectids.UserID) bool {
	allowed, err := HoldsRunPermission(r.Context(), h.permissions, route.projectID, member)
	if err != nil {
		h.log().Error("pipelinetriggers: the run permission of a new owner could not be read", "err", err)
		writeError(w, http.StatusServiceUnavailable, "the permission could not be checked")
		return false
	}
	if !allowed {
		writeCodedError(w, http.StatusUnprocessableEntity, codeNewOwnerCannotRun,
			"this member cannot run the agent or pipeline in this project, so cannot own a webhook for it")
		return false
	}
	return true
}

// requestOwnerChange moves the webhook to pending_acceptance, under the row's
// lock. A suspended webhook leaves suspended, so its two columns are cleared
// as the table's CHECK requires; the state it had is kept for a decline.
func (h *Handler) requestOwnerChange(
	ctx context.Context, schema string, id uuid.UUID, newOwner, requestedBy objectids.UserID,
) (webhookRow, error) {
	hook, err := scanWebhook(h.pool.QueryRow(ctx, fmt.Sprintf(`
UPDATE %s.inbound_webhooks
   SET owner_change_previous_state = state,
       state = 'pending_acceptance',
       pending_owner_id = $2::uuid,
       owner_change_requested_by = $3::uuid,
       owner_change_requested_at = now(),
       suspended_at = NULL, suspended_reason = NULL
 WHERE id = $1::uuid AND state IN ('active', 'paused', 'suspended')
RETURNING %s`, schema, webhookColumns), id.String(), newOwner, requestedBy))
	return h.afterGuardedWrite(ctx, schema, id, hook, err)
}

// takeOptions says how a change of owner is taken.
type takeOptions struct {
	// requirePending is an acceptance: the webhook must wait for this member.
	requirePending bool
	// audit is the action of the audit row of the request.
	audit string
}

// takeOwnership makes newOwner the owner now: the connections are checked, the
// grants are voided, and in one write the owner changes, the approval setting
// goes back to notify_and_wait, the state becomes active and the secret is
// regenerated with no overlap. The new secret is shown once, in the answer.
func (h *Handler) takeOwnership(
	w http.ResponseWriter, r *http.Request, route webhookRoute, hook webhookRow,
	newOwner objectids.UserID, options takeOptions,
) {
	if h.vault == nil {
		writeError(w, http.StatusServiceUnavailable, "the credential store is not available on this deployment")
		return
	}
	change, ok := h.parseSecretChange(w, r, hook, true)
	if !ok {
		return
	}
	change.NewOwner, change.RequirePending = newOwner, options.requirePending
	if h.connectionsRefused(w, r, route.projectID, hook.VersionID, newOwner) {
		return
	}
	if h.grants != nil {
		if err := h.grants.VoidWebhookGrants(r.Context(), route.projectID, hook.ID, grantVoidReasonOwnerChange); err != nil {
			h.log().Error("pipelinetriggers: the grants of a webhook could not be voided", "err", err)
			writeError(w, http.StatusServiceUnavailable, "the grants of this webhook could not be voided; nothing changed")
			return
		}
	}
	updated, secret, stale, err := h.writeSecret(r.Context(), route.schema, hook.ID, change)
	switch {
	case errors.Is(err, errSecretUnreadable):
		writeCodedError(w, http.StatusConflict, codeSecretUnreadable,
			"the stored secret of this webhook could not be read; regenerate the secret")
		return
	case h.failWebhookWrite(w, err, "change the owner of a webhook"):
		return
	}
	h.deleteWebhookSecrets(r.Context(), stale)
	h.annotateWebhook(r, options.audit, updated, route.projectID)
	h.recordWebhookEvent(r, webhookActionRegenerate, updated, route.projectID)
	view := h.webhookViewOf(r.Context(), updated, time.Now())
	writeJSON(w, http.StatusOK, withWebhookSecret(view, secret))
}

// recordWebhookEvent writes one more audit row for a request that is two
// things at once (an owner change that also regenerates the secret). The
// request's own row comes from annotateWebhook.
func (h *Handler) recordWebhookEvent(r *http.Request, action string, hook webhookRow, projectID objectids.ProjectID) {
	if h.recorder == nil {
		return
	}
	statusCode := int32(http.StatusOK)
	event := audit.Event{
		Timestamp:  time.Now().UTC(),
		EventType:  audit.EventTypeAPI,
		Action:     action,
		HTTPMethod: r.Method,
		HTTPRoute:  r.URL.Path,
		StatusCode: &statusCode,
		EntityType: auditEntityType(hook.TargetKind),
		EntityName: hook.ID.String(),
		ProjectID:  &projectID,
	}
	if hook.VersionID.Valid() {
		event.EntityGUID = audit.GUID(hook.VersionID)
	}
	if user, ok := h.actorOf(r); ok {
		event.UserGUID = audit.UserGUID(user)
	}
	h.recorder.Record(r.Context(), event)
}

// actorOf reads the caller of a request without answering.
func (*Handler) actorOf(r *http.Request) (objectids.UserID, bool) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		return objectids.UserID{}, false
	}
	return user.OwningUserID()
}

// AcceptWebhookOwner is the answer yes of the member who was made owner.
func (h *Handler) AcceptWebhookOwner(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	caller, ok := h.callerOf(w, r, route)
	if !ok {
		return
	}
	if !caller.isPendingOwner(hook) {
		h.refuseOwnerAnswer(w, hook, caller)
		return
	}
	// The permission is read again: the member may have lost it since the request.
	if !h.memberMayRun(w, r, route, caller.ID) {
		return
	}
	h.takeOwnership(w, r, route, hook, caller.ID, takeOptions{requirePending: true, audit: webhookActionOwnerAccepted})
}

// DeclineWebhookOwner is the answer no of the member who was made owner.
func (h *Handler) DeclineWebhookOwner(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	caller, ok := h.callerOf(w, r, route)
	if !ok {
		return
	}
	if !caller.isPendingOwner(hook) {
		h.refuseOwnerAnswer(w, hook, caller)
		return
	}
	h.endOwnerRequest(w, r, route, hook, webhookActionOwnerDeclined)
}

// CancelWebhookOwnerChange withdraws a request.
func (h *Handler) CancelWebhookOwnerChange(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	caller, ok := h.seesWebhook(w, r, route, hook)
	if !ok {
		return
	}
	if !caller.Manages {
		writeCodedError(w, http.StatusForbidden, codeManageRequired,
			"only a project administrator may cancel a request to change an owner")
		return
	}
	if hook.State != webhookStatePendingAcceptance {
		writeCodedError(w, http.StatusConflict, codeNoOwnerChangePending, "the webhook has no request to change its owner")
		return
	}
	h.endOwnerRequest(w, r, route, hook, webhookActionOwnerCancelled)
}

// refuseOwnerAnswer answers a member who is not the one that must answer: the
// same 404 as no webhook for a member who sees nothing, 409 when nothing
// waits, and 403 for a member who sees the webhook but is not the new owner.
func (h *Handler) refuseOwnerAnswer(w http.ResponseWriter, hook webhookRow, caller webhookCaller) {
	switch {
	case !caller.sees(hook):
		writeError(w, http.StatusNotFound, "no such webhook in this project")
	case hook.State != webhookStatePendingAcceptance:
		writeCodedError(w, http.StatusConflict, codeNoOwnerChangePending, "the webhook has no request to change its owner")
	default:
		writeCodedError(w, http.StatusForbidden, codeNotOwner, "only the member who was asked may answer this request")
	}
}

// endOwnerRequest returns the webhook to its earlier state, or to suspended
// when its former owner no longer has access. Nothing is regenerated.
func (h *Handler) endOwnerRequest(
	w http.ResponseWriter, r *http.Request, route webhookRoute, hook webhookRow, action string,
) {
	stillAllowed, err := HoldsRunPermission(r.Context(), h.permissions, route.projectID, hook.OwnerID)
	if err != nil {
		h.log().Error("pipelinetriggers: the access of the former owner could not be read", "err", err)
		writeError(w, http.StatusServiceUnavailable, "the permission could not be checked")
		return
	}
	restored, err := h.restoreAfterOwnerRequest(r.Context(), route.schema, hook.ID, stillAllowed)
	if h.failWebhookWrite(w, err, "end a request to change an owner") {
		return
	}
	h.annotateWebhook(r, action, restored, route.projectID)
	h.writeWebhook(w, r, http.StatusOK, restored)
}

// restoreAfterOwnerRequest ends a request under the row's lock. The state goes
// back to what it was when the former owner still has access, and to
// suspended when not, or when it was suspended.
func (h *Handler) restoreAfterOwnerRequest(
	ctx context.Context, schema string, id uuid.UUID, formerOwnerMayRun bool,
) (webhookRow, error) {
	var restored webhookRow
	err := pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		before, err := scanWebhook(tx.QueryRow(ctx, fmt.Sprintf(
			`SELECT %s FROM %s.inbound_webhooks WHERE id = $1::uuid FOR UPDATE`, webhookColumns, schema), id.String()))
		if err != nil {
			return err
		}
		if before.State != webhookStatePendingAcceptance {
			return errWebhookState{state: before.State}
		}
		target := webhookStateSuspended
		if previous := before.OwnerChangePreviousState; previous != nil && formerOwnerMayRun &&
			(*previous == webhookStateActive || *previous == webhookStatePaused) {
			target = *previous
		}
		restored, err = scanWebhook(tx.QueryRow(ctx, fmt.Sprintf(`
UPDATE %s.inbound_webhooks
   SET state = $2::varchar,
       suspended_at = CASE WHEN $2::varchar = 'suspended' THEN now() ELSE NULL END,
       suspended_reason = CASE WHEN $2::varchar = 'suspended' THEN $3::varchar ELSE NULL END,
       pending_owner_id = NULL, owner_change_requested_by = NULL,
       owner_change_requested_at = NULL, owner_change_previous_state = NULL
 WHERE id = $1::uuid
RETURNING %s`, schema, webhookColumns), id.String(), target, webhookSuspendedOwnerAccess))
		return err
	})
	return restored, err
}
