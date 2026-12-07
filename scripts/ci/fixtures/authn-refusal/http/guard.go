// Package fixture: no-principal guards after the authentication middleware.
package fixture

import (
	"net/http"

	"example.invalid/internal/auth"
)

// List answers 401 when the context holds no principal.
func List(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.UserFromContext(r.Context())
	userID, ok := principal.OwningUserID()
	if !ok || userID <= 0 {
		http.Error(w, "this action needs a signed-in user", http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// Get reads the principal in the if header.
func Get(w http.ResponseWriter, r *http.Request) {
	if _, ok := auth.UserFromContext(r.Context()); !ok {
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusOK)
}
