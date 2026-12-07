package proxy

import (
	"context"
	"net/http"
	"slices"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// ConnectionSpan is the name of the one span a proxy request opens (ADR-0058
// section 11, E8.5). The span starts when the request arrives and ends with
// the connection's log line, so a tunnel's span covers the whole tunnel.
const ConnectionSpan = "egress_proxy.connection"

// tracerName is the instrumentation scope of the proxy's spans.
const tracerName = "github.com/elitea-ng/elitea-platform/services/elitea-egress-proxy/internal/proxy"

// The span attributes. Each value comes from a fixed set: the connection's
// mode class, its outcome and its refusal reason. A span never carries the
// destination host, the port, a URL, the run token or a run or project id:
// the sandbox chooses those, and the per-run detail stays in the log line and
// the run summary.
const (
	attrMode    = attribute.Key("egress.mode")
	attrOutcome = attribute.Key("egress.outcome")
	attrReason  = attribute.Key("egress.reason")
)

// The mode classes of a span: the request method itself is the client's text.
const (
	modeConnect = "connect"
	modeForward = "forward"
	modeOther   = "other"
)

// tracer answers the tracer of the proxy's spans: Options.TracerProvider, or
// the process's global one (observability.New installs it; the no-op one
// while trace export is off).
func (s *Server) tracer() trace.Tracer {
	tp := s.opts.TracerProvider
	if tp == nil {
		tp = otel.GetTracerProvider()
	}
	return tp.Tracer(tracerName)
}

// startConnectionSpan opens the request's span. It is always a root span: a
// sandbox is not a platform service, so trace context it sends is never
// read.
func (s *Server) startConnectionSpan(r *http.Request) trace.Span {
	_, span := s.tracer().Start(context.WithoutCancel(r.Context()), ConnectionSpan,
		trace.WithNewRoot(), trace.WithSpanKind(trace.SpanKindServer))
	return span
}

// endConnectionSpan records the connection's bounded outcome on span and
// ends it.
func endConnectionSpan(span trace.Span, rec *record) {
	if !span.IsRecording() {
		span.End()
		return
	}
	attrs := []attribute.KeyValue{attrMode.String(modeClass(rec.mode))}
	if slices.Contains(allOutcomes, rec.outcome) {
		attrs = append(attrs, attrOutcome.String(rec.outcome))
	}
	if rec.reason == ReasonDialFailed || slices.Contains(allReasons, rec.reason) {
		attrs = append(attrs, attrReason.String(rec.reason))
	}
	span.SetAttributes(attrs...)
	if rec.outcome == OutcomeUpstreamError {
		span.SetStatus(codes.Error, OutcomeUpstreamError)
	}
	span.End()
}

// modeClass maps a request method onto the span's fixed mode classes.
func modeClass(method string) string {
	switch method {
	case http.MethodConnect:
		return modeConnect
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions:
		return modeForward
	default:
		return modeOther
	}
}

// finish writes the connection's log line and ends its span.
func (s *Server) finish(rec *record, span trace.Span) {
	s.log(rec)
	s.opts.Metrics.finished(rec.outcome, s.opts.Now().Sub(rec.start))
	endConnectionSpan(span, rec)
}
