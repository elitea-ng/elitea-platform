// Package grpctrace is the one trace-context option every internal Go gRPC
// server and client of the platform uses (ADR-0058 section 11, E8.6a1).
//
// ServerOption and ClientOption install an otelgrpc stats handler, so an
// internal call is a client span in the caller's trace and a server span,
// its child, in the callee. A stats handler sits outside the interceptor
// chain: the existing order (panic recovery first, then authorisation) is
// unchanged, and a panic that grpcrecover turns into an Internal status ends
// the server span with an error status.
//
// The handlers are deliberately narrower than otelgrpc's defaults:
//
//   - Only W3C traceparent and tracestate cross a hop (propagation.TraceContext),
//     whatever the process's global propagator says. Baggage is never read
//     or written, so no peer can attach key-value data every later hop
//     carries on.
//   - A server reads trace context only from a peer that presented a client
//     certificate the TLS handshake verified against the listener's client
//     CA (an internal service of the platform). Trust here means that CA,
//     not the listener's per-service allowlist: the stats handler runs
//     before the authorisation interceptor, so a CA-signed peer the
//     allowlist then refuses still gets its (refused) call recorded as a
//     span in the trace it sent. Its handler never runs, so nothing it asked
//     for is done in that trace. From any other peer the two metadata keys are removed from
//     the call's incoming metadata before anything reads them: the call
//     starts its own trace, and the handler cannot copy them on either.
//   - A call gets a span only when its method is compiled into this process
//     (the protobuf registry knows it), so span names and the rpc.method
//     attribute come from a fixed set. A peer that calls a method name of
//     its own choosing gets no span, and so cannot add a span name or an
//     attribute value. (grpc-go never ends a span for a method the server
//     does not serve either: it reports no End for it.)
//   - The handlers record no otelgrpc metrics, so nothing here adds an
//     otelgrpc series to the services' metrics listeners (this also removed
//     the otelgrpc client series elitea-main's gateway client wrote once the
//     meter provider was installed, E8.7). A server that opts in with
//     WithServerMetrics gets the bounded series of package servermetrics
//     (ADR-0058 E8.8) from this same handler: a call to a method compiled
//     into the process, health calls excepted, by method and status code.
//   - grpc.health.v1 calls get no span: probes would otherwise start a trace
//     every few seconds.
//   - With the trace export off (the no-op tracer provider observability.New
//     installs), a call that carries no valid trace context costs a map
//     lookup and nothing else: no span, no allocation. A call that does carry
//     one still passes it on, so a hop with export off does not break the
//     trace between two hops that export.
package grpctrace

import (
	"context"
	"crypto/tls"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/elitea-ng/elitea-platform/libs/go/observability/servermetrics"
)

// The only metadata keys a hop carries.
const (
	traceparentKey = "traceparent"
	tracestateKey  = "tracestate"
)

const healthServicePrefix = "/grpc.health.v1.Health/"

// Option configures a handler. WithTracerProvider exists for tests;
// WithServerMetrics is a server's opt-in to the server series.
type Option func(*config)

type config struct {
	tracerProvider trace.TracerProvider
	metrics        *servermetrics.RPC
}

// WithServerMetrics makes a server handler record every call to a method
// compiled into the process (health calls excepted) on m: the request,
// error and duration series of package servermetrics. A client handler
// ignores it. A nil m records nothing.
func WithServerMetrics(m *servermetrics.RPC) Option {
	return func(c *config) { c.metrics = m }
}

// WithTracerProvider makes the handler start its spans on tp instead of the
// global tracer provider.
func WithTracerProvider(tp trace.TracerProvider) Option {
	return func(c *config) { c.tracerProvider = tp }
}

// ServerOption is the trace option of an internal gRPC server.
func ServerOption(opts ...Option) grpc.ServerOption {
	return grpc.StatsHandler(NewServerHandler(opts...))
}

// ClientOption is the trace option of an internal gRPC client connection.
func ClientOption(opts ...Option) grpc.DialOption {
	return grpc.WithStatsHandler(NewClientHandler(opts...))
}

// NewServerHandler is the stats handler ServerOption installs.
func NewServerHandler(opts ...Option) stats.Handler {
	c := newConfig(opts)
	return &handler{server: true, tracerProvider: c.tracerProvider, metrics: c.metrics,
		inner: otelgrpc.NewServerHandler(c.otelgrpcOptions()...)}
}

// NewClientHandler is the stats handler ClientOption installs.
func NewClientHandler(opts ...Option) stats.Handler {
	c := newConfig(opts)
	return &handler{tracerProvider: c.tracerProvider,
		inner: otelgrpc.NewClientHandler(c.otelgrpcOptions()...)}
}

func newConfig(opts []Option) config {
	var c config
	for _, opt := range opts {
		opt(&c)
	}
	return c
}

func (c config) otelgrpcOptions() []otelgrpc.Option {
	options := []otelgrpc.Option{
		otelgrpc.WithPropagators(propagation.TraceContext{}),
		otelgrpc.WithMeterProvider(metricnoop.NewMeterProvider()),
	}
	if c.tracerProvider != nil {
		options = append(options, otelgrpc.WithTracerProvider(c.tracerProvider))
	}
	return options
}

