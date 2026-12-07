// Package fixture: an HTTP 401 writer without a signal (uncovered).
package fixture

import "net/http"

// Refuse answers a request without a credential.
func Refuse(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
