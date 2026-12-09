package llmproxy

// supportref.go — the support reference of a /llm request (ADR-0058
// section 11, E8.4).
//
// Every request gets one reference, "sr-" and 16 hex characters. It is on
// every log line of the request (the logx handler reads it from the
// context), in the X-Elitea-Support-Ref response header, and in the error
// body as error.support_ref, beside error.trace_id when the request was
// traced (E8.20). An operator matches a person's report to the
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
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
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
//
// Beside it goes the trace id of the request's span (ADR-0058 E8.20), which
// the request log's writer read from the request context at admission
// (requestlog.TraceIDReporter). It is the gateway's own server span, a child
// of elitea-main's call; a request with no valid span context carries none,
// and no header is added for it. A writer wrapped by a later middleware is
// looked through by its Unwrap method, the convention http.ResponseController
// follows, so a wrapper keeps the trace id as long as it can be unwrapped.
func withSupportRef(w http.ResponseWriter, body openAIError) openAIError {
	if body.Error.SupportRef == "" {
		body.Error.SupportRef = w.Header().Get(SupportRefHeader)
	}
	if body.Error.TraceID == "" && body.Error.SupportRef != "" {
		body.Error.TraceID = reportedTraceID(w)
	}
	return body
}

// maxUnwrap bounds the walk through wrapped writers, so a writer whose Unwrap
// returns itself cannot loop.
const maxUnwrap = 16

// reportedTraceID is the trace id of the first writer in w's Unwrap chain
// that reports one, or "" when none does.
func reportedTraceID(w http.ResponseWriter) string {
	for range maxUnwrap {
		if reporter, ok := w.(requestlog.TraceIDReporter); ok {
			return reporter.TraceID()
		}
		wrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return ""
		}
		w = wrapper.Unwrap()
		if w == nil {
			return ""
		}
	}
	return ""
}
