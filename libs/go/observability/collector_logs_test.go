package observability

// CollectorLogs: the log export to the deployment's own collector (ADR-0058
// §12, E9.1c) follows the gRPC trace exporter's transport rules and is never
// HTTP.

import (
	"context"
	"crypto/tls"
	"strings"
	"testing"
)

func TestCollectorLogsIsOffUnlessGRPC(t *testing.T) {
	for name, cfg := range map[string]Config{
		"disabled":      {Enabled: false, OTLPEndpoint: "https://collector:4317", OTLPProtocol: ProtocolGRPC},
		"no endpoint":   {Enabled: true, OTLPProtocol: ProtocolGRPC},
		"http protobuf": {Enabled: true, OTLPEndpoint: "http://collector:4318"},
		"explicit http": {Enabled: true, OTLPEndpoint: "http://collector:4318", OTLPProtocol: ProtocolHTTPProtobuf},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok, err := cfg.CollectorLogs("scope")
			if err != nil || ok || got.Endpoint != "" {
				t.Fatalf("CollectorLogs = (%+v, %v, %v), want off with no error", got, ok, err)
			}
		})
	}
}

func TestCollectorLogsPlaintextOnlyWithoutCertificates(t *testing.T) {
	cfg := Config{Enabled: true, ServiceName: "svc", OTLPEndpoint: "http://collector:4317", OTLPProtocol: ProtocolGRPC}
	got, ok, err := cfg.CollectorLogs("elitea.client")
	if err != nil || !ok {
		t.Fatalf("plaintext: (%v, %v)", ok, err)
	}
	if got.Endpoint != "http://collector:4317" || got.TLS != nil || got.Protocol != LogsProtocolGRPC || got.ScopeName != "elitea.client" {
		t.Fatalf("plaintext config = %+v", got)
	}

	cfg.OTLPClientCertificate = "/certs/tls.crt"
	if _, ok, err := cfg.CollectorLogs("elitea.client"); err == nil || ok {
		t.Fatalf("certificate variables beside a plaintext endpoint must be refused, got (%v, %v)", ok, err)
	}
}

func TestCollectorLogsHTTPSCarriesTLS(t *testing.T) {
	cfg := Config{Enabled: true, OTLPEndpoint: "https://collector:4317", OTLPProtocol: ProtocolGRPC}
	got, ok, err := cfg.CollectorLogs("elitea.client")
	if err != nil || !ok {
		t.Fatalf("https: (%v, %v)", ok, err)
	}
	if got.Endpoint != "https://collector:4317" || got.TLS == nil {
		t.Fatalf("https config = %+v, want a TLS configuration", got)
	}

	cfg.OTLPClientKey = "/certs/tls.key"
	if _, _, err := cfg.CollectorLogs("elitea.client"); err == nil || !strings.Contains(err.Error(), EnvClientCertificate) {
		t.Fatalf("a key without its certificate must be refused, got %v", err)
	}
}

func TestLogsExporterRefusesTLSOverPlaintextOrHTTP(t *testing.T) {
	ctx := context.Background()
	conf := &tls.Config{MinVersion: tls.VersionTLS12}
	if _, err := NewLogsExporter(ctx, LogsConfig{Endpoint: "http://collector:4317", Protocol: LogsProtocolGRPC, TLS: conf}); err == nil {
		t.Fatal("a TLS configuration with a plaintext gRPC URL must be refused")
	}
	if _, err := NewLogsExporter(ctx, LogsConfig{Endpoint: "https://collector:4318", Protocol: LogsProtocolHTTP, TLS: conf}); err == nil {
		t.Fatal("a TLS configuration on the HTTP protocol must be refused")
	}
	exporter, err := NewLogsExporter(ctx, LogsConfig{Endpoint: "https://collector:4317", Protocol: LogsProtocolGRPC, TLS: conf})
	if err != nil {
		t.Fatalf("https with TLS: %v", err)
	}
	_ = exporter.Shutdown(ctx)
}
