package middleware

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

var (
	requestDuration metric.Float64Histogram
	requestsTotal   metric.Int64Counter
	activeRequests  metric.Int64UpDownCounter
)

func init() {
	meter := otel.Meter("elitea-main")

	requestDuration, _ = meter.Float64Histogram(
		"http.server.request.duration",
		metric.WithUnit("s"),
		metric.WithDescription("HTTP request duration in seconds"),
	)
	requestsTotal, _ = meter.Int64Counter(
		"http.server.requests_total",
		metric.WithDescription("Total HTTP requests"),
	)
	activeRequests, _ = meter.Int64UpDownCounter(
		"http.server.active_requests",
		metric.WithDescription("Number of active HTTP requests"),
	)
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

// Unwrap preserves optional streaming and deadline interfaces for
// http.ResponseController (SSE, HTTP/2 flush, and per-write deadlines).
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Flush makes the recorder an http.Flusher too. A wrapper inside it that
// flushes by asserting http.Flusher on the writer it holds (chi's Compress
// middleware does) would otherwise find none here, and an event stream's
// frames would wait in the server's buffer (the project event stream did).
func (r *statusRecorder) Flush() {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	_ = http.NewResponseController(r.ResponseWriter).Flush()
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.wroteHeader {
		return
	}
	r.wroteHeader = true
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(body []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(body)
}

const unmatchedRoutePattern = "unmatched"

func matchedRoutePattern(r *http.Request) string {
	routeContext := chi.RouteContext(r.Context())
	if routeContext == nil {
		return unmatchedRoutePattern
	}
	pattern := routeContext.RoutePattern()
	if pattern == "" {
		return unmatchedRoutePattern
	}
	return pattern
}

func normalizedHTTPMethod(method string) string {
	switch method {
	case http.MethodConnect,
		http.MethodDelete,
		http.MethodGet,
		http.MethodHead,
		http.MethodOptions,
		http.MethodPatch,
		http.MethodPost,
		http.MethodPut,
		http.MethodTrace:
		return method
	default:
		return "_OTHER"
	}
}

type trustedTraceContextKey struct{}

// WithTrustedTraceContext marks ctx as arriving from an authenticated internal
// transport hop (such as mTLS modelgrpc) whose incoming W3C traceparent and
// tracestate headers may parent the HTTP request span.
func WithTrustedTraceContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, trustedTraceContextKey{}, true)
}

func hasTrustedTraceContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	trusted, _ := ctx.Value(trustedTraceContextKey{}).(bool)
	return trusted
}

func OtelMiddleware(next http.Handler) http.Handler {
	return OtelMiddlewareWithTrust(nil)(next)
}

// # Trace context from a public caller (ADR-0058 section 11, E8.1)
//
// A caller's traceparent continues the caller's trace only when the caller is
// signed in. An anonymous caller may not choose the parent of a trace: its
// header is recorded as a LINK on a new root, never as the parent. Whether a
// caller is signed in is known only after authentication, and authentication
// runs per route group, after this middleware. A started span cannot be
// re-parented, so the decision is made in two steps:
//
//  1. Here, every public request starts a NEW ROOT span (the request span the
//     metrics and the route name are recorded on). When the request carries
//     a valid traceparent, that span context is recorded as a link.
//  2. At successful authentication (serveAuthenticated, the one place every
//     credential path of Auth admits a request, and ContinueClientTrace for an
//     authenticator outside Auth such as the governed MCP inbound), a request that carried a valid
//     traceparent gets a second server span whose remote parent is the
//     caller's span. The handler runs under it, so everything the handler
//     does is in the caller's trace; it links back to the request span. A
//     request that never authenticates (public routes, refused credentials)
//     stays in the new root and never joins the caller's trace.
//
// The sampled flag of a signed-in caller is followed (the parent-based
// sampler always follows a sampled parent, ADR-0058 section 11), so the
// sampler's ratio bounds the traces that START here, not those a signed-in
// client asks to continue; the docs say so.
//
// Only the trace id, the span id and the sampled flag are taken from a public
// caller. tracestate is dropped in both cases: it is free-form vendor data a
// caller would otherwise have carried to every downstream hop. A malformed
// traceparent is ignored (the request gets a plain new root) and never fails
// the request.
//
// An authenticated internal hop (WithTrustedTraceContext, or trustedPeer)
// keeps the full extraction as the parent of the request span, as before.

// clientTrace is the per-request state the two steps share.
type clientTrace struct {
	tracer  trace.Tracer
	method  string
	remote  trace.SpanContext // the caller's span; valid only for a public caller with a valid header
	request trace.SpanContext // the request span (step 1)
	// authenticated is the span step 2 started, ended by OtelMiddleware
	// after it names it with the route.
	authenticated trace.Span
}

