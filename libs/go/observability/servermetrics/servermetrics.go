// Package servermetrics is the one set of server series the platform's Go
// services expose besides elitea-main (ADR-0058 section 11, E8.8): for each
// server, a request count, an error count and a duration histogram, under
// the same family names in every service. The availability and latency
// alerts read these names, so a rename is a breaking change.
//
//	HTTP servers (a health or admin port):
//	  http_server_requests_total{http_method,http_route,http_status_code}
//	  http_server_errors_total{http_route}                5xx answers
//	  http_server_request_duration_seconds{http_method,http_route,http_status_code}
//	gRPC servers (through grpctrace.WithServerMetrics):
//	  rpc_server_requests_total{rpc_method,rpc_grpc_status_code}
//	  rpc_server_errors_total{rpc_method,rpc_grpc_status_code}   server-side codes
//	  rpc_server_duration_seconds{rpc_method,rpc_grpc_status_code}
//	Proxy servers (the egress proxy's connections):
//	  proxy_server_connections_total{outcome}
//	  proxy_server_errors_total{reason}
//	  proxy_server_connection_duration_seconds{outcome}
//
// The HTTP names and labels are elitea-main's own (internal/api/middleware),
// so one dashboard reads every HTTP server.
//
// Every label is a closed set: a route is a pattern the server registered
// (anything else is "unmatched"), a method is one of the standard methods
// (anything else is "_OTHER"), a gRPC method is one the server serves
// (RPC.Precreate; a call to any other is not recorded) and a proxy outcome or reason is one the caller listed (anything
// else is "other"). No series carries a user, project, run, execution,
// token, host or target. The error series exist at zero from the first
// scrape, so increase() sees the first error.
//
// The instruments are created on a meter provider the caller passes:
// observability.Provider.MeterProvider() in a service, whose Prometheus
// reader the service's metrics endpoint serves. A nil *HTTP, *RPC or
// *Proxy records nothing.
package servermetrics

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
)

// The instrument names. The Prometheus export turns dots into underscores
// and adds the unit suffix ("s" becomes _seconds); a counter already named
// ..._total keeps one suffix.
const (
	HTTPRequests = "http.server.requests_total"
	HTTPErrors   = "http.server.errors_total"
	HTTPDuration = "http.server.request.duration"

	RPCRequests = "rpc.server.requests_total"
	RPCErrors   = "rpc.server.errors_total"
	RPCDuration = "rpc.server.duration"

	ProxyConnections = "proxy.server.connections_total"
	ProxyErrors      = "proxy.server.errors_total"
	ProxyDuration    = "proxy.server.connection.duration"
)

// The label values a request outside the closed sets gets.
const (
	UnmatchedRoute = "unmatched"
	OtherMethod    = "_OTHER"
	OtherValue     = "other"
)

const meterName = "github.com/elitea-ng/elitea-platform/libs/go/observability/servermetrics"

// ForbiddenLabels are label names no series here may carry (the services'
// label tests assert it on the scrape too).
var ForbiddenLabels = []string{"user", "project", "run", "execution", "token", "host", "target"}

// HTTP records the server series of one HTTP handler tree.
type HTTP struct {
	requests metric.Int64Counter
	errors   metric.Int64Counter
	duration metric.Float64Histogram
}

// NewHTTP creates the HTTP instruments on mp and the error series of every
// route in routes (patterns as registered on the mux, with or without a
// method: "GET /healthz" or "/metrics") plus "unmatched", at zero. A nil mp
// returns nil.
func NewHTTP(mp metric.MeterProvider, routes ...string) *HTTP {
	if mp == nil {
		return nil
	}
	meter := mp.Meter(meterName)
	h := &HTTP{}
	h.requests, _ = meter.Int64Counter(HTTPRequests,
		metric.WithDescription("HTTP requests this server answered, by method, route and status code."))
	h.errors, _ = meter.Int64Counter(HTTPErrors,
		metric.WithDescription("HTTP requests this server answered with a 5xx status, by route."))
	h.duration, _ = meter.Float64Histogram(HTTPDuration, metric.WithUnit("s"),
		metric.WithDescription("HTTP request duration in seconds, by method, route and status code."))
	seen := map[string]bool{}
	for _, route := range append(slices.Clone(routes), UnmatchedRoute) {
		route = routeOf(route)
		if seen[route] {
			continue
		}
		seen[route] = true
		h.errors.Add(context.Background(), 0, metric.WithAttributes(attribute.String("http.route", route)))
	}
	return h
}

// statusWriter keeps the status the handler wrote.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(body)
}

// Unwrap keeps http.ResponseController working through the wrapper.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush passes through, so a handler that asserts http.Flusher (a stream)
// keeps working behind the wrapper.
func (w *statusWriter) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// Hijack passes through, for a handler that asserts http.Hijacker.
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

