package observability

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// logsPath is the OTLP/HTTP path of the logs signal.
const logsPath = "/v1/logs"

// LogsProtocol selects the OTLP transport of a LogsExporter.
type LogsProtocol string

const (
	// LogsProtocolHTTP is OTLP/HTTP with protobuf bodies (port 4318).
	LogsProtocolHTTP LogsProtocol = "http"
	// LogsProtocolGRPC is OTLP/gRPC (port 4317).
	LogsProtocolGRPC LogsProtocol = "grpc"
)

// LogsConfig configures a LogsExporter.
type LogsConfig struct {
	ServiceName    string
	ServiceVersion string
	// Endpoint is the collector's URL. For HTTP it is the BASE URL and the
	// logs path "/v1/logs" is appended, like the traces exporter; for gRPC it
	// is "host:port" or a URL whose scheme picks TLS (https) or plaintext
	// (http).
	Endpoint string
	Protocol LogsProtocol
	// Headers are sent with every request (an API key for a hosted SIEM).
	Headers map[string]string
	// TLS, for gRPC only, is the TLS configuration of the connection: the
	// collector's CA and the client certificate of a mutual TLS hop
	// (Config.CollectorLogs builds it from the standard variables). Set, the
	// endpoint must not be a plaintext http URL, and no fallback to
	// plaintext exists. Nil keeps the exporter's own handling.
	TLS *tls.Config
	// ScopeName is the instrumentation scope of the records; empty is
	// "elitea.audit".
	ScopeName string
	// HTTPClient, for HTTP only, is the client every export is sent with
	// (an egress-guarded transport); nil keeps the exporter's own client.
	HTTPClient *http.Client
	// Dialer, for gRPC only, opens every connection (an egress-guarded
	// dialer); nil keeps the default dialer. With a dialer the target takes
	// the passthrough scheme, so the dialer receives the endpoint's host
	// name and resolves it itself, and gRPC's own HTTP CONNECT proxy is not
	// used (the dialer decides the path). The two fields are protocol
	// exclusive: setting the other one is an error.
	Dialer func(ctx context.Context, addr string) (net.Conn, error)
}

// LogEntry is one log record to export. The audit exporter sends the whole
// evidence envelope as Body and the fields a SIEM filters on as Attributes.
type LogEntry struct {
	// EventName is the OpenTelemetry event name ("elitea.audit.event").
	EventName string
	Time      time.Time
	Severity  otellog.Severity
	// Body is the log body, a JSON document for audit evidence.
	Body       string
	Attributes map[string]string
}

// LogsExporter sends log records to an OTLP collector and tells the caller
// whether the collector accepted them.
//
// Unlike the SDK's batching processor, Export is synchronous and returns the
// transport's error, because a caller that must not lose a record (the audit
// relay) acknowledges its own source only after the collector answered. It is
// safe for concurrent use; calls are serialised.
type LogsExporter struct {
	mu       sync.Mutex
	exporter sdklog.Exporter
	// status records the HTTP status of the collector's last answer (HTTP
	// only; nil for gRPC), so Export can report a refusal by its code.
	status   *statusRecorder
	capture  *captureProcessor
	provider *sdklog.LoggerProvider
	logger   otellog.Logger
}

// NewLogsExporter builds the exporter. It dials lazily: an unreachable
// collector surfaces as an Export error, not here.
func NewLogsExporter(ctx context.Context, cfg LogsConfig) (*LogsExporter, error) {
	if strings.TrimSpace(cfg.Endpoint) == "" {
		return nil, errors.New("observability: OTLP logs endpoint is required")
	}
	var (
		exporter sdklog.Exporter
		status   *statusRecorder
		err      error
	)
	switch cfg.Protocol {
	case LogsProtocolHTTP, "":
		exporter, status, err = newLogsHTTP(ctx, cfg)
	case LogsProtocolGRPC:
		exporter, err = newLogsGRPC(ctx, cfg)
	default:
		return nil, fmt.Errorf("observability: unknown OTLP logs protocol %q (want http or grpc)", cfg.Protocol)
	}
	if err != nil {
		return nil, fmt.Errorf("observability: create OTLP log exporter: %w", err)
	}
	res, err := resource.Merge(resource.Default(), resource.NewSchemaless(
		semconv.ServiceName(cfg.ServiceName),
		semconv.ServiceVersion(cfg.ServiceVersion),
	))
	if err != nil {
		return nil, fmt.Errorf("observability: build resource attributes: %w", err)
	}
	capture := &captureProcessor{}
	provider := sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(capture))
	scope := strings.TrimSpace(cfg.ScopeName)
	if scope == "" {
		scope = "elitea.audit"
	}
	return &LogsExporter{
		exporter: exporter,
		status:   status,
		capture:  capture,
		provider: provider,
		logger:   provider.Logger(scope),
	}, nil
}

