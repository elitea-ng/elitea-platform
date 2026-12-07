// Package fixture: the identity refusal helper on the helpers list; its call
// is found by the gateway pattern and by the helper rule, and is one writer.
package fixture

import "net/http"

func writeIdentityRefusal(w http.ResponseWriter) { w.WriteHeader(http.StatusForbidden) }

// Serve refuses through the helper with no signal.
func Serve(w http.ResponseWriter, verified bool) {
	if !verified {
		writeIdentityRefusal(w)
	}
}
