package observability

// OTLP over gRPC with mutual TLS (ADR-0058 §11, E8.6b2).
//
// The collector here is a real gRPC server that serves the OTLP trace
// service and requires a client certificate (tls.RequireAndVerifyClientCert),
// as the chart's collector does with otelCollector.mtls.enabled. The tests
// show that a span reaches it with a client certificate, that a run without
// one is refused and reports the error with no byte sent in the clear, that
// a certificate renewed on disk is presented on the next connection, and
// which variable combinations start and which refuse to.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
)

// testCA is a throwaway certificate authority.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

// newSerial is a random certificate serial number.
func newSerial(t *testing.T) *big.Int {
	t.Helper()
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatal(err)
	}
	return serial
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          newSerial(t),
		Subject:               pkix.Name{CommonName: "observability test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testCA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// issue returns a PEM certificate and key signed by the CA: a server
// certificate for 127.0.0.1, or a client certificate named commonName.
func (ca *testCA) issue(t *testing.T, commonName string, server bool) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: newSerial(t),
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	if server {
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		template.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// clientFiles writes the CA and a client pair named commonName into dir and
// returns their paths.
func clientFiles(t *testing.T, dir string, ca *testCA, commonName string) (caFile, certFile, keyFile string) {
	t.Helper()
	caFile = filepath.Join(dir, "ca.crt")
	certFile = filepath.Join(dir, "tls.crt")
	keyFile = filepath.Join(dir, "tls.key")
	certPEM, keyPEM := ca.issue(t, commonName, false)
	writeFile(t, caFile, ca.pem)
	writeFile(t, certFile, certPEM)
	writeFile(t, keyFile, keyPEM)
	return caFile, certFile, keyFile
}

// firstBytes records the first byte each accepted connection sent: 0x16 is a
// TLS handshake record, anything else would be plaintext.
type firstBytes struct {
	net.Listener
	mu    sync.Mutex
	bytes []byte
}

func (l *firstBytes) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &recordingConn{Conn: conn, record: l.record}, nil
}

func (l *firstBytes) record(b byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.bytes = append(l.bytes, b)
}

func (l *firstBytes) seen() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]byte(nil), l.bytes...)
}

type recordingConn struct {
	net.Conn
	once   sync.Once
	record func(byte)
}

func (c *recordingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.once.Do(func() { c.record(p[0]) })
	}
	return n, err
}

// collector is an OTLP trace service that requires a client certificate.
type grpcCollector struct {
	collectortrace.UnimplementedTraceServiceServer
	mu       sync.Mutex
	spans    []string
	peers    []string
	listener *firstBytes
	endpoint string
}

func (c *grpcCollector) Export(ctx context.Context, request *collectortrace.ExportTraceServiceRequest) (*collectortrace.ExportTraceServiceResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p, ok := peer.FromContext(ctx); ok {
		if info, ok := p.AuthInfo.(credentials.TLSInfo); ok && len(info.State.PeerCertificates) > 0 {
			c.peers = append(c.peers, info.State.PeerCertificates[0].Subject.CommonName)
		}
	}
	for _, resource := range request.GetResourceSpans() {
		for _, scope := range resource.GetScopeSpans() {
			for _, span := range scope.GetSpans() {
				c.spans = append(c.spans, span.GetName())
			}
		}
	}
	return &collectortrace.ExportTraceServiceResponse{}, nil
}

func (c *grpcCollector) received() (spans, peers []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.spans...), append([]string(nil), c.peers...)
}

func startCollector(t *testing.T, ca *testCA) *grpcCollector {
	t.Helper()
	certPEM, keyPEM := ca.issue(t, "collector", true)
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	clients := x509.NewCertPool()
	clients.AddCert(ca.cert)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	recording := &firstBytes{Listener: listener}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{pair},
		ClientCAs:    clients,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS12,
	})))
	c := &grpcCollector{listener: recording, endpoint: "https://" + listener.Addr().String()}
	collectortrace.RegisterTraceServiceServer(server, c)
	go func() { _ = server.Serve(recording) }()
	t.Cleanup(server.Stop)
	return c
}

