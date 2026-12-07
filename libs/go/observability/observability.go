// Package observability provides shared OpenTelemetry setup helpers for all
// Elitea Go services. It is the replacement for the legacy tracing plugin's
// server-side SDK wiring (legacy/plugins/tracing/): every service that calls
// New with Enabled=true exports its own spans as an OTLP client (HTTP by
// default, gRPC with mutual TLS when configured: exporter.go), batched
// to a collector — the same collector elitea-main's tracing ingest routes
// (internal/api/v2/tracing) proxy browser/worker traces to, so all traces
// land in one place regardless of origin (issue #250).
package observability

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// tracesPath is the OTLP/HTTP path for the traces signal. The spec fixes it,
// and it is what an OTLP/HTTP receiver listens on.
const tracesPath = "/v1/traces"

// Config holds observability configuration.
type Config struct {
	ServiceName    string
	ServiceVersion string
	// OTLPEndpoint is the collector's OTLP/HTTP BASE URL, e.g.
	// "http://otel-collector:4318". It is the generic endpoint, so the signal
	// path is APPENDED to it: this exporter posts to
	// "http://otel-collector:4318/v1/traces".
	//
	// Empty defers to the otlptracehttp exporter's own environment handling,
	// so passing it through explicitly here is a convenience, not the only way
	// to configure it.
	OTLPEndpoint string
	// OTLPTracesEndpoint is the SIGNAL-SPECIFIC endpoint. The spec says it is
	// used VERBATIM — it already names the path — and it wins over
	// OTLPEndpoint. Set it when a collector serves traces somewhere other than
	// the conventional path.
	OTLPTracesEndpoint string
	// OTLPProtocol is OTEL_EXPORTER_OTLP_TRACES_PROTOCOL, else
	// OTEL_EXPORTER_OTLP_PROTOCOL: "http/protobuf" (the default, also when
	// empty) or "grpc" (exporter.go). New refuses any other value.
	OTLPProtocol string
	// OTLPCertificate, OTLPClientCertificate and OTLPClientKey are
	// OTEL_EXPORTER_OTLP_CERTIFICATE, _CLIENT_CERTIFICATE and _CLIENT_KEY:
	// file paths, read by the gRPC exporter (grpcClientTLS). The HTTP
	// exporter keeps its own handling of the same variables.
	OTLPCertificate       string
	OTLPClientCertificate string
	OTLPClientKey         string
	Enabled               bool
	// TracesSampler and TracesSamplerArg are OTEL_TRACES_SAMPLER and
	// OTEL_TRACES_SAMPLER_ARG as read. New validates them and refuses an
	// unknown sampler or a ratio outside 0..1 (see buildSampler). Empty keeps
	// parentbased_always_on.
	TracesSampler    string
	TracesSamplerArg string
	// DroppedInstruments names instruments the Prometheus export leaves out
	// (see exportView). A service sets it for an instrument whose labels
	// would break the bounded-cardinality rule of its metrics listener.
	DroppedInstruments []string
}

// ConfigFromEnv reads the standard OTel environment variables. OTEL_SDK_DISABLED
// is the spec-defined kill switch (https://opentelemetry.io/docs/specs/otel/configuration/sdk-environment-variables/);
// defaulting Enabled to true when it is unset or anything other than "true"
// means a deployment gets traces the moment OTEL_EXPORTER_OTLP_ENDPOINT points
// at a real collector, with no separate opt-in flag to remember.
//
// The two endpoint variables carry the same distinction as the two fields, and
// the OTLP specification defines it: the generic
// OTEL_EXPORTER_OTLP_ENDPOINT gets the signal path appended, and the
// signal-specific OTEL_EXPORTER_OTLP_TRACES_ENDPOINT is used as it stands.
func ConfigFromEnv(serviceName, serviceVersion string) Config {
	return Config{
		ServiceName:           serviceName,
		ServiceVersion:        serviceVersion,
		OTLPEndpoint:          os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"),
		OTLPTracesEndpoint:    os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"),
		OTLPProtocol:          firstSet(os.Getenv(EnvTracesProtocol), os.Getenv(EnvProtocol)),
		OTLPCertificate:       os.Getenv(EnvCertificate),
		OTLPClientCertificate: os.Getenv(EnvClientCertificate),
		OTLPClientKey:         os.Getenv(EnvClientKey),
		Enabled:               os.Getenv("OTEL_SDK_DISABLED") != "true",
		TracesSampler:         os.Getenv(EnvTracesSampler),
		TracesSamplerArg:      os.Getenv(EnvTracesSamplerArg),
	}
}

