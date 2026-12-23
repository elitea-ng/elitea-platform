package spi

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/observability/servermetrics"
)

// DefaultAdminAddr is where the host's admin port listens when
// <PREFIX>ADMIN_ADDR is not set.
const DefaultAdminAddr = ":9090"

// AdminHandler serves the admin port: /healthz (the process is up) and
// /readyz (every readiness check passes — Server.Readiness, the same checks
// the provider service's Health reports). Plain HTTP and no mTLS, like every
// other service's health port: the kubelet and the container probe present
// no client certificate, and the gRPC listener requires one, so a pod whose
// readiness is false (a lost owner claim, #1359) could otherwise never leave
// the Service. /metrics serves the capacity gauges (MetricsText) and, with
// WithMetrics, the server series of this port and of the gRPC listener
// (ADR-0058 E8.8: request count, 5xx count and duration). Nothing else is
// served here.
func AdminHandler(server *Server) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		ready, checks := server.Readiness(r.Context())
		if !ready {
			var failing []string
			for name, ok := range checks {
				if !ok {
					failing = append(failing, name)
				}
			}
			sort.Strings(failing)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "not ready: "+strings.Join(failing, ",")+"\n")
			return
		}
		_, _ = io.WriteString(w, "ready\n")
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		// Buffered whole: a pipeline that fails answers 500, never a 200
		// that silently lacks the families after the hand-written ones.
		var body bytes.Buffer
		body.WriteString(server.MetricsText())
		if err := server.metrics.WriteTextContext(r.Context(), &body); err != nil {
			http.Error(w, "metrics unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write(body.Bytes())
	})
	return servermetrics.NewHTTP(server.metrics.MeterProvider(), "/healthz", "/readyz", "/metrics").Handler(mux)
}

// The capacity gauges an autoscaler reads. An invocation runs on the replica
// that accepted it, start to end, and nothing queues it anywhere else, so the
// load of a replica is its own in-flight count. A Prometheus scaler divides
// the sum over the replicas by the slots of one.
//
// Admission refuses a slot holder when every slot of the fleet is busy, so
// the in-flight sum never goes above the fleet's slots: alone it cannot ask
// for one more replica. The refusal counter has a `reason` label
// (RefusalReasons). Only reason="fleet_full" is demand that was turned
// away; the scaler adds its recent increase to the in-flight sum. A
// draining refusal is a replica that goes away, and local_full happens only
// without a durable store (one replica); neither is demand.
const (
	MetricInvocationsInFlight = "elitea_subapp_invocations_in_flight"
	MetricInvocationSlots     = "elitea_subapp_invocation_slots"
	MetricSlotRefusals        = "elitea_subapp_slot_refusals_total"
	// MetricReplicaAdmitting is 1 while this replica admits new work and 0
	// once it drains. A Prometheus scaler counts the replicas at 1 and holds
	// the fleet at that many while any invocation runs (#3906), as the
	// postgresql scaler does with host_replicas.
	MetricReplicaAdmitting = "elitea_subapp_replica_admitting"
)

// MetricsText is the admin port's /metrics body, in the Prometheus text
// format: the in-flight gauge and the slot count Slots reports as total.
func (s *Server) MetricsText() string {
	app := strconv.Quote(s.app.Name)
	var b strings.Builder
	fmt.Fprintf(&b, "# HELP %s Invocations this replica is running now.\n# TYPE %s gauge\n%s{app=%s} %d\n",
		MetricInvocationsInFlight, MetricInvocationsInFlight, MetricInvocationsInFlight, app, s.manager.InFlight())
	fmt.Fprintf(&b, "# HELP %s Invocations one replica runs at once: <PREFIX>MAX_PARALLEL_WORKERS, the total its slots report.\n# TYPE %s gauge\n%s{app=%s} %d\n",
		MetricInvocationSlots, MetricInvocationSlots, MetricInvocationSlots, app, s.settings.MaxParallelWorkers)
	admitting := 0
	if s.manager.Admitting() {
		admitting = 1
	}
	fmt.Fprintf(&b, "# HELP %s 1 while this replica admits new invocations, 0 once it drains (SIGTERM). A scaler holds the fleet at the replicas that admit while any invocation runs.\n# TYPE %s gauge\n%s{app=%s} %d\n",
		MetricReplicaAdmitting, MetricReplicaAdmitting, MetricReplicaAdmitting, app, admitting)
	fmt.Fprintf(&b, "# HELP %s Slot-holding invocations this replica refused, by reason: fleet_full (every slot of the fleet was busy), draining (this replica was shutting down), local_full (every slot of this replica was busy, without a durable store).\n# TYPE %s counter\n",
		MetricSlotRefusals, MetricSlotRefusals)
	for _, reason := range RefusalReasons {
		fmt.Fprintf(&b, "%s{app=%s,reason=%s} %d\n", MetricSlotRefusals, app, strconv.Quote(reason), s.manager.RefusalsFor(reason))
	}
	return b.String()
}
