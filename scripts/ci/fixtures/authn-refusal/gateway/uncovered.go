// Package fixture: the gateway edge identity refusal (403) without a signal.
package fixture

import "net/http"

// Handler is a gateway handler.
type Handler struct{}

// Serve refuses a request whose identity did not verify.
func (h *Handler) Serve(w http.ResponseWriter, r *http.Request, verified bool) {
	if !verified {
		writeIdentityRefusal(w)
		return
	}
	w.WriteHeader(http.StatusOK)
}