type clientTraceKey struct{}

// publicCallerSpanContext reads traceparent from a public caller: trace id,
// span id and sampled flag only. ok is false for an absent or malformed
// header.
func publicCallerSpanContext(header http.Header) (trace.SpanContext, bool) {
	extracted := trace.SpanContextFromContext(
		propagation.TraceContext{}.Extract(context.Background(), propagation.HeaderCarrier(header)))
	if !extracted.IsValid() {
		return trace.SpanContext{}, false
	}
	return trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    extracted.TraceID(),
		SpanID:     extracted.SpanID(),
		TraceFlags: extracted.TraceFlags() & trace.FlagsSampled,
		Remote:     true,
	}), true
}

// ContinueClientTrace is step 2 for an authenticator that does not go
// through Auth (the governed MCP inbound): call it on the context right after
// the credential admitted the request, and serve the handler with the
// returned context.
func ContinueClientTrace(ctx context.Context) context.Context { return continueClientTrace(ctx) }

// continueClientTrace is step 2: called once a credential admitted the
// request. It returns ctx unchanged unless this request is a public one that
// carried a valid traceparent and has not been continued yet (a handler that
// nests a second Auth does not start a third span).
func continueClientTrace(ctx context.Context) context.Context {
	state, ok := ctx.Value(clientTraceKey{}).(*clientTrace)
	if !ok || !state.remote.IsValid() || state.authenticated != nil {
		return ctx
	}
	parent := trace.ContextWithRemoteSpanContext(ctx, state.remote)
	ctx, state.authenticated = state.tracer.Start(parent, state.method+" request",
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithLinks(trace.Link{SpanContext: state.request}),
	)
	return ctx
}

// OtelMiddlewareWithTrust instruments HTTP requests. An authenticated
// internal hop (WithTrustedTraceContext(ctx), or trustedPeer verifying the
// caller's socket peer) parents the request span on its traceparent; a public
// caller follows the two-step rule above.
func OtelMiddlewareWithTrust(trustedPeer func(*http.Request) bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		activeTracer := otel.Tracer("elitea-main")
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// The raw target may contain user, project, token, and execution IDs. Start
			// with a bounded name and replace it with the registered chi pattern only
			// after routing completes.
			method := normalizedHTTPMethod(r.Method)
			var (
				ctx   = r.Context()
				span  trace.Span
				state *clientTrace
			)
			if hasTrustedTraceContext(ctx) || (trustedPeer != nil && trustedPeer(r)) {
				parentCtx := propagation.TraceContext{}.Extract(ctx, propagation.HeaderCarrier(r.Header))
				ctx, span = activeTracer.Start(parentCtx, method+" request", trace.WithSpanKind(trace.SpanKindServer))
			} else {
				options := []trace.SpanStartOption{trace.WithNewRoot(), trace.WithSpanKind(trace.SpanKindServer)}
				state = &clientTrace{tracer: activeTracer, method: method}
				if remote, ok := publicCallerSpanContext(r.Header); ok {
					state.remote = remote
					options = append(options, trace.WithLinks(trace.Link{SpanContext: remote}))
				}
				ctx, span = activeTracer.Start(ctx, method+" request", options...)
				state.request = span.SpanContext()
				ctx = context.WithValue(ctx, clientTraceKey{}, state)
			}
			defer span.End()
			// The authenticated span ends with the request span, a panic
			// included (it is named with the route below on a normal return).
			defer func() {
				if state != nil && state.authenticated != nil {
					state.authenticated.End()
				}
			}()

			activeRequests.Add(ctx, 1)
			defer activeRequests.Add(ctx, -1)

			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			start := time.Now()
			request := r.WithContext(ctx)

			next.ServeHTTP(rec, request)

			duration := time.Since(start).Seconds()
			route := matchedRoutePattern(request)
			attrs := []attribute.KeyValue{
				attribute.String("http.method", method),
				attribute.String("http.route", route),
				attribute.String("http.status_code", strconv.Itoa(rec.status)),
			}

			requestDuration.Record(ctx, duration, metric.WithAttributes(attrs...))
			requestsTotal.Add(ctx, 1, metric.WithAttributes(attrs...))

			span.SetName(method + " " + route)
			span.SetAttributes(attrs...)
			if state != nil && state.authenticated != nil {
				state.authenticated.SetName(method + " " + route)
				state.authenticated.SetAttributes(attrs...)
			}
		})
	}
}