func newLogsHTTP(ctx context.Context, cfg LogsConfig) (sdklog.Exporter, *statusRecorder, error) {
	if cfg.TLS != nil {
		return nil, nil, errors.New("observability: LogsConfig.TLS applies to the gRPC protocol only")
	}
	endpoint, err := logsHTTPEndpoint(cfg.Endpoint)
	if err != nil {
		return nil, nil, err
	}
	if cfg.Dialer != nil {
		return nil, nil, errors.New("observability: LogsConfig.Dialer applies to the gRPC protocol only")
	}
	opts := []otlploghttp.Option{otlploghttp.WithEndpointURL(endpoint)}
	if len(cfg.Headers) > 0 {
		opts = append(opts, otlploghttp.WithHeaders(cfg.Headers))
	}
	// The client's transport records each answer's status, so a refusal
	// (401, 403) reaches the caller as a code, not only as text.
	client := &http.Client{Timeout: defaultLogsHTTPTimeout}
	if cfg.HTTPClient != nil {
		copied := *cfg.HTTPClient
		client = &copied
	}
	status := &statusRecorder{base: client.Transport}
	if status.base == nil {
		status.base = http.DefaultTransport
	}
	client.Transport = status
	opts = append(opts, otlploghttp.WithHTTPClient(client))
	// The relay owns retry and backoff; the SDK's own retry would hold the
	// relay's transaction for minutes.
	opts = append(opts, otlploghttp.WithRetry(otlploghttp.RetryConfig{Enabled: false}))
	exporter, err := otlploghttp.New(ctx, opts...)
	return exporter, status, err
}

// defaultLogsHTTPTimeout is the OTLP HTTP exporter's own default timeout,
// kept for the client this package builds.
const defaultLogsHTTPTimeout = 10 * time.Second

// LogsStatusError is an OTLP/HTTP export the collector answered with a
// status outside 2xx. Err is the exporter's error.
type LogsStatusError struct {
	StatusCode int
	Err        error
}

func (e *LogsStatusError) Error() string { return e.Err.Error() }
func (e *LogsStatusError) Unwrap() error { return e.Err }

// statusRecorder is a transport that keeps the status of the last answer.
// Export is serialised, so one exporter has one request at a time.
type statusRecorder struct {
	base http.RoundTripper
	mu   sync.Mutex
	last int
}

func (s *statusRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := s.base.RoundTrip(req)
	if err == nil && resp != nil {
		s.mu.Lock()
		s.last = resp.StatusCode
		s.mu.Unlock()
	}
	return resp, err
}

func (s *statusRecorder) reset() {
	s.mu.Lock()
	s.last = 0
	s.mu.Unlock()
}

func (s *statusRecorder) code() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

func newLogsGRPC(ctx context.Context, cfg LogsConfig) (sdklog.Exporter, error) {
	if cfg.HTTPClient != nil {
		return nil, errors.New("observability: LogsConfig.HTTPClient applies to the HTTP protocol only")
	}
	opts := []otlploggrpc.Option{}
	if cfg.Dialer != nil {
		opts = append(opts, otlploggrpc.WithDialOption(grpc.WithContextDialer(cfg.Dialer)))
	}
	if cfg.TLS != nil {
		// The exporter takes these credentials as they are: the endpoint
		// names the server only, and a handshake that fails is an Export
		// error, never a plaintext retry.
		host, err := grpcLogsHost(cfg.Endpoint)
		if err != nil {
			return nil, err
		}
		opts = append(opts, otlploggrpc.WithEndpoint(dialTarget(host, cfg.Dialer)), otlploggrpc.WithTLSCredentials(credentials.NewTLS(cfg.TLS)))
	} else if cfg.Dialer != nil {
		// The configured dialer must see the host name, not an address the
		// gRPC dns resolver chose (an egress guard checks the name and every
		// address it resolves itself): the target takes the passthrough
		// scheme. The URL's scheme still picks plaintext or TLS.
		host, insecure, err := grpcLogsTarget(cfg.Endpoint)
		if err != nil {
			return nil, err
		}
		opts = append(opts, otlploggrpc.WithEndpoint(dialTarget(host, cfg.Dialer)))
		if insecure {
			opts = append(opts, otlploggrpc.WithInsecure())
		}
	} else if strings.Contains(cfg.Endpoint, "://") {
		opts = append(opts, otlploggrpc.WithEndpointURL(cfg.Endpoint))
	} else {
		opts = append(opts, otlploggrpc.WithEndpoint(cfg.Endpoint))
	}
	if len(cfg.Headers) > 0 {
		opts = append(opts, otlploggrpc.WithHeaders(cfg.Headers))
	}
	opts = append(opts, otlploggrpc.WithRetry(otlploggrpc.RetryConfig{Enabled: false}))
	return otlploggrpc.New(ctx, opts...)
}

