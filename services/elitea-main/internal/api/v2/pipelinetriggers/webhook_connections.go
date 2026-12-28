package pipelinetriggers

// The check of the connections of a version before a webhook may run it
// (ADR-0069 decision 13, issue 4552).
//
// A webhook runs with its owner's authority and the owner's credentials, with
// nobody to sign in. So when a webhook is made, when its version moves and
// when a new owner accepts, every connection of the version must work for the
// owner, and a toolkit that needs a person to sign in (a personal or browser
// sign-in) is refused: nobody would be there to do it.

import (
	"context"
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The reasons a connection is refused.
const (
	// ConnectionNotResolved is a credential or a secret it names that does
	// not resolve for the owner.
	ConnectionNotResolved = "not_resolved"
	// ConnectionRejected is a credential the provider rejected.
	ConnectionRejected = "rejected"
	// ConnectionSignInNeeded is a toolkit that needs a person to sign in.
	ConnectionSignInNeeded = "sign_in_needed"
)

// ConnectionProblem is one connection of a version that a run without a person
// cannot use. It carries no value of any credential.
type ConnectionProblem struct {
	ToolID      objectids.ToolkitID `json:"tool_id"`
	ToolkitType string              `json:"toolkit_type"`
	Reason      string              `json:"reason"`
	Message     string              `json:"message"`
}

// ConnectionChecker answers for one version and one owner. An empty answer
// means every connection works. An error means the check could not be made.
type ConnectionChecker interface {
	CheckWebhookConnections(ctx context.Context, projectID objectids.ProjectID, versionID objectids.ApplicationVersionID, ownerID objectids.UserID) ([]ConnectionProblem, error)
}

// UseConnectionChecker wires the connection check. It is called once while
// the router is built, before the first request.
func (h *Handler) UseConnectionChecker(checker ConnectionChecker) {
	if h != nil && present(checker) {
		h.connections = checker
	}
}

// connectionsRefused checks the connections and answers when they are not
// ready. It reports whether the request is finished. With no checker composed
// there is no verdict, and no verdict is not a refusal.
func (h *Handler) connectionsRefused(
	w http.ResponseWriter, r *http.Request, projectID objectids.ProjectID, versionID objectids.ApplicationVersionID, ownerID objectids.UserID,
) bool {
	if h.connections == nil {
		return false
	}
	problems, err := h.connections.CheckWebhookConnections(r.Context(), projectID, versionID, ownerID)
	if err != nil {
		h.log().Error("pipelinetriggers: the connections of a webhook could not be checked", "err", err)
		writeError(w, http.StatusServiceUnavailable, "the connections of this version could not be checked")
		return true
	}
	if len(problems) == 0 {
		return false
	}
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
		"error":       "the owner's connections for this version are not ready for a run without a person",
		"code":        codeConnectionsRefused,
		"connections": problems,
	})
	return true
}