// Handler wraps next, an http.ServeMux (or a handler that serves the
// request it was given to one), and records each request under the pattern
// the mux matched. Pass it the mux itself: the route is read from the
// request's Pattern once the mux has served it.
func (h *HTTP) Handler(next http.Handler) http.Handler {
	if h == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		recorder := &statusWriter{ResponseWriter: w}
		// Recorded in a defer, so a handler that panics is counted too: as
		// the 500 net/http's recovery amounts to when nothing was written.
		// The panic goes on to net/http unchanged.
		defer func() {
			recovered := recover()
			h.record(r, recorder.status, recovered != nil, start)
			if recovered != nil {
				panic(recovered)
			}
		}()
		next.ServeHTTP(recorder, r)
	})
}

// record writes one finished request. status is what the handler wrote (0:
// nothing); panicked says it did not return.
func (h *HTTP) record(r *http.Request, status int, panicked bool, start time.Time) {
	switch {
	case status == 0 && panicked:
		status = http.StatusInternalServerError
	case status == 0:
		status = http.StatusOK
	}
	route := UnmatchedRoute
	if r.Pattern != "" {
		route = routeOf(r.Pattern)
	}
	ctx := r.Context()
	attrs := metric.WithAttributes(
		attribute.String("http.method", Method(r.Method)),
		attribute.String("http.route", route),
		attribute.String("http.status_code", strconv.Itoa(status)),
	)
	h.requests.Add(ctx, 1, attrs)
	h.duration.Record(ctx, time.Since(start).Seconds(), attrs)
	if status >= http.StatusInternalServerError {
		h.errors.Add(ctx, 1, metric.WithAttributes(attribute.String("http.route", route)))
	}
}

// routeOf is a mux pattern without its method ("GET /healthz" → "/healthz").
func routeOf(pattern string) string {
	if _, path, ok := strings.Cut(pattern, " "); ok {
		pattern = strings.TrimSpace(path)
	}
	if pattern == "" {
		return UnmatchedRoute
	}
	return pattern
}

// Method is the method label value: a standard method as it is, anything
// else "_OTHER".
func Method(method string) string {
	switch method {
	case http.MethodConnect, http.MethodDelete, http.MethodGet, http.MethodHead,
		http.MethodOptions, http.MethodPatch, http.MethodPost, http.MethodPut, http.MethodTrace:
		return method
	default:
		return OtherMethod
	}
}

// RPC records the server series of one gRPC server. grpctrace's server
// stats handler feeds it (grpctrace.WithServerMetrics): no interceptor.
type RPC struct {
	requests metric.Int64Counter
	errors   metric.Int64Counter
	duration metric.Float64Histogram
	// served is the method set Precreate was given: a call to any other
	// method compiled into the process is not recorded. Written once,
	// before the server serves; nil (no Precreate) records every call.
	served map[string]bool
}

// ServerErrorCodes are the codes that count as a server error: the server
// failed, not the caller (the codes otelgrpc marks as server span errors).
var ServerErrorCodes = []codes.Code{
	codes.Unknown, codes.DeadlineExceeded, codes.Unimplemented,
	codes.Internal, codes.Unavailable, codes.DataLoss,
}

// NewRPC creates the gRPC instruments on mp. A nil mp returns nil.
func NewRPC(mp metric.MeterProvider) *RPC {
	if mp == nil {
		return nil
	}
	meter := mp.Meter(meterName)
	r := &RPC{}
	r.requests, _ = meter.Int64Counter(RPCRequests,
		metric.WithDescription("gRPC calls this server finished, by method and status code."))
	r.errors, _ = meter.Int64Counter(RPCErrors,
		metric.WithDescription("gRPC calls this server finished with a server-side error code, by method and code."))
	r.duration, _ = meter.Float64Histogram(RPCDuration, metric.WithUnit("s"),
		metric.WithDescription("gRPC call duration in seconds, by method."))
	return r
}

// Precreate writes, at zero, the request series of every status code and
// the error series of every method the server serves
// (grpc.Server.GetServiceInfo, called once every service is registered,
// before Serve), and limits the recorded calls to those methods. The health
// service is left out, as it is from the recorded series.
func (r *RPC) Precreate(services map[string]grpc.ServiceInfo) {
	if r == nil {
		return
	}
	ctx := context.Background()
	r.served = map[string]bool{}
	for service, info := range services {
		if strings.HasPrefix("/"+service+"/", HealthServicePrefix) {
			continue
		}
		for _, method := range info.Methods {
			name := service + "/" + method.Name
			r.served[name] = true
			for code := codes.OK; code <= codes.Unauthenticated; code++ {
				r.requests.Add(ctx, 0, rpcAttributes(name, code))
			}
			for _, code := range ServerErrorCodes {
				r.errors.Add(ctx, 0, rpcAttributes(name, code))
			}
		}
	}
}

