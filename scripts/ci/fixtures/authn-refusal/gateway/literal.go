// Package fixture: the gateway identity answer written directly, without the
// helper and without a signal.
package fixture

import "net/http"

// Handler is a gateway handler.
type Handler struct{}

// Serve refuses a request whose identity did not verify.
func (h *Handler) Serve(w http.ResponseWriter, r *http.Request, verified bool) {
	if !verified {
		writeError(w, http.StatusForbidden, "permission_error", "invalid identity signature", "")
	}
}
