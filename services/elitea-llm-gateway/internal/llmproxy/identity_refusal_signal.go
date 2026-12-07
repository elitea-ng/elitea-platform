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
// The reason is classified after the refusal from the headers alone:
// signature_missing, scheme_unsupported (not a sha256= value, or a v1
// signature next to an execution id) or signature_invalid. The client key
// is the socket peer of the request (r.RemoteAddr: the gRPC peer the bridge
// copies, never a forwarded header). The signal holds no header value, no
// signature and no secret (signalpub/edge_refusal.go).

import (
	"crypto/hmac"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

// signaturePrefix is the scheme prefix of every identity signature value.
const signaturePrefix = "sha256="

// refuseIdentity answers a request whose identity did not verify and
// publishes the refusal's signal. Every identity refusal writer calls it.
func (h *Handler) refuseIdentity(w http.ResponseWriter, r *http.Request) {
	writeIdentityRefusal(w)
	if h == nil || h.signals == nil || r == nil {
		return
	}
	route := ""
	if rc := chi.RouteContext(r.Context()); rc != nil {
		route = rc.RoutePattern()
	}
	h.signals.PublishEdgeRefusal(signalpub.EdgePlaneHTTP, identityRefusalReason(r.Header, h.identitySecret), route, r.RemoteAddr)
}

// identityRefusalReason classifies a refused identity tuple. It runs only
// after verification failed.
func identityRefusalReason(hdr http.Header, secret []byte) string {
	got := hdr.Get(headerSignature)
	switch {
	case got == "":
		return signalpub.EdgeReasonSignatureMissing
	case !strings.HasPrefix(got, signaturePrefix):
		return signalpub.EdgeReasonSchemeUnsupported
	case len(secret) == 0:
		// Nothing to verify against: a misconfigured gateway.
		return signalpub.EdgeReasonSignatureInvalid
	}
	id := identityFromHeaders(hdr)
	if id.executionID != "" && hmac.Equal([]byte(got), []byte(id.signVersion(secret, signatureVersionV1))) {
		// A valid v1 signature, which does not cover the execution id it
		// came with: the scheme is not accepted for this tuple.
		return signalpub.EdgeReasonSchemeUnsupported
	}
	return signalpub.EdgeReasonSignatureInvalid
}
