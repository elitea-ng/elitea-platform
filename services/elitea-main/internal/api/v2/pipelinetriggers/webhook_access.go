package pipelinetriggers

// Who may see and use a webhook (ADR-0069 decisions 7a and 12).

import (
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// seesWebhook answers whether the caller may read this webhook and its
// deliveries, and run it with a sample. It answers the refusal itself: a
// webhook the caller may not see is the same 404 as a webhook that is not
// there, because its address is half of the credential.
func (h *Handler) seesWebhook(
	w http.ResponseWriter, r *http.Request, _ webhookRoute, hook webhookRow,
) (objectids.UserID, bool) {
	actorID, ok := h.actorID(w, r)
	if !ok {
		return objectids.UserID{}, false
	}
	if hook.OwnerID != actorID {
		writeError(w, http.StatusNotFound, "no such webhook in this project")
		return objectids.UserID{}, false
	}
	return actorID, true
}