// firstSet is the first non-blank value, or "".
func firstSet(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// tracesEndpoint is the exact URL the exporter posts spans to.
//
// # The bug this function exists to stop
//
// `otlptracehttp.WithEndpointURL` takes the SIGNAL-SPECIFIC form: it uses the
// URL as given, and a URL with no path is explicitly pinned to "/" so that the
// default signal path is NOT appended (otlpconfig/options.go, WithEndpointURL).
// This package handed it the GENERIC endpoint, "http://otel-collector:4318".
// Every export therefore posted to "http://otel-collector:4318/", the collector
// answered 404, and elitea-main logged
//
//	traces export: failed to send to http://otel-collector:4318/: 404 Not Found
//
// every batch interval, for the life of the process. No span was ever received;
// the noise was the only symptom.
//
// Deriving the URL here, rather than passing the base through, keeps this
// library's behaviour identical to every other OTLP SDK reading the same two
// variables — including the Rust worker in the same compose stack, which lets
// its SDK do the appending.
func (c Config) tracesEndpoint() string {
	if c.OTLPTracesEndpoint != "" {
		return c.OTLPTracesEndpoint
	}
	if c.OTLPEndpoint == "" {
		return ""
	}
	parsed, err := url.Parse(c.OTLPEndpoint)
	if err != nil || parsed.Host == "" {
		// Not a URL this function can extend. Hand it to the exporter as it
		// stands and let the exporter report it.
		return c.OTLPEndpoint
	}
	// A base may carry a path prefix ("http://gateway:4318/otlp"), and the
	// signal path goes UNDER it.
	parsed.Path = strings.TrimSuffix(parsed.Path, "/") + tracesPath
	return parsed.String()
}

// newTraceExporter is otlptracehttp.New; a test replaces it to make the
// exporter fail.
var newTraceExporter = otlptracehttp.New

// Provider wraps the OTel SDK tracer and meter providers. With trace export
// off (Config.Enabled false or no endpoint) the tracer provider is the no-op
// one, so callers never need a nil check; the meter provider is installed
// either way (see newMetricsPipeline).
type Provider struct {
	cfg     Config
	tp      *sdktrace.TracerProvider
	metrics *metricsPipeline
}

// New sets up the OTel SDK and returns a Provider. It installs, process-wide:
//
//   - the W3C trace context propagator (traceparent and tracestate only: no
//     baggage, so a caller cannot attach key-value data that every hop would
//     carry on), unless the process already set one;
//   - a meter provider with a Prometheus reader (MetricsHandler,
//     WriteTextContext), on every install;
//   - the tracer provider, exporting OTLP (HTTP, or gRPC with
//     OTEL_EXPORTER_OTLP_PROTOCOL=grpc) when Enabled and an endpoint
//     is set, the no-op one otherwise (never a default of localhost:4318).
//
// The sampler variables are validated on every install, with trace export
// on or off, so a typo fails the boot where it was made rather than on the
// day a collector is configured.
//
// Call Shutdown on process exit to flush telemetry data.
func New(ctx context.Context, cfg Config) (*Provider, error) {
	if len(otel.GetTextMapPropagator().Fields()) == 0 {
		otel.SetTextMapPropagator(propagation.TraceContext{})
	}

	sampler, err := buildSampler(cfg.TracesSampler, cfg.TracesSamplerArg)
	if err != nil {
		return nil, err
	}
	// Like the sampler, the protocol is checked with export on or off.
	if _, err := cfg.protocol(); err != nil {
		return nil, err
	}

	res, err := resource.Merge(resource.Default(), resource.NewSchemaless(
		semconv.ServiceName(cfg.ServiceName),
		semconv.ServiceVersion(cfg.ServiceVersion),
	))
	if err != nil {
		return nil, fmt.Errorf("observability: build resource attributes: %w", err)
	}

	// Built now, installed only once nothing below can fail: a New that
	// returns an error leaves no global provider behind (instruments bind to
	// the FIRST provider set, so a leaked one would capture them).
	metrics, err := newMetricsPipeline(res, cfg.DroppedInstruments)
	if err != nil {
		return nil, err
	}
	provider := &Provider{cfg: cfg, metrics: metrics}

	if !cfg.Enabled {
		slog.Info("observability: trace export disabled (OTEL_SDK_DISABLED), using the no-op tracer; metrics stay on the local reader")
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		metrics.install()
		return provider, nil
	}

	exporter, endpoint, err := buildTraceExporter(ctx, cfg)
	if err != nil {
		_ = metrics.provider.Shutdown(ctx)
		return nil, err
	}
	if exporter == nil {
		slog.Info("observability: OTLP endpoint unset, using the no-op tracer; metrics stay on the local reader",
			"service", cfg.ServiceName,
		)
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		metrics.install()
		return provider, nil
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sampler),
	)
	otel.SetTracerProvider(tp)
	metrics.install()
	provider.tp = tp

	// The resolved URL, not the base. An operator reading this line is
	// checking where the spans go, and the base does not say.
	slog.Info("observability: initialized",
		"service", cfg.ServiceName,
		"endpoint", endpoint,
		"protocol", protocolOf(cfg),
		"sampler", sampler.Description(),
	)
	return provider, nil
}

// Shutdown flushes and stops all telemetry pipelines.
func (p *Provider) Shutdown(ctx context.Context) error {
	if p == nil {
		return nil
	}
	var errs []error
	if p.tp != nil {
		errs = append(errs, p.tp.Shutdown(ctx))
	}
	if p.metrics != nil {
		errs = append(errs, p.metrics.provider.Shutdown(ctx))
	}
	return errors.Join(errs...)
}

// protocolOf is the validated protocol for the start-up log line.
func protocolOf(cfg Config) string {
	protocol, _ := cfg.protocol()
	return protocol
}
