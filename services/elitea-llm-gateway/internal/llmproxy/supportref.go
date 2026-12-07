package llmproxy

// supportref.go — the support reference of a /llm request (ADR-0058
// section 11, E8.4).
//
// Every request gets one reference, "sr-" and 16 hex characters. It is on
// every log line of the request (the logx handler reads it from the
// context), in the X-Elitea-Support-Ref response header, and in the error
// body as error.support_ref. An operator matches a person's report to the
// gateway's lines with it.
//
// The reference is never taken from the request: a client-supplied
// X-Elitea-Support-Ref header is replaced. The one reference the scope
// keeps is the one already on the request context, which only the gRPC
// listener sets (internal/grpcapi): a well-formed reference elitea-main
// sent over the mutually authenticated listener, or one the listener made.

import (
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/gatewaycodes"
)

// SupportRefHeader is the response header that carries the request's
// support reference.
const SupportRefHeader = "X-Elitea-Support-Ref"

// SupportRefScope gives the request its support reference. The router
// (internal/api) mounts it first on the root, so every route, the request
// log and the 404 and 405 answers are covered.
func SupportRefScope(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref := faults.SupportRef(r.Context())
		if !gatewaycodes.ValidSupportRef(ref) {
			ref = faults.NewSupportRef()
		}
		// The header a client sent is never read; the request carries the
		// server's reference from here on.
		r.Header.Set(SupportRefHeader, ref)
		w.Header().Set(SupportRefHeader, ref)
		next.ServeHTTP(w, r.WithContext(faults.WithSupportRef(r.Context(), ref)))
	})
}

// withSupportRef puts the response's support reference into an error body.
// The value is the one SupportRefScope put in the response header, so the
// body and the header can never differ. With no scope (a handler called
// directly) the body carries none.
func withSupportRef(h http.Header, body openAIError) openAIError {
	if body.Error.SupportRef == "" {
		body.Error.SupportRef = h.Get(SupportRefHeader)
	}
	return body
}
