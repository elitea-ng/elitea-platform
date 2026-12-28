package telemetry_test

// The forward of an accepted report to the collector (ADR-0058 E9.1c, issue
// 2698). The collector here is an in-process OTLP/gRPC logs receiver that
// requires a client certificate from a throwaway CA (grpcauthtest), as the
// chart's collector does with mutual TLS on. The tests show that a report
// arrives as one log record with the scrubbed fields and no user id or
// e-mail, that a connection without a client certificate is refused, and
// that a failed or full forward is counted and never fails the route.

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/telemetry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth/grpcauthtest"
)

// logsReceiver is the in-process collector: it keeps every record it got.
type logsReceiver struct {
	collogs.UnimplementedLogsServiceServer
	mu      sync.Mutex
	records []*logspb.LogRecord
	scopes  []string
}

func (r *logsReceiver) Export(_ context.Context, req *collogs.ExportLogsServiceRequest) (*collogs.ExportLogsServiceResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, resource := range req.GetResourceLogs() {
		for _, scope := range resource.GetScopeLogs() {
			for _, record := range scope.GetLogRecords() {
				r.records = append(r.records, record)
				r.scopes = append(r.scopes, scope.GetScope().GetName())
			}
		}
	}
	return &collogs.ExportLogsServiceResponse{}, nil
}

func (r *logsReceiver) all() ([]*logspb.LogRecord, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*logspb.LogRecord(nil), r.records...), append([]string(nil), r.scopes...)
}

// startReceiver serves the OTLP logs service over TLS with the given server
// profile and answers its address.
func startReceiver(t *testing.T, conf *tls.Config) (string, *logsReceiver) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	receiver := &logsReceiver{}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(conf)))
	collogs.RegisterLogsServiceServer(server, receiver)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return listener.Addr().String(), receiver
}

func newExporter(t *testing.T, address string, conf *tls.Config) *observability.LogsExporter {
	t.Helper()
	exporter, err := observability.NewLogsExporter(context.Background(), observability.LogsConfig{
		ServiceName: "elitea-main", Endpoint: "https://" + address,
		Protocol: observability.LogsProtocolGRPC, TLS: conf, ScopeName: telemetry.ScopeName,
	})
	if err != nil {
		t.Fatalf("exporter: %v", err)
	}
	return exporter
}

func newForwarder(t *testing.T, exporter telemetry.LogExporter, queue int) (*telemetry.Forwarder, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	forwarder, err := telemetry.NewForwarder(ctx, telemetry.ForwarderConfig{Exporter: exporter, QueueSize: queue, Timeout: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		<-forwarder.Done()
	})
	return forwarder, cancel
}

// waitFor polls a condition on counted work; the bound only stops a broken
// test, it is not what the test asserts.
func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func attributesOf(record *logspb.LogRecord) map[string]string {
	out := map[string]string{}
	for _, kv := range record.GetAttributes() {
		out[kv.GetKey()] = kv.GetValue().GetStringValue()
	}
	return out
}

