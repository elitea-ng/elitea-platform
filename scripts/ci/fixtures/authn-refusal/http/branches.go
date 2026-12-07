// Package fixture: a signal in one branch does not cover a writer in another;
// a conditional signal that falls through to the writer does.
package fixture

import (
	"net/http"

	"example.invalid/internal/accesssignal"
)

// Mixed signals its first refusal only.
func Mixed(w http.ResponseWriter, r *http.Request, expired bool) {
	if r.Header.Get("Authorization") == "" {
		accesssignal.Emit(r.Context(), accesssignal.Refusal{})
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if expired {
		http.Error(w, "expired", http.StatusUnauthorized)
		return
	}
}

// Presented signals when a credential was presented, then refuses.
func Presented(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		accesssignal.Emit(r.Context(), accesssignal.Refusal{})
	}
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}
