package spi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/servermetrics"
	subappv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/subapp/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/apps/echo"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi/spitest"
)

// The admin port's /readyz is the readiness the provider service's Health
// reports: a lost owner claim answers 503 and names the failing check, so
// the kubelet takes the replica out of the Service. /healthz stays 200: the
// process is alive, and restarting it would not bring the claim back.
func TestTheAdminPortReportsReadinessOverPlainHTTP(t *testing.T) {
	s, _ := spi.SettingsFromEnv("ELITEA_ECHO_", env(map[string]string{}))
	if s.AdminAddr != spi.DefaultAdminAddr {
		t.Fatalf("the admin address defaults to %q, want %q", s.AdminAddr, spi.DefaultAdminAddr)
	}
	var claim atomic.Bool
	claim.Store(true)
	server, err := spi.NewServer(s, echo.App(0), nil, spi.WithReadiness(func(context.Context) map[string]bool {
		return map[string]bool{"owner_claim": claim.Load()}
	}))
	if err != nil {
		t.Fatal(err)
	}
	admin := spi.AdminHandler(server)
	get := func(path string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		admin.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		return recorder
	}
	if r := get("/readyz"); r.Code != http.StatusOK {
		t.Fatalf("readyz with the claim held: %d %s", r.Code, r.Body)
	}
	claim.Store(false)
	if r := get("/readyz"); r.Code != http.StatusServiceUnavailable || !strings.Contains(r.Body.String(), "owner_claim") {
		t.Fatalf("readyz with the claim lost: %d %s", r.Code, r.Body)
	}
	if r := get("/healthz"); r.Code != http.StatusOK {
		t.Fatalf("healthz with the claim lost: %d %s", r.Code, r.Body)
	}
	// Health and nothing else: no SPI route answers on this port.
	if r := get("/tools/Echo/echo/invoke"); r.Code != http.StatusNotFound {
		t.Fatalf("an SPI route on the admin port: %d", r.Code)
	}
}

