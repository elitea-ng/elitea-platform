package pipelinetriggers

// Who may see and manage a webhook (ADR-0069 decisions 7a and 12).
//
// A member sees the webhooks that are their own, and the ones that wait for
// them to accept. A holder of ManagePermission, a project administrator by
// default, sees every webhook of the project.

import (
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ManagePermission is the central permission to see and manage every webhook
// of a project (shared 0438): list all, pause another member's, change an
// owner, resume a suspended webhook, set limits above the platform default and
// cancel a request.
const ManagePermission = "models.applications.webhooks.manage"

// webhookCaller is who calls a webhook route.
type webhookCaller struct {
	ID objectids.UserID
	// Manages is the caller holding ManagePermission in the project.
	Manages bool
}

// callerOf reads the caller and whether they hold ManagePermission. A read of
// the permission that fails is a 503, not a "no".
func (h *Handler) callerOf(w http.ResponseWriter, r *http.Request, route webhookRoute) (webhookCaller, bool) {
	actorID, ok := h.actorID(w, r)
	if !ok {
		return webhookCaller{}, false
	}
	manages, err := holdsPermission(r.Context(), h.permissions, route.projectID, actorID, ManagePermission)
	if err != nil {
		h.log().Error("pipelinetriggers: the webhook management permission of a caller could not be read", "err", err)
		writeError(w, http.StatusServiceUnavailable, "the permission could not be checked")
		return webhookCaller{}, false
	}
	return webhookCaller{ID: actorID, Manages: manages}, true
}

// isOwner reports the caller being the owner of the webhook.
func (c webhookCaller) isOwner(hook webhookRow) bool { return hook.OwnerID == c.ID }

// isPendingOwner reports the caller being the member who must accept.
func (c webhookCaller) isPendingOwner(hook webhookRow) bool {
	return hook.State == webhookStatePendingAcceptance && hook.PendingOwnerID != nil && *hook.PendingOwnerID == c.ID
}

// sees reports whether the caller may read the webhook.
func (c webhookCaller) sees(hook webhookRow) bool {
	return c.Manages || c.isOwner(hook) || c.isPendingOwner(hook)
}

// seesWebhook reads the caller and answers whether they may read this webhook,
// its deliveries, and run it with a sample. It answers the refusal itself: a
// webhook the caller may not see is the same 404 as a webhook that is not
// there, because its address is half of the credential.
func (h *Handler) seesWebhook(
	w http.ResponseWriter, r *http.Request, route webhookRoute, hook webhookRow,
) (webhookCaller, bool) {
	caller, ok := h.callerOf(w, r, route)
	if !ok {
		return webhookCaller{}, false
	}
	if !caller.sees(hook) {
		writeError(w, http.StatusNotFound, "no such webhook in this project")
		return webhookCaller{}, false
	}
	return caller, true
}

// ownerOrManager is the caller of a change the owner makes, and a holder of
// ManagePermission may make too (pause, resume, set limits). The owner needs
// the run permission, as for every change they make; an administrator who is
// not the owner needs none for this, because the webhook keeps running with
// the owner's authority. It answers the refusal itself: another member's
// webhook is a 404 for a member who may not see it, and 403 for one who may.
func (h *Handler) ownerOrManager(
	w http.ResponseWriter, r *http.Request, route webhookRoute, hook webhookRow,
) (webhookCaller, bool) {
	caller, ok := h.callerOf(w, r, route)
	if !ok {
		return webhookCaller{}, false
	}
	if caller.isOwner(hook) {
		if _, ok := h.writer(w, r, route); !ok {
			return webhookCaller{}, false
		}
		return caller, true
	}
	if caller.Manages {
		return caller, true
	}
	writeCodedError(w, http.StatusForbidden, codeNotOwner, "only the owner of a webhook may change it")
	return webhookCaller{}, false
}
