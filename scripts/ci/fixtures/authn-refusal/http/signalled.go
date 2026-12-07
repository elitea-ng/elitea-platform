// Package fixture: the same HTTP 401 writer with a signal call.
package fixture

import (
	"net/http"

	"example.invalid/internal/accesssignal"
)

// Refuse answers a request without a credential.
func Refuse(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") == "" {
		accesssignal.Emit(r.Context(), accesssignal.Request(r, accesssignal.Refusal{Kind: accesssignal.KindAuthnFailed}))
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