func TestAReportReachesTheCollectorAsOneLogRecord(t *testing.T) {
	pki := grpcauthtest.NewPKI(t)
	address, receiver := startReceiver(t, pki.ServerTLS(t))
	forwarder, _ := newForwarder(t, newExporter(t, address, pki.ClientTLS(t, "elitea-main.elitea.svc")), 0)
	h := newHarness(t, func(cfg *telemetry.Config) { cfg.Sink = forwarder })

	report := baseReport()
	report["message"] = "failed at /Users/alice/app/main.js?token=abc"
	report["stack"] = "Error\n    at f (/Users/alice/app/main.js:1:2)"
	report["route"] = "/agents/:id"
	report["support_reference"] = strings.Repeat("0f", 16)
	report["os_version"] = "14.2"
	report["breadcrumbs"] = []map[string]any{{"type": "navigation", "route": "/agents/:id"}}
	if recorder := h.post(&webUser, mustJSON(t, report)); recorder.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body.String())
	}
	waitFor(t, "the record at the collector", func() bool {
		records, _ := receiver.all()
		return len(records) > 0
	})
	waitFor(t, "the forwarded count", func() bool { return forwarder.Stats().Forwarded == 1 })

	records, scopes := receiver.all()
	if len(records) != 1 {
		t.Fatalf("the collector got %d records, want 1", len(records))
	}
	record := records[0]
	if record.GetEventName() != telemetry.EventName {
		t.Fatalf("event name %q, want %q", record.GetEventName(), telemetry.EventName)
	}
	if scopes[0] != telemetry.ScopeName {
		t.Fatalf("scope %q, want %q", scopes[0], telemetry.ScopeName)
	}
	if record.GetSeverityNumber() != logspb.SeverityNumber_SEVERITY_NUMBER_ERROR {
		t.Fatalf("severity %v, want ERROR", record.GetSeverityNumber())
	}
	attributes := attributesOf(record)
	sent := h.sink.all()
	if len(sent) != 0 {
		t.Fatal("premise: the harness's recording sink was replaced by the forwarder")
	}
	for key, want := range map[string]string{
		telemetry.AttrClientKind:       "web",
		telemetry.AttrAppVersion:       "1.4.0",
		telemetry.AttrPlatform:         "web",
		telemetry.AttrOSVersion:        "14.2",
		telemetry.AttrLevel:            "errors",
		telemetry.AttrExceptionType:    "TypeError",
		telemetry.AttrRoute:            "/agents/:id",
		telemetry.AttrSupportReference: strings.Repeat("0f", 16),
	} {
		if attributes[key] != want {
			t.Errorf("attribute %s = %q, want %q", key, attributes[key], want)
		}
	}
	message := attributes[telemetry.AttrExceptionMessage]
	if strings.Contains(message, "/Users/alice") || strings.Contains(message, "token=abc") || !strings.Contains(message, "~") {
		t.Errorf("the forwarded message is not the scrubbed one: %q", message)
	}
	if stack := attributes[telemetry.AttrExceptionStack]; strings.Contains(stack, "/Users/alice") {
		t.Errorf("the forwarded stack is not the scrubbed one: %q", stack)
	}
	if body := record.GetBody().GetStringValue(); body != message {
		t.Errorf("body %q, want the scrubbed message", body)
	}
	if !strings.Contains(attributes[telemetry.AttrBreadcrumbs], `"navigation"`) {
		t.Errorf("breadcrumbs attribute = %q", attributes[telemetry.AttrBreadcrumbs])
	}
	// No user id and no e-mail, under any key or in any value.
	for key, value := range attributes {
		lower := strings.ToLower(key)
		if strings.Contains(lower, "user") || strings.Contains(lower, "email") || strings.Contains(lower, "enduser") {
			t.Errorf("attribute %q names the person", key)
		}
		if value == webUser.UserID || strings.Contains(value, webUser.Email) {
			t.Errorf("attribute %q carries the person: %q", key, value)
		}
	}
}

func TestTheForwardIsRefusedWithoutAClientCertificate(t *testing.T) {
	pki := grpcauthtest.NewPKI(t)
	address, receiver := startReceiver(t, pki.ServerTLS(t))
	anonymous := newExporter(t, address, pki.AnonymousTLS())
	t.Cleanup(func() { _ = anonymous.Shutdown(context.Background()) })

	entry := telemetry.LogEntryOf(telemetry.Received{Report: telemetry.Report{ErrorClass: "TypeError", Message: "m", Level: "errors"}, Kind: "web", UserID: objectids.UserIDFromTestNumber(7)})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := anonymous.Export(ctx, []observability.LogEntry{entry}); err == nil {
		t.Fatal("an export without a client certificate was accepted")
	}

	// Through the forwarder the refusal is a counted drop.
	forwarder, _ := newForwarder(t, newExporter(t, address, pki.AnonymousTLS()), 0)
	forwarder.Accept(context.Background(), telemetry.Received{Report: telemetry.Report{ErrorClass: "E", Level: "errors"}, Kind: "web", UserID: objectids.UserIDFromTestNumber(7)})
	waitFor(t, "the counted refusal", func() bool { return forwarder.Stats().Dropped[telemetry.SinkDropForwardFailed] == 1 })
	if records, _ := receiver.all(); len(records) != 0 {
		t.Fatalf("the collector got %d records from a caller with no certificate", len(records))
	}

	// The same receiver accepts the same record with a certificate.
	withCert := newExporter(t, address, pki.ClientTLS(t, "elitea-main.elitea.svc"))
	t.Cleanup(func() { _ = withCert.Shutdown(context.Background()) })
	if err := withCert.Export(ctx, []observability.LogEntry{entry}); err != nil {
		t.Fatalf("an export with a client certificate failed: %v", err)
	}
}

// failingExporter refuses every export.
type failingExporter struct{}

