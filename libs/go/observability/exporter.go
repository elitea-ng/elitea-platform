package observability

// The trace exporter's transport (ADR-0058 §11, E8.6b2).
//
// Telemetry from a service to the collector is an internal hop, so it is
// OTLP over gRPC with mutual TLS when the deployment configures it (the
// chart's otelCollector.mtls.enabled). The compose stacks keep OTLP/HTTP,
// the default, with no change.
//
// Only the standard OpenTelemetry variables are read, so this library, the
// chart and every other OTLP SDK agree on what each one means:
//
//	OTEL_EXPORTER_OTLP_PROTOCOL          http/protobuf (default) or grpc
//	OTEL_EXPORTER_OTLP_TRACES_PROTOCOL   the same, for traces only; wins
//	OTEL_EXPORTER_OTLP_CERTIFICATE       the CA file the collector's certificate chains to
//	OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE  the client certificate file (PEM)
//	OTEL_EXPORTER_OTLP_CLIENT_KEY        its private key file (PEM)

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/url"
	"os"
	"strings"

	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

// The standard exporter variables this package reads besides the endpoints.
const (
	EnvProtocol          = "OTEL_EXPORTER_OTLP_PROTOCOL"
	EnvTracesProtocol    = "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL"
	EnvCertificate       = "OTEL_EXPORTER_OTLP_CERTIFICATE"
	EnvClientCertificate = "OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE"
	EnvClientKey         = "OTEL_EXPORTER_OTLP_CLIENT_KEY"
)

// The protocol values this package exports traces with. http/json, the
// third value the specification names, is refused: no exporter here speaks
// it.
const (
	ProtocolHTTPProtobuf = "http/protobuf"
	ProtocolGRPC         = "grpc"
)

// protocol is the validated OTLPProtocol: http/protobuf when it is empty.
func (c Config) protocol() (string, error) {
	switch strings.ToLower(strings.TrimSpace(c.OTLPProtocol)) {
	case "", ProtocolHTTPProtobuf:
		return ProtocolHTTPProtobuf, nil
	case ProtocolGRPC:
		return ProtocolGRPC, nil
	default:
		return "", fmt.Errorf("observability: %s=%q is not supported: use %q (the default) or %q",
			EnvProtocol, c.OTLPProtocol, ProtocolHTTPProtobuf, ProtocolGRPC)
	}
}

// grpcTarget is the collector a gRPC exporter dials: host:port, and whether
// the hop is TLS. For gRPC the endpoint names the server only, so no signal
// path is appended (the specification); the signal-specific endpoint still
// wins. The scheme decides TLS and is required: "https" is TLS, "http"
// plaintext (the compose stacks), anything else is refused rather than
// guessed.
func (c Config) grpcTarget() (target string, secure bool, err error) {
	raw := strings.TrimSpace(c.OTLPTracesEndpoint)
	if raw == "" {
		raw = strings.TrimSpace(c.OTLPEndpoint)
	}
	return grpcTargetOf(raw)
}

// grpcTargetOf is grpcTarget for one endpoint value.
func grpcTargetOf(raw string) (target string, secure bool, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return "", false, fmt.Errorf("observability: the OTLP/gRPC endpoint %q is not a URL: give https://host:port (TLS) or http://host:port (plaintext)", raw)
	}
	switch parsed.Scheme {
	case "https":
		return parsed.Host, true, nil
	case "http":
		return parsed.Host, false, nil
	default:
		return "", false, fmt.Errorf("observability: the OTLP/gRPC endpoint %q has scheme %q: use https (TLS) or http (plaintext)", raw, parsed.Scheme)
	}
}

// grpcClientTLS is the TLS configuration of the gRPC exporter, or an error
// that names the variables to fix. It is the only place the certificate
// variables are interpreted, so a mismatch fails the boot here and never
// later as a quiet plaintext export.
//
//   - The client certificate and key come as a pair: one without the other
//     is refused.
//   - The pair is loaded once now, so a missing or unreadable file fails the
//     boot, and then again on every TLS handshake (GetClientCertificate):
//     a certificate cert-manager renewed on disk is presented on the next
//     connection with no restart. A handshake whose files cannot be read
//     fails; it never continues without a certificate.
//   - The CA file, when set, is the only root the collector's certificate is
//     verified against; unset, the system roots are (an external collector
//     with a public certificate).
func (c Config) grpcClientTLS() (*tls.Config, error) {
	caFile, certFile, keyFile := c.tlsFiles()
	if (certFile == "") != (keyFile == "") {
		return nil, fmt.Errorf("observability: %s and %s must be set together (one names the client certificate, the other its key); set both, or neither for a server-authenticated connection",
			EnvClientCertificate, EnvClientKey)
	}
	conf := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pem, err := os.ReadFile(caFile) //nolint:gosec // G304: the operator's own CA path
		if err != nil {
			return nil, fmt.Errorf("observability: read %s: %w", EnvCertificate, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("observability: %s holds no PEM certificate", EnvCertificate)
		}
		conf.RootCAs = pool
	}
	if certFile != "" {
		if _, err := tls.LoadX509KeyPair(certFile, keyFile); err != nil {
			return nil, fmt.Errorf("observability: load the client certificate (%s, %s): %w",
				EnvClientCertificate, EnvClientKey, err)
		}
		conf.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			pair, err := tls.LoadX509KeyPair(certFile, keyFile)
			if err != nil {
				return nil, fmt.Errorf("observability: reload the client certificate: %w", err)
			}
			return &pair, nil
		}
	}
	return conf, nil
}

