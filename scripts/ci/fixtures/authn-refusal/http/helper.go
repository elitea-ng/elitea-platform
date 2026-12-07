// Package fixture: a writer helper. With the helper on the exemption file's
// helpers list, its caller Deny is the writer that is checked.
package fixture

import "net/http"

func unauthorized(w http.ResponseWriter) {
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// Deny refuses through the helper and raises no signal.
func Deny(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") == "" {
		unauthorized(w)
	}
}
