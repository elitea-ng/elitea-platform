package llmproxy

// identity_refusal_signal.go: the security signal of an edge identity
// refusal (ADR-0058 section 3, story E2.4c, issue #2362).
//
// Every handler that refuses a request whose signed identity tuple does not
// verify calls refuseIdentity, the one place that writes the refusal and
// publishes its signal, so a new handler cannot refuse without publishing.
// The answer is unchanged (403 permission_error "invalid identity
// signature", the body as before) and never waits for the signal: the
// publish is a non-blocking fold into the publisher's bucket of the second
// (signalpub.Publisher.PublishEdgeRefusal), published as one
// access.authn_failed per reason and client key per second, with a count,
// on the volume stream.
//
// The reason is the one checkIdentity (identity.go) refused with, the same
// path verifySignature runs: signature_missing, scheme_unsupported (not a
// sha256= value, or a v1 signature next to an execution id),
// signature_invalid or user_id_unreadable (the signature verifies and the user
// header is not the GUID of a user; the body then says so, status 403). The client key
// is the socket peer of the request (r.RemoteAddr: the gRPC peer the bridge
// copies, never a forwarded header). The signal holds no header value, no
// signature and no secret (signalpub/edge_refusal.go).

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

// refuseIdentity answers a request whose identity did not verify and
// publishes the refusal's signal. Every identity refusal writer calls it.
func (h *Handler) refuseIdentity(w http.ResponseWriter, r *http.Request) {
	reason := ""
	if h != nil && r != nil {
		reason = identityRefusalReason(r.Header, h.identitySecret)
	}
	if reason == signalpub.EdgeReasonUserUnreadable {
		writeUserUnreadableRefusal(w)
	} else {
		writeIdentityRefusal(w)
	}
	if h == nil || h.signals == nil || r == nil {
		return
	}
	route := ""
	if rc := chi.RouteContext(r.Context()); rc != nil {
		route = rc.RoutePattern()
	}
	h.signals.PublishEdgeRefusal(signalpub.EdgePlaneHTTP, reason, route, r.RemoteAddr)
}

// identityRefusalReason is the reason the identity headers were refused
// with (checkIdentity). Headers that do verify were refused by a verifier
// other than the signature check (only this package's test seam installs
// one): signature_invalid.
func identityRefusalReason(hdr http.Header, secret []byte) string {
	if _, reason := checkIdentity(hdr, secret); reason != "" {
		return reason
	}
	return signalpub.EdgeReasonSignatureInvalid
}