// HealthServicePrefix is the path prefix of the gRPC health service, whose
// calls are not recorded: probes would dominate every series.
const HealthServicePrefix = "/grpc.health.v1.Health/"

// Finished records one call to method ("pkg.Service/Method", a method the
// process serves) that ended with code after elapsed.
func (r *RPC) Finished(ctx context.Context, method string, code codes.Code, elapsed time.Duration) {
	if r == nil || (r.served != nil && !r.served[method]) {
		return
	}
	attrs := rpcAttributes(method, code)
	r.requests.Add(ctx, 1, attrs)
	// By method only, as the Rust servers do: one histogram per method.
	r.duration.Record(ctx, elapsed.Seconds(),
		metric.WithAttributes(attribute.String("rpc.method", method)))
	if slices.Contains(ServerErrorCodes, code) {
		r.errors.Add(ctx, 1, attrs)
	}
}

func rpcAttributes(method string, code codes.Code) metric.MeasurementOption {
	return metric.WithAttributes(
		attribute.String("rpc.method", method),
		attribute.String("rpc.grpc.status_code", CodeName(code)),
	)
}

// CodeName is the status code's name as the span attribute spells it
// (google.rpc.Code: INVALID_ARGUMENT), or "UNKNOWN" for a code outside the
// seventeen.
func CodeName(code codes.Code) string {
	if name, ok := codeNames[code]; ok {
		return name
	}
	return "UNKNOWN"
}

var codeNames = map[codes.Code]string{
	codes.OK: "OK", codes.Canceled: "CANCELLED", codes.Unknown: "UNKNOWN",
	codes.InvalidArgument: "INVALID_ARGUMENT", codes.DeadlineExceeded: "DEADLINE_EXCEEDED",
	codes.NotFound: "NOT_FOUND", codes.AlreadyExists: "ALREADY_EXISTS",
	codes.PermissionDenied: "PERMISSION_DENIED", codes.ResourceExhausted: "RESOURCE_EXHAUSTED",
	codes.FailedPrecondition: "FAILED_PRECONDITION", codes.Aborted: "ABORTED",
	codes.OutOfRange: "OUT_OF_RANGE", codes.Unimplemented: "UNIMPLEMENTED",
	codes.Internal: "INTERNAL", codes.Unavailable: "UNAVAILABLE",
	codes.DataLoss: "DATA_LOSS", codes.Unauthenticated: "UNAUTHENTICATED",
}

// Proxy records the server series of a proxy's connections.
type Proxy struct {
	connections metric.Int64Counter
	errors      metric.Int64Counter
	duration    metric.Float64Histogram
	outcomes    []string
	reasons     []string
}

// NewProxy creates the proxy instruments on mp, with outcomes (the closed
// set of how a connection ends) and reasons (the closed set of why one
// failed) as the only label values besides "other"; every connection and
// error series exists at zero. A nil mp returns nil.
func NewProxy(mp metric.MeterProvider, outcomes, reasons []string) *Proxy {
	if mp == nil {
		return nil
	}
	meter := mp.Meter(meterName)
	p := &Proxy{outcomes: slices.Clone(outcomes), reasons: slices.Clone(reasons)}
	p.connections, _ = meter.Int64Counter(ProxyConnections,
		metric.WithDescription("Proxy connections this server finished, by outcome class."))
	p.errors, _ = meter.Int64Counter(ProxyErrors,
		metric.WithDescription("Proxy connections that failed, by reason: a refusal reason or an upstream error."))
	p.duration, _ = meter.Float64Histogram(ProxyDuration, metric.WithUnit("s"),
		metric.WithDescription("Proxy connection duration in seconds, by outcome class."))
	ctx := context.Background()
	for _, outcome := range append(slices.Clone(p.outcomes), OtherValue) {
		p.connections.Add(ctx, 0, metric.WithAttributes(attribute.String("outcome", outcome)))
	}
	for _, reason := range append(slices.Clone(p.reasons), OtherValue) {
		p.errors.Add(ctx, 0, metric.WithAttributes(attribute.String("reason", reason)))
	}
	return p
}

// Finished records one connection that ended with outcome after elapsed. A
// negative elapsed counts the connection and records no duration (one
// refused before it was served).
func (p *Proxy) Finished(ctx context.Context, outcome string, elapsed time.Duration) {
	if p == nil {
		return
	}
	if !slices.Contains(p.outcomes, outcome) {
		outcome = OtherValue
	}
	attrs := metric.WithAttributes(attribute.String("outcome", outcome))
	p.connections.Add(ctx, 1, attrs)
	if elapsed >= 0 {
		p.duration.Record(ctx, elapsed.Seconds(), attrs)
	}
}

// Failed records one failed connection.
func (p *Proxy) Failed(ctx context.Context, reason string) {
	if p == nil {
		return
	}
	if !slices.Contains(p.reasons, reason) {
		reason = OtherValue
	}
	p.errors.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", reason)))
}