func (failingExporter) Export(context.Context, []observability.LogEntry) error {
	return errors.New("collector unavailable")
}
func (failingExporter) Shutdown(context.Context) error { return nil }

// blockingExporter holds every export until released and says when it was
// called.
type blockingExporter struct {
	called  chan struct{}
	release chan struct{}
}

func (e *blockingExporter) Export(ctx context.Context, _ []observability.LogEntry) error {
	select {
	case e.called <- struct{}{}:
	default:
	}
	select {
	case <-e.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (e *blockingExporter) Shutdown(context.Context) error { return nil }

// memoryWindow is a window store in memory.
type memoryWindow struct {
	mu      sync.Mutex
	entries []repos.ClientTelemetryRecentEntry
	err     error
}

func (w *memoryWindow) Insert(_ context.Context, entry repos.ClientTelemetryRecentEntry) (int64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return 0, w.err
	}
	w.entries = append(w.entries, entry)
	return 0, nil
}

func (w *memoryWindow) all() []repos.ClientTelemetryRecentEntry {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]repos.ClientTelemetryRecentEntry(nil), w.entries...)
}

func newWindowSink(t *testing.T, store telemetry.WindowStore) (*telemetry.WindowSink, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	sink := telemetry.NewWindowSink(ctx, store)
	t.Cleanup(func() {
		cancel()
		<-sink.Done()
	})
	return sink, cancel
}

func TestAForwardFailureDoesNotFailTheRouteAndIsCounted(t *testing.T) {
	forwarder, _ := newForwarder(t, failingExporter{}, 0)
	window := &memoryWindow{}
	windowSink, _ := newWindowSink(t, window)
	h := newHarness(t, func(cfg *telemetry.Config) { cfg.Sink = telemetry.Sinks{forwarder, windowSink} })

	for range 3 {
		if recorder := h.post(&webUser, mustJSON(t, baseReport())); recorder.Code != http.StatusAccepted {
			t.Fatalf("a failing forward failed the route: status %d", recorder.Code)
		}
	}
	waitFor(t, "three counted forward failures", func() bool {
		return forwarder.Stats().Dropped[telemetry.SinkDropForwardFailed] == 3
	})
	if forwarder.Stats().Forwarded != 0 {
		t.Fatal("a refused export was counted as forwarded")
	}
	// The window still got every report, with the sender: only the window
	// keeps the user id.
	waitFor(t, "three window writes", func() bool { return windowSink.Stats().Windowed == 3 })
	entries := window.all()
	if len(entries) != 3 {
		t.Fatalf("the window got %d reports, want 3", len(entries))
	}
	if entries[0].UserID != objectids.UserIDFromTestNumber(7) || entries[0].ClientKind != "web" || entries[0].ErrorClass != "TypeError" {
		t.Fatalf("window entry = %+v", entries[0])
	}
}

func TestAWindowFailureDoesNotFailTheRouteAndIsCounted(t *testing.T) {
	windowSink, _ := newWindowSink(t, &memoryWindow{err: errors.New("database unavailable")})
	h := newHarness(t, func(cfg *telemetry.Config) { cfg.Sink = windowSink })
	if recorder := h.post(&webUser, mustJSON(t, baseReport())); recorder.Code != http.StatusAccepted {
		t.Fatalf("a failing window failed the route: status %d", recorder.Code)
	}
	waitFor(t, "the counted window failure", func() bool {
		return windowSink.Stats().Dropped[telemetry.SinkDropWindowFailed] == 1
	})
}

// blockingWindow holds every insert until released and says when it was
// called.
type blockingWindow struct {
	memoryWindow
	called  chan struct{}
	release chan struct{}
}

func (w *blockingWindow) Insert(ctx context.Context, entry repos.ClientTelemetryRecentEntry) (int64, error) {
	select {
	case w.called <- struct{}{}:
	default:
	}
	<-w.release
	return w.memoryWindow.Insert(ctx, entry)
}

