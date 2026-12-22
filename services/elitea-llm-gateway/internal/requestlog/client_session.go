package requestlog

import "net/http"

// headerClientSession is the label a client gives the session its calls belong
// to, for example one Pi session (#4298). elitea-main forwards it with the
// other request headers, NOT with the signed identity.
//
// The log is its only reader. It must never decide authorization, budget or
// routing, and the provider never receives it: a caller can send any value, so
// a decision that reads it is a decision the caller makes.
const headerClientSession = "X-Elitea-Client-Session"

// maxClientSessionLen bounds the label. elitea-main applies the same rule at
// the edge (its internal/llmproxy/client_session.go); it is applied again here
// because the row is written here.
const maxClientSessionLen = 128

// clientSessionColumn is the shared migration 0402 column, a column group of
// its own with its own latch, like traceIDColumn.
const clientSessionColumn = `client_session`

// clientSessionOf is the request's session label, or "" when it has none, has
// more than one, or has a malformed one. The request is served either way.
func clientSessionOf(h http.Header) string {
	values := h.Values(headerClientSession)
	if len(values) != 1 || !validClientSession(values[0]) {
		return ""
	}
	return values[0]
}

// validClientSession reports 1 to 128 characters of A-Z a-z 0-9 . _ : - with a
// letter or a digit first.
func validClientSession(value string) bool {
	if value == "" || len(value) > maxClientSessionLen {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case i > 0 && (c == '.' || c == '_' || c == ':' || c == '-'):
		default:
			return false
		}
	}
	return true
}

// clientSessionArg is a row's bind value: the label, or NULL.
func clientSessionArg(value string) any {
	if !validClientSession(value) {
		return nil
	}
	return value
}

// hasClientSession reports whether a batch holds a row with a label.
func hasClientSession(records []Record) bool {
	for _, record := range records {
		if validClientSession(record.ClientSession) {
			return true
		}
	}
	return false
}
