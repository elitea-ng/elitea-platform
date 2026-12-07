// Package fixture: two types with a method of the same name. Only Gate's
// Authorize signals; Handler calls another type's Authorize.
package fixture

import (
	"net/http"

	"example.invalid/internal/accesssignal"
)

// Gate signals.
type Gate struct{}

// Authorize raises the signal.
func (g *Gate) Authorize(r *http.Request) {
	accesssignal.Emit(r.Context(), accesssignal.Refusal{})
}

// Checker does not signal.
type Checker struct{}

// Authorize checks and signals nothing.
func (c *Checker) Authorize(r *http.Request) bool { return r.Header.Get("Authorization") != "" }

// Handler uses the checker.
type Handler struct{ checker *Checker }

// Serve refuses without a signal.
func (h *Handler) Serve(w http.ResponseWriter, r *http.Request) {
	if !h.checker.Authorize(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}
}