// /metrics serves the gauges an autoscaler reads: the invocations this
// replica runs now and the slots one replica has. An invocation in flight
// raises the first, and its end lowers it again.
func TestTheAdminPortPublishesTheInFlightGauge(t *testing.T) {
	s, err := spi.SettingsFromEnv("ELITEA_ECHO_", env(map[string]string{"ELITEA_ECHO_MAX_PARALLEL_WORKERS": "3"}))
	if err != nil {
		t.Fatal(err)
	}
	server, err := spi.NewServer(s, echo.App(0), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)
	admin := spi.AdminHandler(server)
	scrape := func() string {
		recorder := httptest.NewRecorder()
		admin.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if recorder.Code != http.StatusOK || !strings.HasPrefix(recorder.Header().Get("Content-Type"), "text/plain") {
			t.Fatalf("/metrics: %d %q", recorder.Code, recorder.Header().Get("Content-Type"))
		}
		return recorder.Body.String()
	}
	app := `{app="` + echo.App(0).Name + `"}`
	for _, line := range []string{
		"# TYPE " + spi.MetricInvocationsInFlight + " gauge",
		spi.MetricInvocationsInFlight + app + " 0",
		"# TYPE " + spi.MetricInvocationSlots + " gauge",
		spi.MetricInvocationSlots + app + " 3",
	} {
		if body := scrape(); !strings.Contains(body, line+"\n") {
			t.Fatalf("/metrics lacks %q:\n%s", line, body)
		}
	}
	release := make(chan struct{})
	invocation, err := server.Manager().Submit(context.Background(), "Echo", "echo",
		func(ctx context.Context, _ *spi.Context) (map[string]any, error) {
			<-release
			return map[string]any{}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if body := scrape(); !strings.Contains(body, spi.MetricInvocationsInFlight+app+" 1\n") {
		t.Fatalf("one invocation %s in flight:\n%s", invocation.ID, body)
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(scrape(), spi.MetricInvocationsInFlight+app+" 0\n") {
		if time.Now().After(deadline) {
			t.Fatalf("the gauge stayed up after the invocation ended:\n%s", scrape())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A replica says whether it admits work: 1 until it drains, 0 after. The
// scaler that holds the fleet while a run is unfinished counts the replicas at
// 1 (#3906).
func TestTheAdminPortPublishesWhetherTheReplicaAdmits(t *testing.T) {
	s, err := spi.SettingsFromEnv("ELITEA_ECHO_", env(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	server, err := spi.NewServer(s, echo.App(0), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)
	admin := spi.AdminHandler(server)
	line := spi.MetricReplicaAdmitting + `{app="` + echo.App(0).Name + `"} `
	if body := adminScrape(t, admin); !strings.Contains(body, line+"1\n") {
		t.Fatalf("a replica that admits publishes 1:\n%s", body)
	}
	server.Manager().SetAdmitting(false)
	if body := adminScrape(t, admin); !strings.Contains(body, line+"0\n") {
		t.Fatalf("a draining replica publishes 0:\n%s", body)
	}
	server.Manager().SetAdmitting(true)
	if body := adminScrape(t, admin); !strings.Contains(body, line+"1\n") {
		t.Fatalf("a replica that admits again publishes 1:\n%s", body)
	}
}

// WaitIdle is the drain of a terminating replica: it returns when the last
// invocation ends, and at its deadline it gives up without cancelling.
func TestWaitIdleWaitsForTheRunsAndCancelsNothing(t *testing.T) {
	s, _ := spi.SettingsFromEnv("ELITEA_ECHO_", env(map[string]string{}))
	if s.DrainTimeoutSeconds != spi.DefaultDrainTimeoutSeconds {
		t.Fatalf("the drain defaults to %d s, want %d", s.DrainTimeoutSeconds, spi.DefaultDrainTimeoutSeconds)
	}
	server, err := spi.NewServer(s, echo.App(0), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)
	manager := server.Manager()
	if err := manager.WaitIdle(context.Background()); err != nil {
		t.Fatalf("an idle manager: %v", err)
	}
	release := make(chan struct{})
	cancelled := make(chan struct{})
	if _, err := manager.Submit(context.Background(), "Echo", "echo",
		func(ctx context.Context, _ *spi.Context) (map[string]any, error) {
			select {
			case <-release:
			case <-ctx.Done():
				close(cancelled)
			}
			return map[string]any{}, nil
		}); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := manager.WaitIdle(short); err == nil {
		t.Fatal("WaitIdle returned while an invocation ran")
	}
	select {
	case <-cancelled:
		t.Fatal("the drain deadline cancelled the invocation")
	default:
	}
	go func() { time.Sleep(50 * time.Millisecond); close(release) }()
	long, cancelLong := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelLong()
	if err := manager.WaitIdle(long); err != nil {
		t.Fatalf("WaitIdle after the run ended: %v", err)
	}
}

// The hand-written admin series (an autoscaler reads them): their names are
// a contract, so a rename fails here (ADR-0058 E8.8).
var hostHandWrittenFamilies = map[string]string{
	spi.MetricInvocationsInFlight: "gauge",
	spi.MetricInvocationSlots:     "gauge",
	spi.MetricSlotRefusals:        "counter",
	spi.MetricReplicaAdmitting:    "gauge",
}

// The server series of package servermetrics, on both of the host's servers.
var hostServerFamilies = map[string]string{
	"http_server_requests_total":           "counter",
	"http_server_errors_total":             "counter",
	"http_server_request_duration_seconds": "histogram",
	"rpc_server_requests_total":            "counter",
	"rpc_server_errors_total":              "counter",
	"rpc_server_duration_seconds":          "histogram",
}

// scrapedFamilies parses a text exposition: family name to type, and family
// name to the label names its samples carry.
func scrapedFamilies(t *testing.T, body string) (map[string]string, map[string]map[string]bool) {
	t.Helper()
	types := map[string]string{}
	labels := map[string]map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		if rest, ok := strings.CutPrefix(line, "# TYPE "); ok {
			name, kind, _ := strings.Cut(rest, " ")
			if _, twice := types[name]; twice {
				t.Fatalf("%s is declared twice", name)
			}
			types[name] = kind
			labels[name] = map[string]bool{}
		}
	}
	for _, line := range strings.Split(body, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		series, _, _ := strings.Cut(line, " ")
		metric, set, _ := strings.Cut(series, "{")
		family := metric
		for _, suffix := range []string{"_bucket", "_sum", "_count"} {
			if base, ok := strings.CutSuffix(metric, suffix); ok && types[base] == "histogram" {
				family = base
			}
		}
		if _, ok := types[family]; !ok {
			t.Fatalf("sample %q has no TYPE line", line)
		}
		for _, pair := range strings.Split(strings.TrimSuffix(set, "}"), ",") {
			if name, _, ok := strings.Cut(pair, "="); ok && name != "le" {
				labels[family][name] = true
			}
		}
	}
	return types, labels
}

func adminScrape(t *testing.T, admin http.Handler) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	admin.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("/metrics: %d %s", recorder.Code, recorder.Body)
	}
	return recorder.Body.String()
}

// The host's two servers expose the request, error and duration series
// (ADR-0058 E8.8) on the admin port: one successful and one failing request
// on each moves them, the hand-written series keep their names, and no
// series carries an identity, host or target label.
func TestTheAdminPortServesTheServerSeries(t *testing.T) {
	provider, err := observability.NewLocalMetrics(nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := spi.SettingsFromEnv("ELITEA_ECHO_", env(map[string]string{"ELITEA_ECHO_IDENTITY_SECRET": sharedSecret}))
	if err != nil {
		t.Fatal(err)
	}
	var claim atomic.Bool
	server, err := spi.NewServer(s, echo.App(0), nil,
		spi.WithMetrics(provider),
		spi.WithStore(claimLostStore{spi.NewMemoryStore()}),
		spi.WithReadiness(func(context.Context) map[string]bool { return map[string]bool{"owner_claim": claim.Load()} }))
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)
	admin := spi.AdminHandler(server)

	// Before anything was served, every error series is already there.
	l := spitest.Start(t, server)
	first := adminScrape(t, admin)
	for _, line := range []string{
		`http_server_errors_total{http_route="/readyz"} 0`,
		`rpc_server_errors_total{rpc_grpc_status_code="UNAVAILABLE",rpc_method="elitea.subapp.v1.ProviderService/Invoke"} 0`,
	} {
		if !strings.Contains(first, line+"\n") {
			t.Fatalf("the first scrape lacks %q:\n%s", line, first)
		}
	}

	// HTTP: one 200 and one 503.
	for _, path := range []string{"/healthz", "/readyz"} {
		recorder := httptest.NewRecorder()
		admin.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	}
	// gRPC: one OK call and one the server fails (Unavailable: the claim is lost).
	ctx, cancel := context.WithTimeout(signedContext(spi.Identity{ProjectID: "1", UserID: "7"}), 10*time.Second)
	defer cancel()
	if _, err := l.Provider().Health(ctx, &subappv1.HealthRequest{}); err != nil {
		t.Fatalf("Health: %v", err)
	}
	stream, err := l.Provider().Invoke(ctx, &subappv1.InvokeRequest{Toolkit: "Echo", Tool: "echo", RequestJson: []byte(`{"parameters":{"query":"hi"}}`)})
	if err == nil {
		_, err = stream.Recv()
	}
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("Invoke without the claim: %v, want Unavailable", err)
	}

	want := []string{
		`http_server_requests_total{http_method="GET",http_route="/healthz",http_status_code="200"} 1`,
		`http_server_requests_total{http_method="GET",http_route="/readyz",http_status_code="503"} 1`,
		`http_server_errors_total{http_route="/readyz"} 1`,
		`http_server_request_duration_seconds_count{http_method="GET",http_route="/readyz",http_status_code="503"} 1`,
		`rpc_server_requests_total{rpc_grpc_status_code="OK",rpc_method="elitea.subapp.v1.ProviderService/Health"} 1`,
		`rpc_server_errors_total{rpc_grpc_status_code="UNAVAILABLE",rpc_method="elitea.subapp.v1.ProviderService/Invoke"} 1`,
		`rpc_server_duration_seconds_count{rpc_method="elitea.subapp.v1.ProviderService/Invoke"} 1`,
	}
	// The server ends a call's record after its status reached the client.
	var body string
	for deadline := time.Now().Add(10 * time.Second); ; {
		body = adminScrape(t, admin)
		missing := ""
		for _, line := range want {
			if !strings.Contains(body, line+"\n") {
				missing = line
				break
			}
		}
		if missing == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("/metrics lacks %q:\n%s", missing, body)
		}
		time.Sleep(20 * time.Millisecond)
	}

	types, labels := scrapedFamilies(t, body)
	for name, kind := range hostHandWrittenFamilies {
		if types[name] != kind {
			t.Errorf("the hand-written family %s is %q, want %q", name, types[name], kind)
		}
	}
	for name, kind := range hostServerFamilies {
		if types[name] != kind {
			t.Errorf("the server family %s is %q, want %q", name, types[name], kind)
		}
	}
	for family, names := range labels {
		for name := range names {
			for _, forbidden := range servermetrics.ForbiddenLabels {
				if name == forbidden || strings.HasPrefix(name, forbidden+"_") {
					t.Errorf("%s carries the label %s", family, name)
				}
			}
		}
	}
}
