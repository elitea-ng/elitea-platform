package health

import (
	"net/http"
	"sync/atomic"
)

// Gate holds the admin /readyz back until the public listener is bound and
// serving, and drops it as soon as shutdown starts. The probe reads it in
// memory: a self-request through the public port would put the probe's load
// back on the port the admin listener exists to relieve.
type Gate struct {
	serving  atomic.Bool
	draining atomic.Bool
}

// MarkServing says the public listener is bound and serving.
func (g *Gate) MarkServing() { g.serving.Store(true) }

// MarkDraining says shutdown has started: the pod is no longer ready.
func (g *Gate) MarkDraining() { g.draining.Store(true) }

// Ready is true from MarkServing until MarkDraining.
func (g *Gate) Ready() bool { return g.serving.Load() && !g.draining.Load() }

// The fixed bodies of the admin listener. They are the same on every call and
// name no dependency: an answer that listed the database or NATS would tell a
// caller on the pod network which part is down (#2955).
const (
	adminBodyOK      = `{"status":"ok"}`
	adminBodyReady   = `{"status":"ready"}`
	adminBodyStarted = `{"status":"started"}`
	adminBodyNotOK   = `{"status":"not_ready"}`
)

// AdminHandler is the handler of the small admin listener the chart's probes
// call (ELITEA_ADMIN_ADDR). That listener is not on the Ingress and not on
// the Service, so the kubelet reaches it by pod address, and a kubelet probe
// no longer has to start the binary inside the pod's CPU limit.
//
// It answers three paths with a fixed body each: /healthz, /readyz and
// /startupz. /readyz runs the same evaluation as the container-local /readyz
// (same checks, same monitor, same 200 or 503), and then writes only the
// status word; the detailed body stays on the loopback path of the public
// port.
func AdminHandler(deps Deps) http.Handler { return AdminHandlerWithGate(deps, nil) }

// AdminHandlerWithGate is AdminHandler with a Gate: /readyz is 503 while the
// gate is closed, whatever the dependencies say. A nil gate is always open.
func AdminHandlerWithGate(deps Deps, gate *Gate) http.Handler {
	ready := readinessHandler(deps)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeAdmin(w, http.StatusOK, adminBodyOK)
	})
	mux.HandleFunc("GET /startupz", func(w http.ResponseWriter, _ *http.Request) {
		writeAdmin(w, http.StatusOK, adminBodyStarted)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if gate != nil && !gate.Ready() {
			writeAdmin(w, http.StatusServiceUnavailable, adminBodyNotOK)
			return
		}
		code := &statusOnly{}
		ready(code, r)
		if code.status == http.StatusOK || code.status == 0 {
			writeAdmin(w, http.StatusOK, adminBodyReady)
			return
		}
		writeAdmin(w, http.StatusServiceUnavailable, adminBodyNotOK)
	})
	return mux
}

// statusOnly takes the status code of the readiness handler and drops its
// body, which names each dependency.
type statusOnly struct {
	status int
	header http.Header
}

func (s *statusOnly) Header() http.Header {
	if s.header == nil {
		s.header = http.Header{}
	}
	return s.header
}
func (s *statusOnly) Write(p []byte) (int, error) { return len(p), nil }
func (s *statusOnly) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
}

func writeAdmin(w http.ResponseWriter, code int, body string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(body + "\n"))
}