// The window write is off the request: a database that does not answer
// does not hold the route, and what was queued at shutdown is still written
// before Done closes; a report after the stop is counted.
func TestTheWindowWriteIsOffTheRequestAndDrainsAtStop(t *testing.T) {
	window := &blockingWindow{called: make(chan struct{}, 1), release: make(chan struct{})}
	windowSink, cancel := newWindowSink(t, window)
	h := newHarness(t, func(cfg *telemetry.Config) { cfg.Sink = windowSink })
	for range 3 {
		if recorder := h.post(&webUser, mustJSON(t, baseReport())); recorder.Code != http.StatusAccepted {
			t.Fatalf("status %d", recorder.Code)
		}
	}
	<-window.called // the first insert is held: the route answered anyway
	cancel()
	close(window.release)
	<-windowSink.Done()
	if got := len(window.all()); got != 3 {
		t.Fatalf("the window holds %d entries after the stop, want the 3 queued", got)
	}
	windowSink.Accept(context.Background(), telemetry.Received{Report: telemetry.Report{ErrorClass: "E"}, Kind: "web", UserID: objectids.UserIDFromTestNumber(7)})
	if got := windowSink.Stats().Dropped[telemetry.SinkDropWindowStopped]; got != 1 {
		t.Fatalf("stopped drops = %d, want 1", got)
	}
}

// A scrubbed field can outgrow its column (the route bounds a field before
// the scrubber's markers); the window entry is cut to the column on a rune
// boundary, without NUL bytes.
func TestWindowEntryFitsTheColumns(t *testing.T) {
	long := strings.Repeat("é", 600) // 1 200 bytes
	entry := telemetry.WindowEntryOf(telemetry.Received{Report: telemetry.Report{
		Message: long, ErrorClass: "Type\x00Error" + strings.Repeat("x", 200), AppVersion: strings.Repeat("9", 80),
	}, Kind: "web", UserID: objectids.UserIDFromTestNumber(7)})
	if len(entry.Message) > 1024 || !utf8.ValidString(entry.Message) {
		t.Fatalf("message is %d bytes, valid UTF-8 %v", len(entry.Message), utf8.ValidString(entry.Message))
	}
	if len(entry.ErrorClass) > 128 || strings.ContainsRune(entry.ErrorClass, 0) || !strings.HasPrefix(entry.ErrorClass, "TypeError") {
		t.Fatalf("error class = %q", entry.ErrorClass)
	}
	if len(entry.AppVersion) != 64 {
		t.Fatalf("app version is %d bytes, want 64", len(entry.AppVersion))
	}
}

func TestAFullForwardQueueDropsAndCounts(t *testing.T) {
	exporter := &blockingExporter{called: make(chan struct{}, 1), release: make(chan struct{})}
	forwarder, _ := newForwarder(t, exporter, 1)
	h := newHarness(t, func(cfg *telemetry.Config) { cfg.Sink = forwarder })

	if recorder := h.post(&webUser, mustJSON(t, baseReport())); recorder.Code != http.StatusAccepted {
		t.Fatalf("status %d", recorder.Code)
	}
	<-exporter.called // the first record is being exported and holds the goroutine
	for range 3 {     // one fills the queue of one, two are dropped
		if recorder := h.post(&webUser, mustJSON(t, baseReport())); recorder.Code != http.StatusAccepted {
			t.Fatalf("a full queue failed the route: status %d", recorder.Code)
		}
	}
	if got := forwarder.Stats().Dropped[telemetry.SinkDropForwardQueueFull]; got != 2 {
		t.Fatalf("queue-full drops = %d, want 2", got)
	}
	close(exporter.release)
	waitFor(t, "the two queued records forwarded", func() bool { return forwarder.Stats().Forwarded == 2 })
}

func TestAStoppedForwarderDropsAndCounts(t *testing.T) {
	forwarder, cancel := newForwarder(t, failingExporter{}, 0)
	cancel()
	<-forwarder.Done()
	forwarder.Accept(context.Background(), telemetry.Received{Report: telemetry.Report{ErrorClass: "E"}, Kind: "web", UserID: objectids.UserIDFromTestNumber(7)})
	if got := forwarder.Stats().Dropped[telemetry.SinkDropForwardStopped]; got != 1 {
		t.Fatalf("stopped drops = %d, want 1", got)
	}
}

func TestSeverityComesFromTheErrorClass(t *testing.T) {
	for class, fatal := range map[string]bool{
		"TypeError": false, "NativeCrash": true, "FatalError": true, "GoPanic": true, "NetworkError": false,
	} {
		entry := telemetry.LogEntryOf(telemetry.Received{Report: telemetry.Report{ErrorClass: class}})
		if got := entry.Severity == telemetry.SeverityOf("fatal"); got != fatal {
			t.Errorf("%s: fatal = %v, want %v", class, got, fatal)
		}
	}
}
