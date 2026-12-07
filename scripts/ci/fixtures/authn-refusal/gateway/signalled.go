// Package fixture: the same gateway identity refusal with the publish helper.
package fixture

import (
	"net/http"

	"example.invalid/internal/signalpub"
)

// Handler is a gateway handler.
type Handler struct{ signals *signalpub.Publisher }

// Serve refuses a request whose identity did not verify.
func (h *Handler) Serve(w http.ResponseWriter, r *http.Request, verified bool) {
	if !verified {
		writeIdentityRefusal(w)
		h.signals.PublishEdgeRefusal(signalpub.EdgePlaneHTTP, "signature_invalid", "/v1/chat", r.RemoteAddr)
		return
	}
	w.WriteHeader(http.StatusOK)
}
