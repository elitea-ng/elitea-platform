// Package fixture: the literal 401 as a call argument (uncovered), and
// comparisons, which are not writers.
package fixture

import "net/http"

// Refuse answers a request without a credential.
func Refuse(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") == "" {
		w.WriteHeader(401)
		return
	}
}

// Classify reads a provider's answer: comparisons and cases write nothing.
func Classify(resp *http.Response) string {
	if resp.StatusCode == http.StatusUnauthorized {
		return "rejected"
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "refused"
	}
	return ""
}