// handler wraps an otelgrpc handler with the rules in the package comment.
type handler struct {
	inner          stats.Handler
	server         bool
	tracerProvider trace.TracerProvider // nil: the global one
	metrics        *servermetrics.RPC   // nil: no server series
}

// metricsKey carries a served call's method and start to its End.
type metricsKey struct{}

type callMetrics struct {
	method string
	start  time.Time
}

// tracedKey marks a call whose TagRPC reached the otelgrpc handler, so
// HandleRPC reaches it for that call only (it would otherwise end a span it
// never started: on a client, the caller's own).
type tracedKey struct{}

func (h *handler) TagRPC(ctx context.Context, info *stats.RPCTagInfo) context.Context {
	if strings.HasPrefix(info.FullMethodName, healthServicePrefix) || !knownMethod(info.FullMethodName) {
		return ctx
	}
	if h.server && h.metrics != nil {
		ctx = context.WithValue(ctx, metricsKey{}, callMetrics{
			method: strings.TrimPrefix(info.FullMethodName, "/"), start: time.Now(),
		})
	}
	if h.server && !verifiedPeer(ctx) {
		ctx = withoutTraceMetadata(ctx)
	}
	if h.exportOff() && !h.carriesTrace(ctx) {
		return ctx
	}
	return context.WithValue(h.inner.TagRPC(ctx, info), tracedKey{}, true)
}

func (h *handler) HandleRPC(ctx context.Context, rs stats.RPCStats) {
	if end, ok := rs.(*stats.End); ok && h.metrics != nil {
		if call, tagged := ctx.Value(metricsKey{}).(callMetrics); tagged {
			h.metrics.Finished(ctx, call.method, status.Code(end.Error), time.Since(call.start))
		}
	}
	if traced, _ := ctx.Value(tracedKey{}).(bool); traced {
		h.inner.HandleRPC(ctx, rs)
	}
}

func (h *handler) TagConn(ctx context.Context, info *stats.ConnTagInfo) context.Context {
	return h.inner.TagConn(ctx, info)
}

func (h *handler) HandleConn(ctx context.Context, cs stats.ConnStats) {
	h.inner.HandleConn(ctx, cs)
}

// exportOff reports whether spans go nowhere: the tracer provider is the
// no-op one observability.New installs when trace export is off.
func (h *handler) exportOff() bool {
	tp := h.tracerProvider
	if tp == nil {
		tp = otel.GetTracerProvider()
	}
	_, off := tp.(tracenoop.TracerProvider)
	return off
}

// carriesTrace reports whether the call has trace context to pass on: the
// caller's span on a client, an incoming traceparent on a server. Neither
// check allocates when there is none.
func (h *handler) carriesTrace(ctx context.Context) bool {
	if h.server {
		return len(metadata.ValueFromIncomingContext(ctx, traceparentKey)) > 0
	}
	return trace.SpanContextFromContext(ctx).IsValid()
}

// verifiedPeer reports whether the call's peer presented a client
// certificate the TLS handshake verified.
func verifiedPeer(ctx context.Context) bool {
	p, ok := peer.FromContext(ctx)
	if !ok || p.AuthInfo == nil {
		return false
	}
	var state tls.ConnectionState
	switch info := p.AuthInfo.(type) {
	case credentials.TLSInfo:
		state = info.State
	case *credentials.TLSInfo:
		state = info.State
	default:
		return false
	}
	return len(state.VerifiedChains) > 0 && len(state.PeerCertificates) > 0
}

// withoutTraceMetadata removes traceparent and tracestate from the call's
// incoming metadata. It allocates only when one of them is there.
func withoutTraceMetadata(ctx context.Context) context.Context {
	if len(metadata.ValueFromIncomingContext(ctx, traceparentKey)) == 0 &&
		len(metadata.ValueFromIncomingContext(ctx, tracestateKey)) == 0 {
		return ctx
	}
	md, _ := metadata.FromIncomingContext(ctx)
	md.Delete(traceparentKey)
	md.Delete(tracestateKey)
	return metadata.NewIncomingContext(ctx, md)
}

// knownMethod reports whether fullMethod names a method compiled into this
// process. The lookups are map reads; nothing is allocated.
func knownMethod(fullMethod string) bool {
	service, method, ok := splitMethod(fullMethod)
	if !ok {
		return false
	}
	descriptor, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(service))
	if err != nil {
		return false
	}
	serviceDescriptor, ok := descriptor.(protoreflect.ServiceDescriptor)
	return ok && serviceDescriptor.Methods().ByName(protoreflect.Name(method)) != nil
}

// splitMethod splits "/package.Service/Method".
func splitMethod(fullMethod string) (string, string, bool) {
	if !strings.HasPrefix(fullMethod, "/") {
		return "", "", false
	}
	service, method, ok := strings.Cut(fullMethod[1:], "/")
	if !ok || service == "" || method == "" || strings.Contains(method, "/") {
		return "", "", false
	}
	if !protoreflect.FullName(service).IsValid() || !protoreflect.Name(method).IsValid() {
		return "", "", false
	}
	return service, method, true
}
