package llmproxy

import "net/http"

// HeaderClientSession is the label a client gives the session its model calls
// belong to, for example one Pi session (#4298). The gateway writes it on the
// request-log row, so an operator can group the calls of one session.
//
// It is client input and never more than a label. It is not part of the
// signed identity, and nothing reads it for authorization, budget or routing.
// It is not in stripIdentityHeaders for that reason: it claims no identity.
const HeaderClientSession = "X-Elitea-Client-Session"

// maxClientSessionLen bounds the label. The gateway applies the same rule
// again (internal/requestlog/client_session.go there): the two modules share
// no code.
const maxClientSessionLen = 128

// keepValidClientSession deletes a client session label that is not exactly
// one well-formed value. The model call continues without it: a bad label
// costs a log column, never an answer. It runs before the hop because the
// gateway refuses a request head that carries a control character.
func keepValidClientSession(h http.Header) {
	values := h.Values(HeaderClientSession)
	if len(values) == 0 {
		return
	}
	if len(values) > 1 || !validClientSession(values[0]) {
		h.Del(HeaderClientSession)
	}
}

// validClientSession reports 1 to 128 characters of A-Z a-z 0-9 . _ : - with a
// letter or a digit first. No space, quote, comma or control character passes,
// so the value cannot break a header, a log line or a spreadsheet cell.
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
