package webedge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// IdlePerHostEnv names the setting for how many idle connections the edge
// keeps to the web container.
const IdlePerHostEnv = "ELITEA_WEBEDGE_IDLE_PER_HOST"

// DefaultIdlePerHost is sized for a page load: a browser asks for a few dozen
// files at once, all for the one web container. Go's own default of 2 closed
// and reopened a connection for almost every file.
const DefaultIdlePerHost = 256

const maxIdlePerHost = 4096

var idlePerHost atomic.Int64

func init() { idlePerHost.Store(DefaultIdlePerHost) }

// IdlePerHostFromEnv reads ELITEA_WEBEDGE_IDLE_PER_HOST: unset or empty keeps
// the default; anything but a whole number from 1 to 4096 is an error.
func IdlePerHostFromEnv(lookup func(string) (string, bool)) (int, error) {
	if lookup == nil {
		return 0, errors.New("environment lookup is required")
	}
	value, ok := lookup(IdlePerHostEnv)
	if !ok || value == "" {
		return DefaultIdlePerHost, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 || n > maxIdlePerHost || strconv.Itoa(n) != value {
		return 0, fmt.Errorf("%s must be a whole number from 1 to %d, got %q", IdlePerHostEnv, maxIdlePerHost, value)
	}
	return n, nil
}

// SetIdlePerHost sets the idle connections of every edge built after the call.
func SetIdlePerHost(n int) {
	if n >= 1 {
		idlePerHost.Store(int64(n))
	}
}

// newTransport is the edge's own transport. The shared default transport keeps
// two idle connections per host and has no response-header timeout, so one
// stuck web container held a browser's request until the browser gave up.
// Compression is left to the browser: the edge relays the bytes the web
// container chose (a pre-compressed file stays pre-compressed).
func newTransport() *http.Transport {
	idle := int(idlePerHost.Load())
	return &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          2 * idle,
		MaxIdleConnsPerHost:   idle,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ExpectContinueTimeout: time.Second,
		DisableCompression:    true,
	}
}

// bufferSize is what a relayed file is copied through. The standard library
// allocates 32 KiB per relayed response when no pool is given.
const bufferSize = 32 * 1024

type bufferPool struct{ pool sync.Pool }

func newBufferPool() *bufferPool {
	return &bufferPool{pool: sync.Pool{New: func() any {
		buffer := make([]byte, bufferSize)
		return &buffer
	}}}
}

// Get returns a buffer of bufferSize bytes. httputil.BufferPool wants a plain
// slice, so the pool holds pointers and Put wraps the slice back.
func (p *bufferPool) Get() []byte { return *(p.pool.Get().(*[]byte)) }

func (p *bufferPool) Put(buffer []byte) {
	if cap(buffer) != bufferSize {
		return // not ours; never grow the pool with odd sizes
	}
	buffer = buffer[:bufferSize]
	p.pool.Put(&buffer)
}

var upstreamErrors metric.Int64Counter

func init() {
	upstreamErrors, _ = otel.Meter("elitea-main").Int64Counter("elitea.webedge.upstream_errors",
		metric.WithDescription("Browser requests the edge could not relay to the web container, by path class and reason."))
}

// pathClass names where a failed request was going, from a closed list. It
// never carries the path itself, a project number or a query string.
func pathClass(path string) string {
	switch {
	case strings.HasPrefix(path, "/app/assets/"):
		return "assets"
	case strings.HasPrefix(path, "/docs"):
		return "docs"
	default:
		return "app"
	}
}

// failureReason is the closed list of what went wrong.
func failureReason(err error) string {
	var netErr net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "client_gone"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	default:
		return "unreachable"
	}
}

// upstreamError answers 502, counts the failure and logs it with the path
// class and the error, never the query string.
func upstreamError(w http.ResponseWriter, r *http.Request, err error) {
	class, reason := pathClass(r.URL.Path), failureReason(err)
	upstreamErrors.Add(r.Context(), 1, metric.WithAttributes(
		attribute.String("path_class", class), attribute.String("reason", reason)))
	if reason != "client_gone" {
		slog.WarnContext(r.Context(), "web edge: upstream failed",
			"path_class", class, "reason", reason, "error", err)
	}
	http.Error(w, "web upstream unavailable", http.StatusBadGateway)
}
