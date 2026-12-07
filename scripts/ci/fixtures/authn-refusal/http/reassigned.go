// Package fixture: ok held the principal read, then a token check reused
// it; the 401 after the token check is a refusal, not a no-principal guard.
package fixture

import (
	"net/http"

	"example.invalid/internal/auth"
)

// Verify refuses a bad token after reading the principal.
func Verify(w http.ResponseWriter, r *http.Request) {
	principal, ok := auth.UserFromContext(r.Context())
	_ = principal
	ok = verifyToken(r.Header.Get("X-Token"))
	if !ok {
		http.Error(w, "bad token", http.StatusUnauthorized)
		return
	}
}

func verifyToken(token string) bool { return token != "" }
