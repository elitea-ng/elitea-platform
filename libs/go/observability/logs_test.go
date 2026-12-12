package observability

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	otellog "go.opentelemetry.io/otel/log"
	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	"google.golang.org/protobuf/proto"
)

// collector is an in-process OTLP/HTTP logs receiver.
type collector struct {
	mu       sync.Mutex
	requests []*collogs.ExportLogsServiceRequest
	paths    []string
	status   int
}

func (c *collector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.status != 0 {
		w.WriteHeader(c.status)
		return
	}
	req := &collogs.ExportLogsServiceRequest{}
	if err := proto.Unmarshal(body, req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	c.requests = append(c.requests, req)
	c.paths = append(c.paths, r.URL.Path)
	w.Header().Set("Content-Type", "application/x-protobuf")
	out, _ := proto.Marshal(&collogs.ExportLogsServiceResponse{})
	_, _ = w.Write(out)
}

func TestLogsExporterSendsEnvelopeAsBodyAndAttributes(t *testing.T) {
	c := &collector{}
	srv := httptest.NewServer(c)
	defer srv.Close()

	exp, err := NewLogsExporter(context.Background(), LogsConfig{
		ServiceName: "elitea-main", ServiceVersion: "test", Endpoint: srv.URL + "/otlp/",
		Headers: map[string]string{"x-api-key": "k"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = exp.Shutdown(context.Background()) }()

	at := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	err = exp.Export(context.Background(), []LogEntry{
		{EventName: "elitea.audit.event", Time: at, Severity: otellog.SeverityInfo, Body: `{"schema":"elitea.audit.v1"}`,
			Attributes: map[string]string{"elitea.audit.event_id": "e1"}},
		{EventName: "elitea.audit.event", Time: at, Severity: otellog.SeverityWarn, Body: `{"n":2}`},
	})
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.requests) != 1 {
		t.Fatalf("collector saw %d requests, want 1 (one batch, one request)", len(c.requests))
	}
	if c.paths[0] != "/otlp/v1/logs" {
		t.Fatalf("path = %q, want the logs path appended under the base prefix", c.paths[0])
	}
	rl := c.requests[0].GetResourceLogs()
	if len(rl) != 1 {
		t.Fatalf("resource logs = %d", len(rl))
	}
	var service string
	for _, kv := range rl[0].GetResource().GetAttributes() {
		if kv.GetKey() == "service.name" {
			service = kv.GetValue().GetStringValue()
		}
	}
	if service != "elitea-main" {
		t.Fatalf("service.name = %q", service)
	}
	records := rl[0].GetScopeLogs()[0].GetLogRecords()
	if len(records) != 2 {
		t.Fatalf("records = %d, want 2", len(records))
	}
	if got := records[0].GetBody().GetStringValue(); got != `{"schema":"elitea.audit.v1"}` {
		t.Fatalf("body = %q", got)
	}
	if records[0].GetEventName() != "elitea.audit.event" {
		t.Fatalf("event name = %q", records[0].GetEventName())
	}
	if records[0].GetTimeUnixNano() != uint64(at.UnixNano()) {
		t.Fatalf("time = %d", records[0].GetTimeUnixNano())
	}
	if len(records[0].GetAttributes()) != 1 || records[0].GetAttributes()[0].GetKey() != "elitea.audit.event_id" {
		t.Fatalf("attributes = %v", records[0].GetAttributes())
	}
}

func TestLogsExporterReportsCollectorRejection(t *testing.T) {
	c := &collector{status: http.StatusServiceUnavailable}
	srv := httptest.NewServer(c)
	defer srv.Close()
	exp, err := NewLogsExporter(context.Background(), LogsConfig{ServiceName: "x", Endpoint: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = exp.Shutdown(context.Background()) }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := exp.Export(ctx, []LogEntry{{EventName: "e", Time: time.Now(), Body: "{}"}}); err == nil {
		t.Fatal("a collector 503 must surface as an error, so the caller does not acknowledge the batch")
	}
}

// A collector that refuses the credential (401, 403) is reported with its
// status, so the audit export can pause the sink instead of guessing from
// text (ADR-0058 E4.16).
func TestLogsExporterReportsTheRefusalStatus(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusBadRequest} {
		c := &collector{status: code}
		srv := httptest.NewServer(c)
		exp, err := NewLogsExporter(context.Background(), LogsConfig{ServiceName: "x", Endpoint: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = exp.Export(ctx, []LogEntry{{EventName: "e", Time: time.Now(), Body: "{}"}})
		cancel()
		var status *LogsStatusError
		if !errors.As(err, &status) || status.StatusCode != code {
			t.Fatalf("status %d: err = %v, want a LogsStatusError with the code", code, err)
		}
		_ = exp.Shutdown(context.Background())
		srv.Close()
	}
	// A success after a refusal carries no stale status.
	c := &collector{}
	srv := httptest.NewServer(c)
	defer srv.Close()
	exp, err := NewLogsExporter(context.Background(), LogsConfig{ServiceName: "x", Endpoint: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = exp.Shutdown(context.Background()) }()
	if err := exp.Export(context.Background(), []LogEntry{{EventName: "e", Time: time.Now(), Body: "{}"}}); err != nil {
		t.Fatalf("a 200 answer: %v", err)
	}
}

func TestLogsExporterRejectsBadConfig(t *testing.T) {
	if _, err := NewLogsExporter(context.Background(), LogsConfig{}); err == nil {
		t.Fatal("empty endpoint accepted")
	}
	if _, err := NewLogsExporter(context.Background(), LogsConfig{Endpoint: "collector:4318"}); err == nil {
		t.Fatal("non-URL http endpoint accepted")
	}
	if _, err := NewLogsExporter(context.Background(), LogsConfig{Endpoint: "http://c", Protocol: "udp"}); err == nil {
		t.Fatal("unknown protocol accepted")
	}
}

// countingTransport counts the requests it carries.
type countingTransport struct {
	mu sync.Mutex
	n  int
}

func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	return http.DefaultTransport.RoundTrip(r)
}

// A configured HTTP client carries every export (the audit export's
// egress-guarded transport); a client on the gRPC protocol and a dialer on
// the HTTP protocol are refused rather than ignored.
func TestLogsExporterUsesTheConfiguredClient(t *testing.T) {
	c := &collector{}
	srv := httptest.NewServer(c)
	defer srv.Close()
	transport := &countingTransport{}
	exp, err := NewLogsExporter(context.Background(), LogsConfig{
		ServiceName: "x", Endpoint: srv.URL, HTTPClient: &http.Client{Transport: transport},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = exp.Shutdown(context.Background()) }()
	if err := exp.Export(context.Background(), []LogEntry{{EventName: "e", Time: time.Now(), Body: "{}"}}); err != nil {
		t.Fatal(err)
	}
	transport.mu.Lock()
	n := transport.n
	transport.mu.Unlock()
	if n != 1 {
		t.Fatalf("the configured client carried %d requests, want 1", n)
	}
	dial := func(context.Context, string) (net.Conn, error) { return nil, errors.New("unused") }
	if _, err := NewLogsExporter(context.Background(), LogsConfig{Endpoint: srv.URL, Dialer: dial}); err == nil {
		t.Fatal("a dialer on the HTTP protocol was accepted")
	}
	if _, err := NewLogsExporter(context.Background(), LogsConfig{Endpoint: "collector:4317", Protocol: LogsProtocolGRPC, HTTPClient: &http.Client{}}); err == nil {
		t.Fatal("an HTTP client on the gRPC protocol was accepted")
	}
	exp2, err := NewLogsExporter(context.Background(), LogsConfig{Endpoint: "collector:4317", Protocol: LogsProtocolGRPC, Dialer: dial})
	if err != nil {
		t.Fatalf("a dialer on the gRPC protocol: %v", err)
	}
	_ = exp2.Shutdown(context.Background())
}

// A configured gRPC dialer receives the endpoint's host name, never an
// address the gRPC dns resolver chose, so an egress guard sees the name it
// allows (a private host named in a sink's own allowlist).
func TestLogsGRPCDialerReceivesTheHostName(t *testing.T) {
	for _, endpoint := range []string{"collector.internal.example:4317", "http://collector.internal.example:4317", "https://collector.internal.example:4317"} {
		var (
			mu   sync.Mutex
			seen []string
		)
		dial := func(_ context.Context, addr string) (net.Conn, error) {
			mu.Lock()
			seen = append(seen, addr)
			mu.Unlock()
			return nil, errors.New("refused by the test")
		}
		exp, err := NewLogsExporter(context.Background(), LogsConfig{ServiceName: "x", Endpoint: endpoint, Protocol: LogsProtocolGRPC, Dialer: dial})
		if err != nil {
			t.Fatalf("%s: %v", endpoint, err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = exp.Export(ctx, []LogEntry{{EventName: "e", Time: time.Now(), Body: "{}"}})
		cancel()
		_ = exp.Shutdown(context.Background())
		mu.Lock()
		got := slices.Clone(seen)
		mu.Unlock()
		if len(got) == 0 {
			t.Fatalf("%s: the dialer was not called", endpoint)
		}
		for _, addr := range got {
			if addr != "collector.internal.example:4317" {
				t.Fatalf("%s: the dialer got %q, want the host name and port", endpoint, addr)
			}
		}
	}
}