// dialTarget is the gRPC target of host: with a configured dialer, the
// passthrough scheme, so the dialer receives host itself.
func dialTarget(host string, dialer func(context.Context, string) (net.Conn, error)) string {
	if dialer == nil {
		return host
	}
	return "passthrough:///" + host
}

// grpcLogsTarget is the host:port of a gRPC endpoint without a TLS
// configuration and whether it is plaintext: "host:port" (TLS, as the
// exporter's default) or an http(s) URL.
func grpcLogsTarget(endpoint string) (string, bool, error) {
	raw := strings.TrimSpace(endpoint)
	if !strings.Contains(raw, "://") {
		return raw, false, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", false, fmt.Errorf("observability: the OTLP logs endpoint %q is not an http(s) URL", raw)
	}
	return parsed.Host, parsed.Scheme == "http", nil
}

// grpcLogsHost is the host:port of a gRPC endpoint with TLS: "host:port" or
// an https URL. A plaintext http URL with a TLS configuration is refused, so
// a deployment never believes it sends over TLS while it does not.
func grpcLogsHost(endpoint string) (string, error) {
	raw := strings.TrimSpace(endpoint)
	if !strings.Contains(raw, "://") {
		return raw, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return "", fmt.Errorf("observability: the OTLP logs endpoint %q is not a URL", raw)
	}
	if parsed.Scheme != "https" {
		return "", fmt.Errorf("observability: the OTLP logs endpoint %q is not https, but a TLS configuration is set", raw)
	}
	return parsed.Host, nil
}

// logsHTTPEndpoint appends the logs path to a base URL, under any prefix the
// base carries (the same rule as the traces endpoint).
func logsHTTPEndpoint(base string) (string, error) {
	parsed, err := url.Parse(base)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", fmt.Errorf("OTLP logs endpoint %q is not an http(s) URL", base)
	}
	parsed.Path = strings.TrimSuffix(parsed.Path, "/") + logsPath
	return parsed.String(), nil
}

// Export sends the entries as one OTLP request and returns nil only when the
// collector accepted it.
func (e *LogsExporter) Export(ctx context.Context, entries []LogEntry) error {
	if e == nil {
		return errors.New("observability: nil logs exporter")
	}
	if len(entries) == 0 {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.capture.reset()
	for _, entry := range entries {
		var rec otellog.Record
		rec.SetEventName(entry.EventName)
		rec.SetTimestamp(entry.Time)
		rec.SetObservedTimestamp(time.Now())
		rec.SetSeverity(entry.Severity)
		rec.SetBody(attribute.StringValue(entry.Body))
		for key, value := range entry.Attributes {
			rec.AddAttributes(attribute.String(key, value))
		}
		e.logger.Emit(ctx, rec)
	}
	records := e.capture.take()
	if len(records) != len(entries) {
		return fmt.Errorf("observability: %d of %d log records were dropped before export", len(entries)-len(records), len(entries))
	}
	if e.status == nil {
		return e.exporter.Export(ctx, records)
	}
	e.status.reset()
	err := e.exporter.Export(ctx, records)
	if code := e.status.code(); err != nil && code != 0 && (code < 200 || code > 299) {
		return &LogsStatusError{StatusCode: code, Err: err}
	}
	return err
}

// Shutdown stops the exporter.
func (e *LogsExporter) Shutdown(ctx context.Context) error {
	if e == nil {
		return nil
	}
	return errors.Join(e.provider.Shutdown(ctx), e.exporter.Shutdown(ctx))
}

// captureProcessor collects the records a LoggerProvider hands it, so the
// exporter can send them synchronously with the resource and scope the
// provider attached.
type captureProcessor struct {
	mu      sync.Mutex
	records []sdklog.Record
}

func (p *captureProcessor) reset() {
	p.mu.Lock()
	p.records = nil
	p.mu.Unlock()
}

func (p *captureProcessor) take() []sdklog.Record {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.records
	p.records = nil
	return out
}

func (p *captureProcessor) OnEmit(_ context.Context, record *sdklog.Record) error {
	p.mu.Lock()
	p.records = append(p.records, record.Clone())
	p.mu.Unlock()
	return nil
}

func (*captureProcessor) Shutdown(context.Context) error   { return nil }
func (*captureProcessor) ForceFlush(context.Context) error { return nil }

var _ sdklog.Processor = (*captureProcessor)(nil)

func (*captureProcessor) Enabled(context.Context, sdklog.EnabledParameters) bool { return true }
