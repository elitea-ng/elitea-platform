package servermetrics_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/servermetrics"
)

func scrape(t *testing.T, provider *observability.Provider) string {
	t.Helper()
	var body bytes.Buffer
	if err := provider.WriteTextContext(context.Background(), &body); err != nil {
		t.Fatal(err)
	}
	return body.String()
}

func contains(t *testing.T, body string, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains(body, line+"\n") {
			t.Errorf("the scrape lacks %q:\n%s", line, body)
		}
	}
}

// Routes are the mux's patterns, methods the standard ones; anything a
// client invents falls into "unmatched" or "_OTHER".
func TestHTTPLabelsAreTheMuxPatterns(t *testing.T) {
	provider, err := observability.NewLocalMetrics(nil)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ok", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("/fail/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	handler := servermetrics.NewHTTP(provider.MeterProvider(), "GET /ok", "/fail/{id}").Handler(mux)
	contains(t, scrape(t, provider),
		`http_server_errors_total{http_route="/ok"} 0`,
		`http_server_errors_total{http_route="/fail/{id}"} 0`,
		`http_server_errors_total{http_route="unmatched"} 0`)
	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/ok", nil),
		httptest.NewRequest(http.MethodPost, "/fail/secret-identifier", nil),
		httptest.NewRequest("BREW", "/somewhere/else", nil),
	} {
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}
	body := scrape(t, provider)
	contains(t, body,
		`http_server_requests_total{http_method="GET",http_route="/ok",http_status_code="200"} 1`,
		`http_server_requests_total{http_method="POST",http_route="/fail/{id}",http_status_code="502"} 1`,
		`http_server_errors_total{http_route="/fail/{id}"} 1`,
		`http_server_requests_total{http_method="_OTHER",http_route="unmatched",http_status_code="404"} 1`)
	for _, leaked := range []string{"secret-identifier", "somewhere", "BREW"} {
		if strings.Contains(body, leaked) {
			t.Errorf("%q became a label value:\n%s", leaked, body)
		}
	}
}

// A proxy's outcomes and reasons are the caller's closed sets.
func TestProxyLabelsAreClosed(t *testing.T) {
	provider, err := observability.NewLocalMetrics(nil)
	if err != nil {
		t.Fatal(err)
	}
	proxy := servermetrics.NewProxy(provider.MeterProvider(), []string{"ok"}, []string{"refused-for-a-reason"})
	ctx := context.Background()
	proxy.Finished(ctx, "ok", time.Second)
	proxy.Finished(ctx, "invented", -1)
	proxy.Failed(ctx, "refused-for-a-reason")
	proxy.Failed(ctx, "invented")
	body := scrape(t, provider)
	contains(t, body,
		`proxy_server_connections_total{outcome="ok"} 1`,
		`proxy_server_connections_total{outcome="other"} 1`,
		`proxy_server_errors_total{reason="refused-for-a-reason"} 1`,
		`proxy_server_errors_total{reason="other"} 1`,
		`proxy_server_connection_duration_seconds_count{outcome="ok"} 1`)
	if strings.Contains(body, "invented") {
		t.Errorf("an unlisted value became a label value:\n%s", body)
	}
	if strings.Contains(body, `proxy_server_connection_duration_seconds_count{outcome="other"}`) {
		t.Errorf("a connection refused before it was served got a duration:\n%s", body)
	}
}

// Nil values record nothing and never panic.
func TestNilRecordsNothing(t *testing.T) {
	var h *servermetrics.HTTP
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	h.Handler(next).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	var r *servermetrics.RPC
	r.Precreate(nil)
	r.Finished(context.Background(), "a.B/C", 0, time.Second)
	var p *servermetrics.Proxy
	p.Finished(context.Background(), "ok", time.Second)
	p.Failed(context.Background(), "x")
	if servermetrics.NewHTTP(nil) != nil || servermetrics.NewRPC(nil) != nil || servermetrics.NewProxy(nil, nil, nil) != nil {
		t.Fatal("a nil meter provider must give a nil recorder")
	}
}

// A handler that panics is counted as the 500 it amounts to, and the panic
// still reaches net/http.
func TestHTTPCountsAPanickingHandler(t *testing.T) {
	provider, err := observability.NewLocalMetrics(nil)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /boom", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	handler := servermetrics.NewHTTP(provider.MeterProvider(), "GET /boom").Handler(mux)
	func() {
		defer func() {
			if recovered := recover(); recovered != http.ErrAbortHandler {
				t.Errorf("the panic was not passed on: %v", recovered)
			}
		}()
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/boom", nil))
	}()
	contains(t, scrape(t, provider),
		`http_server_requests_total{http_method="GET",http_route="/boom",http_status_code="500"} 1`,
		`http_server_errors_total{http_route="/boom"} 1`)
}

// A streaming handler that asserts http.Flusher keeps working behind the
// wrapper.
func TestHTTPKeepsTheFlusher(t *testing.T) {
	provider, err := observability.NewLocalMetrics(nil)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /stream", func(w http.ResponseWriter, _ *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("data"))
		flusher.Flush()
	})
	recorder := httptest.NewRecorder()
	servermetrics.NewHTTP(provider.MeterProvider(), "GET /stream").Handler(mux).
		ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/stream", nil))
	if recorder.Code != http.StatusOK || !recorder.Flushed {
		t.Fatalf("status %d, flushed %v", recorder.Code, recorder.Flushed)
	}
}

// Only the methods the server serves are recorded, every code at zero
// first; the duration is by method alone.
func TestRPCRecordsTheServedMethodsOnly(t *testing.T) {
	provider, err := observability.NewLocalMetrics(nil)
	if err != nil {
		t.Fatal(err)
	}
	r := servermetrics.NewRPC(provider.MeterProvider())
	r.Precreate(map[string]grpc.ServiceInfo{"pkg.Svc": {Methods: []grpc.MethodInfo{{Name: "Call"}}}})
	contains(t, scrape(t, provider),
		`rpc_server_requests_total{rpc_grpc_status_code="INVALID_ARGUMENT",rpc_method="pkg.Svc/Call"} 0`,
		`rpc_server_errors_total{rpc_grpc_status_code="INTERNAL",rpc_method="pkg.Svc/Call"} 0`)
	r.Finished(context.Background(), "pkg.Svc/Call", codes.Internal, time.Millisecond)
	r.Finished(context.Background(), "other.Compiled/In", codes.Unimplemented, time.Millisecond)
	body := scrape(t, provider)
	contains(t, body,
		`rpc_server_requests_total{rpc_grpc_status_code="INTERNAL",rpc_method="pkg.Svc/Call"} 1`,
		`rpc_server_errors_total{rpc_grpc_status_code="INTERNAL",rpc_method="pkg.Svc/Call"} 1`,
		`rpc_server_duration_seconds_count{rpc_method="pkg.Svc/Call"} 1`)
	if strings.Contains(body, "other.Compiled") {
		t.Errorf("a method the server does not serve was recorded:\n%s", body)
	}
}
