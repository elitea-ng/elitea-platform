package webedge

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestIdlePerHostFromEnv(t *testing.T) {
	look := func(value string, set bool) func(string) (string, bool) {
		return func(name string) (string, bool) {
			if name != IdlePerHostEnv {
				t.Fatalf("read %q", name)
			}
			return value, set
		}
	}
	for _, c := range []struct {
		value string
		set   bool
		want  int
		fails bool
	}{
		{"", false, 256, false}, {"", true, 256, false}, {"1", true, 1, false}, {"4096", true, 4096, false}, {"64", true, 64, false},
		{"0", true, 0, true}, {"4097", true, 0, true}, {"-3", true, 0, true}, {"12x", true, 0, true}, {" 8", true, 0, true}, {"08", true, 0, true},
	} {
		got, err := IdlePerHostFromEnv(look(c.value, c.set))
		if (err != nil) != c.fails || got != c.want {
			t.Errorf("%q: got %d, %v; want %d, fails=%v", c.value, got, err, c.want, c.fails)
		}
		if err != nil && !strings.Contains(err.Error(), IdlePerHostEnv) {
			t.Errorf("%q: the error does not name the setting: %v", c.value, err)
		}
	}
	if _, err := IdlePerHostFromEnv(nil); err == nil {
		t.Error("a nil lookup was accepted")
	}
}

func TestTransportHoldsTheDocumentedLimits(t *testing.T) {
	previous := idlePerHost.Load()
	t.Cleanup(func() { idlePerHost.Store(previous) })

	SetIdlePerHost(DefaultIdlePerHost)
	transport := newTransport()
	if transport.MaxIdleConnsPerHost != 256 || transport.MaxIdleConns != 512 {
		t.Errorf("idle per host %d, idle total %d; want 256 and 512", transport.MaxIdleConnsPerHost, transport.MaxIdleConns)
	}
	if transport.ResponseHeaderTimeout != 15*time.Second || transport.IdleConnTimeout != 90*time.Second {
		t.Errorf("header timeout %v, idle timeout %v", transport.ResponseHeaderTimeout, transport.IdleConnTimeout)
	}
	if !transport.DisableCompression {
		t.Error("the edge must relay the web container's encoding, not decode it")
	}
	SetIdlePerHost(0) // ignored
	SetIdlePerHost(8)
	if got := newTransport().MaxIdleConnsPerHost; got != 8 {
		t.Errorf("a set value did not reach the transport: %d", got)
	}
}

func TestBufferPoolHandsOutAndTakesBackFixedBuffers(t *testing.T) {
	pool := newBufferPool()
	buffer := pool.Get()
	if len(buffer) != 32*1024 {
		t.Fatalf("buffer of %d bytes, want 32768", len(buffer))
	}
	pool.Put(buffer[:10]) // a short slice of ours comes back whole
	if got := pool.Get(); len(got) != 32*1024 {
		t.Errorf("a returned buffer came back as %d bytes", len(got))
	}
	pool.Put(make([]byte, 100)) // not ours: dropped, not pooled
	for range 20 {
		if len(pool.Get()) != 32*1024 {
			t.Fatal("a foreign buffer entered the pool")
		}
	}
}

// A file relayed by the edge keeps its encoding and bytes, and the edge reuses
// one connection for many files instead of opening one each.
func TestRelayedFilesKeepTheirEncodingAndReuseConnections(t *testing.T) {
	var accepted atomic.Int64
	web := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = io.WriteString(w, "pretend-gzip-bytes")
	}))
	web.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			accepted.Add(1)
		}
	}
	web.Start()
	t.Cleanup(web.Close)
	upstream, _ := ParseUpstream(web.URL)
	edge := httptest.NewServer(Middleware(upstream)(http.NotFoundHandler()))
	t.Cleanup(edge.Close)

	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	for range 12 {
		response, err := client.Get(edge.URL + "/app/assets/index.js")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.Header.Get("Content-Encoding") != "gzip" || string(body) != "pretend-gzip-bytes" {
			t.Fatalf("the relayed file changed: %q %q", response.Header.Get("Content-Encoding"), body)
		}
	}
	if got := accepted.Load(); got != 1 {
		t.Errorf("the edge opened %d connections to the web container for 12 files, want 1", got)
	}
}

// A web container that does not answer is a counted 502 within the header
// timeout, and the log line holds the path class, never the query string.
func TestUpstreamFailureAnswers502AndCountsWithoutTheQuery(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	address := gone.URL
	gone.Close()
	upstream, _ := url.Parse(address)

	var logged strings.Builder
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	handler := Middleware(upstream)(http.NotFoundHandler())
	request := httptest.NewRequest(http.MethodGet, "/app/assets/x.js?token=secret-value", nil)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadGateway || !strings.Contains(recorder.Body.String(), "web upstream unavailable") {
		t.Fatalf("status %d body %q", recorder.Code, recorder.Body.String())
	}
	line := logged.String()
	if !strings.Contains(line, "path_class=assets") || !strings.Contains(line, "reason=unreachable") {
		t.Errorf("the log line lacks the path class or the reason: %q", line)
	}
	if strings.Contains(line, "secret-value") || strings.Contains(line, "token=") {
		t.Errorf("the log line carries the query string: %q", line)
	}
}

func TestPathClassAndReasonAreClosedLists(t *testing.T) {
	for path, want := range map[string]string{
		"/app/assets/a.js": "assets", "/docs/x": "docs", "/docs": "docs", "/app/1/chat": "app", "/app/0192f5e2/x?y=1": "app",
	} {
		if got := pathClass(path); got != want {
			t.Errorf("pathClass(%q) = %q, want %q", path, got, want)
		}
	}
	for err, want := range map[error]string{
		context.Canceled:         "client_gone",
		context.DeadlineExceeded: "timeout",
		errors.New("refused"):    "unreachable",
	} {
		if got := failureReason(err); got != want {
			t.Errorf("failureReason(%v) = %q, want %q", err, got, want)
		}
	}
}