// tlsFiles returns the CA, client certificate and client key paths, trimmed:
// a blank value is unset on every path that reads them.
func (c Config) tlsFiles() (caFile, certFile, keyFile string) {
	return strings.TrimSpace(c.OTLPCertificate), strings.TrimSpace(c.OTLPClientCertificate), strings.TrimSpace(c.OTLPClientKey)
}

// grpcOptions are the gRPC exporter's options, from the validated config.
// With no endpoint it returns nil options and no error: New then uses the
// no-op tracer.
func (c Config) grpcOptions() ([]otlptracegrpc.Option, string, error) {
	target, secure, err := c.grpcTarget()
	if err != nil || target == "" {
		return nil, "", err
	}
	if !secure {
		// Plaintext is the compose stacks' collector. Certificate variables
		// next to a plaintext endpoint mean the operator expects TLS: refuse
		// rather than send the spans in the clear.
		if caFile, certFile, keyFile := c.tlsFiles(); caFile != "" || certFile != "" || keyFile != "" {
			return nil, "", fmt.Errorf("observability: the OTLP/gRPC endpoint is plaintext http, but %s, %s or %s is set: use an https endpoint for TLS, or unset them",
				EnvCertificate, EnvClientCertificate, EnvClientKey)
		}
		// Explicit plaintext credentials: the exporter's own environment
		// handling must not turn this into anything else.
		return []otlptracegrpc.Option{
			otlptracegrpc.WithEndpoint(target),
			otlptracegrpc.WithTLSCredentials(insecure.NewCredentials()),
		}, "http://" + target, nil
	}
	conf, err := c.grpcClientTLS()
	if err != nil {
		return nil, "", err
	}
	// The exporter takes these credentials as they are: no fallback exists
	// to a plaintext connection when a handshake fails.
	return []otlptracegrpc.Option{
		otlptracegrpc.WithEndpoint(target),
		otlptracegrpc.WithTLSCredentials(credentials.NewTLS(conf)),
	}, "https://" + target, nil
}

// newGRPCTraceExporter is otlptracegrpc.New; a test replaces it.
var newGRPCTraceExporter = otlptracegrpc.New

// buildTraceExporter returns the exporter New installs and the endpoint it
// logs, or an empty endpoint when none is configured (New then uses the
// no-op tracer). The HTTP path is the one this package always had,
// tracesEndpoint included.
func buildTraceExporter(ctx context.Context, cfg Config) (sdktrace.SpanExporter, string, error) {
	protocol, err := cfg.protocol()
	if err != nil {
		return nil, "", err
	}
	if protocol == ProtocolGRPC {
		opts, endpoint, err := cfg.grpcOptions()
		if err != nil || endpoint == "" {
			return nil, "", err
		}
		exporter, err := newGRPCTraceExporter(ctx, opts...)
		if err != nil {
			return nil, "", fmt.Errorf("observability: create OTLP/gRPC trace exporter: %w", err)
		}
		return exporter, endpoint, nil
	}
	endpoint := strings.TrimSpace(cfg.tracesEndpoint())
	if endpoint == "" {
		return nil, "", nil
	}
	exporter, err := newTraceExporter(ctx, otlptracehttp.WithEndpointURL(endpoint))
	if err != nil {
		return nil, "", fmt.Errorf("observability: create OTLP trace exporter: %w", err)
	}
	return exporter, endpoint, nil
}

// CollectorLogs is the LogsConfig of a log export to the deployment's own
// collector (ADR-0058 §12: client error reports, E9.1c), with the same
// transport rules as the gRPC trace exporter: OTLP over gRPC, mutual TLS
// from the certificate variables when the endpoint is https, plaintext only
// for an explicit http endpoint with no certificate variable set (the
// compose stacks).
//
// The endpoint is the generic OTEL_EXPORTER_OTLP_ENDPOINT, never the traces
// endpoint (that one names a traces path). ok is false, with no error, when
// the SDK is disabled, no endpoint is set or the protocol is not grpc: an
// internal hop is never added over HTTP, so the caller forwards nothing.
// A certificate mismatch is an error, as it is for traces.
func (c Config) CollectorLogs(scopeName string) (cfg LogsConfig, ok bool, err error) {
	if !c.Enabled {
		return LogsConfig{}, false, nil
	}
	protocol, err := c.protocol()
	if err != nil {
		return LogsConfig{}, false, err
	}
	if protocol != ProtocolGRPC {
		return LogsConfig{}, false, nil
	}
	target, secure, err := grpcTargetOf(c.OTLPEndpoint)
	if err != nil || target == "" {
		return LogsConfig{}, false, err
	}
	cfg = LogsConfig{
		ServiceName:    c.ServiceName,
		ServiceVersion: c.ServiceVersion,
		Protocol:       LogsProtocolGRPC,
		ScopeName:      scopeName,
	}
	if !secure {
		if caFile, certFile, keyFile := c.tlsFiles(); caFile != "" || certFile != "" || keyFile != "" {
			return LogsConfig{}, false, fmt.Errorf("observability: the OTLP/gRPC endpoint is plaintext http, but %s, %s or %s is set: use an https endpoint for TLS, or unset them",
				EnvCertificate, EnvClientCertificate, EnvClientKey)
		}
		cfg.Endpoint = "http://" + target
		return cfg, true, nil
	}
	conf, err := c.grpcClientTLS()
	if err != nil {
		return LogsConfig{}, false, err
	}
	cfg.Endpoint = "https://" + target
	cfg.TLS = conf
	return cfg, true, nil
}