// noRetry makes the gRPC exporter report the first failure: the SDK's own
// retry would otherwise run to the context deadline.
func noRetry(t *testing.T) {
	t.Helper()
	previous := newGRPCTraceExporter
	newGRPCTraceExporter = func(ctx context.Context, opts ...otlptracegrpc.Option) (*otlptrace.Exporter, error) {
		return previous(ctx, append(opts, otlptracegrpc.WithRetry(otlptracegrpc.RetryConfig{Enabled: false}))...)
	}
	t.Cleanup(func() { newGRPCTraceExporter = previous })
}

func TestGRPCExporterDeliversTheSpanOverMutualTLS(t *testing.T) {
	restoreGlobals(t)
	ca := newTestCA(t)
	server := startCollector(t, ca)
	caFile, certFile, keyFile := clientFiles(t, t.TempDir(), ca, "elitea-main")

	ctx := context.Background()
	provider, err := New(ctx, Config{
		ServiceName:           "observability-grpc-test",
		OTLPEndpoint:          server.endpoint,
		OTLPProtocol:          ProtocolGRPC,
		OTLPCertificate:       caFile,
		OTLPClientCertificate: certFile,
		OTLPClientKey:         keyFile,
		Enabled:               true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, span := otel.Tracer("observability-grpc-test").Start(ctx, "grpc-span")
	span.End()
	flushCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := provider.Shutdown(flushCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	spans, peers := server.received()
	if len(spans) != 1 || spans[0] != "grpc-span" {
		t.Fatalf("the collector received spans %v, want [grpc-span]", spans)
	}
	if len(peers) != 1 || peers[0] != "elitea-main" {
		t.Fatalf("the collector saw client certificates %v, want [elitea-main]", peers)
	}
	for _, b := range server.listener.seen() {
		if b != 0x16 {
			t.Fatalf("a connection opened with byte %#x, not a TLS handshake", b)
		}
	}
}

func TestGRPCExporterWithoutAClientCertificateIsRefusedAndNeverSendsPlaintext(t *testing.T) {
	noRetry(t)
	ca := newTestCA(t)
	server := startCollector(t, ca)
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	writeFile(t, caFile, ca.pem)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	exporter, endpoint, err := buildTraceExporter(ctx, Config{
		OTLPEndpoint:    server.endpoint,
		OTLPProtocol:    ProtocolGRPC,
		OTLPCertificate: caFile,
		Enabled:         true,
	})
	if err != nil || exporter == nil {
		t.Fatalf("buildTraceExporter: exporter %v, err %v", exporter, err)
	}
	if !strings.HasPrefix(endpoint, "https://") {
		t.Fatalf("endpoint %q, want https", endpoint)
	}
	t.Cleanup(func() { _ = exporter.Shutdown(context.Background()) })

	spans := tracetest.SpanStubs{{Name: "refused-span"}}.Snapshots()
	if err := exporter.ExportSpans(ctx, spans); err == nil {
		t.Fatal("the export succeeded with no client certificate")
	}
	if received, _ := server.received(); len(received) != 0 {
		t.Fatalf("the collector received %v from a client with no certificate", received)
	}
	seen := server.listener.seen()
	if len(seen) == 0 {
		t.Fatal("the exporter never connected: the refusal proves nothing")
	}
	for _, b := range seen {
		if b != 0x16 {
			t.Fatalf("a connection opened with byte %#x: the exporter fell back to plaintext", b)
		}
	}
}

// The exporter's TLS configuration re-reads the pair on every handshake: two
// real handshakes against a server that requires a client certificate, with
// the files replaced between them, present the two certificates.
func TestGRPCClientCertificateRenewedOnDiskIsUsedByTheNextConnection(t *testing.T) {
	ca := newTestCA(t)
	dir := t.TempDir()
	caFile, certFile, keyFile := clientFiles(t, dir, ca, "before-renewal")
	conf, err := Config{
		OTLPCertificate:       caFile,
		OTLPClientCertificate: certFile,
		OTLPClientKey:         keyFile,
	}.grpcClientTLS()
	if err != nil {
		t.Fatalf("grpcClientTLS: %v", err)
	}

	serverPEM, serverKey := ca.issue(t, "collector", true)
	pair, err := tls.X509KeyPair(serverPEM, serverKey)
	if err != nil {
		t.Fatal(err)
	}
	clients := x509.NewCertPool()
	clients.AddCert(ca.cert)
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{pair},
		ClientCAs:    clients,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS12,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	names := make(chan string, 2)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			tlsConn, _ := conn.(*tls.Conn)
			if tlsConn.Handshake() == nil && len(tlsConn.ConnectionState().PeerCertificates) > 0 {
				names <- tlsConn.ConnectionState().PeerCertificates[0].Subject.CommonName
				_, _ = tlsConn.Write([]byte{1})
			}
			_ = tlsConn.Close()
		}
	}()

	connect := func() string {
		t.Helper()
		conn, err := tls.Dial("tcp", listener.Addr().String(), conf)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer func() { _ = conn.Close() }()
		// TLS 1.3 verifies the client certificate after the client's side of
		// the handshake ends: wait for the server's byte.
		if _, err := conn.Read(make([]byte, 1)); err != nil {
			t.Fatalf("the server refused the client certificate: %v", err)
		}
		select {
		case name := <-names:
			return name
		case <-time.After(30 * time.Second):
			t.Fatal("the server recorded no client certificate")
			return ""
		}
	}

	if got := connect(); got != "before-renewal" {
		t.Fatalf("first connection presented %q, want before-renewal", got)
	}
	renewedCert, renewedKey := ca.issue(t, "after-renewal", false)
	writeFile(t, certFile, renewedCert)
	writeFile(t, keyFile, renewedKey)
	if got := connect(); got != "after-renewal" {
		t.Fatalf("the connection after renewal presented %q, want after-renewal", got)
	}
}

// The variables as each deployment shape sets them, through ConfigFromEnv.
func TestTraceExporterConfiguration(t *testing.T) {
	ca := newTestCA(t)
	dir := t.TempDir()
	caFile, certFile, keyFile := clientFiles(t, dir, ca, "elitea-llm-gateway")
	missing := filepath.Join(dir, "missing.crt")

	for name, testCase := range map[string]struct {
		env          map[string]string
		wantEndpoint string // "" with wantErr "": the no-op tracer
		wantErr      []string
	}{
		"the HTTP default (compose stacks) keeps the signal path": {
			env:          map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://otel-collector:4318"},
			wantEndpoint: "http://otel-collector:4318/v1/traces",
		},
		"http/protobuf by name is the default": {
			env:          map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://otel-collector:4318", EnvProtocol: "http/protobuf"},
			wantEndpoint: "http://otel-collector:4318/v1/traces",
		},
		"the gateway with the chart's mTLS variables": {
			env: map[string]string{
				"OTEL_EXPORTER_OTLP_ENDPOINT": "https://elitea-otel-collector:4317",
				EnvProtocol:                   "grpc",
				EnvCertificate:                caFile,
				EnvClientCertificate:          certFile,
				EnvClientKey:                  keyFile,
			},
			wantEndpoint: "https://elitea-otel-collector:4317",
		},
		"the traces protocol wins over the generic one": {
			env: map[string]string{
				"OTEL_EXPORTER_OTLP_ENDPOINT": "http://otel-collector:4317",
				EnvProtocol:                   "http/protobuf",
				EnvTracesProtocol:             "grpc",
			},
			wantEndpoint: "http://otel-collector:4317",
		},
		"gRPC to an external collector with a public certificate (no client pair)": {
			env:          map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://tempo.example.invalid:4317", EnvProtocol: "grpc"},
			wantEndpoint: "https://tempo.example.invalid:4317",
		},
		"gRPC with no endpoint is the no-op tracer": {
			env: map[string]string{EnvProtocol: "grpc"},
		},
		"a client certificate without its key is refused": {
			env: map[string]string{
				"OTEL_EXPORTER_OTLP_ENDPOINT": "https://elitea-otel-collector:4317",
				EnvProtocol:                   "grpc",
				EnvClientCertificate:          certFile,
			},
			wantErr: []string{EnvClientCertificate, EnvClientKey},
		},
		"a client key without its certificate is refused": {
			env: map[string]string{
				"OTEL_EXPORTER_OTLP_ENDPOINT": "https://elitea-otel-collector:4317",
				EnvProtocol:                   "grpc",
				EnvClientKey:                  keyFile,
			},
			wantErr: []string{EnvClientCertificate, EnvClientKey},
		},
		"certificate variables next to a plaintext endpoint are refused": {
			env: map[string]string{
				"OTEL_EXPORTER_OTLP_ENDPOINT": "http://elitea-otel-collector:4317",
				EnvProtocol:                   "grpc",
				EnvCertificate:                caFile,
				EnvClientCertificate:          certFile,
				EnvClientKey:                  keyFile,
			},
			wantErr: []string{"plaintext http"},
		},
		"blank certificate variables next to a plaintext endpoint are unset": {
			env: map[string]string{
				"OTEL_EXPORTER_OTLP_ENDPOINT": "http://otel-collector:4317",
				EnvProtocol:                   "grpc",
				EnvCertificate:                " ",
				EnvClientCertificate:          " ",
				EnvClientKey:                  " ",
			},
			wantEndpoint: "http://otel-collector:4317",
		},
		"an unreadable client certificate fails the boot": {
			env: map[string]string{
				"OTEL_EXPORTER_OTLP_ENDPOINT": "https://elitea-otel-collector:4317",
				EnvProtocol:                   "grpc",
				EnvClientCertificate:          missing,
				EnvClientKey:                  keyFile,
			},
			wantErr: []string{"load the client certificate"},
		},
		"an unreadable CA fails the boot": {
			env: map[string]string{
				"OTEL_EXPORTER_OTLP_ENDPOINT": "https://elitea-otel-collector:4317",
				EnvProtocol:                   "grpc",
				EnvCertificate:                missing,
			},
			wantErr: []string{EnvCertificate},
		},
		"a gRPC endpoint without a scheme is refused": {
			env:     map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "elitea-otel-collector:4317", EnvProtocol: "grpc"},
			wantErr: []string{"https://host:port"},
		},
		"an unsupported protocol is refused": {
			env:     map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://otel-collector:4318", EnvProtocol: "http/json"},
			wantErr: []string{EnvProtocol, "http/json"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, key := range []string{
				"OTEL_SDK_DISABLED", "OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
				EnvProtocol, EnvTracesProtocol, EnvCertificate, EnvClientCertificate, EnvClientKey,
			} {
				t.Setenv(key, testCase.env[key])
			}
			cfg := ConfigFromEnv("observability-config-test", "")
			exporter, endpoint, err := buildTraceExporter(context.Background(), cfg)
			if exporter != nil {
				t.Cleanup(func() { _ = exporter.Shutdown(context.Background()) })
			}
			if len(testCase.wantErr) > 0 {
				if err == nil {
					t.Fatalf("no error; want one naming %v", testCase.wantErr)
				}
				for _, want := range testCase.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("error %q does not name %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("buildTraceExporter: %v", err)
			}
			if endpoint != testCase.wantEndpoint {
				t.Fatalf("endpoint %q, want %q", endpoint, testCase.wantEndpoint)
			}
			if (exporter == nil) != (testCase.wantEndpoint == "") {
				t.Fatalf("exporter %v for endpoint %q", exporter, testCase.wantEndpoint)
			}
		})
	}
}

// An unsupported protocol fails New even with export off, like a bad
// sampler: the typo surfaces at the boot where it was made.
func TestNewRefusesAnUnsupportedProtocolWithExportOff(t *testing.T) {
	restoreGlobals(t)
	_, err := New(context.Background(), Config{ServiceName: "protocol-test", OTLPProtocol: "http/json"})
	if err == nil || !strings.Contains(err.Error(), EnvProtocol) {
		t.Fatalf("New: %v, want an error naming %s", err, EnvProtocol)
	}
}

// A New that fails on the certificate variables installs no provider.
func TestNewWithMismatchedCertificateVariablesInstallsNothing(t *testing.T) {
	restoreGlobals(t)
	before := otel.GetTracerProvider()
	_, err := New(context.Background(), Config{
		ServiceName:           "mismatch-test",
		Enabled:               true,
		OTLPEndpoint:          "https://elitea-otel-collector:4317",
		OTLPProtocol:          ProtocolGRPC,
		OTLPClientCertificate: "/etc/elitea/otel-client/tls.crt",
	})
	if err == nil {
		t.Fatal("New started with a client certificate and no key")
	}
	if otel.GetTracerProvider() != before {
		t.Fatal("a failed New installed a tracer provider")
	}
}
