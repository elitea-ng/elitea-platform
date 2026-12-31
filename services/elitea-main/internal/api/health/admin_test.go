package health_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/health"
)

// downChecks name the dependencies that the detailed body names.
func downChecks() []health.Check {
	return []health.Check{
		{Name: "database", Critical: true, Probe: func(context.Context) (string, string) {
			return health.StateUnavailable, "connection refused"
		}},
		{Name: "nats_bus", Probe: func(context.Context) (string, string) { return health.StateOK, "" }},
	}
}

func adminRequest(handler http.Handler, method, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, nil)
	// The kubelet arrives from the node, not from loopback.
	request.RemoteAddr = "10.0.0.7:51000"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, request)
	return rec
}

// The admin /readyz is 503 while a critical dependency is down, and its body
// names no dependency, no state word of one and no cause.
func TestAdminReadyzNamesNoDependencyWhenOneIsDown(t *testing.T) {
	handler := health.AdminHandler(health.Deps{Checks: downChecks()})
	rec := adminRequest(handler, http.MethodGet, "/readyz")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	body := rec.Body.String()
	for _, leak := range []string{"database", "nats", "connection refused", "unavailable", "checks"} {
		if strings.Contains(strings.ToLower(body), leak) {
			t.Errorf("admin /readyz body %q names %q", body, leak)
		}
	}
	if !strings.Contains(body, `"not_ready"`) {
		t.Errorf("body = %q, want the status word not_ready", body)
	}
}

func TestAdminReadyzIsOKWhenReadyAndWhenOnlyDegraded(t *testing.T) {
	ok := health.Deps{Checks: []health.Check{{Name: "database", Critical: true, Probe: func(context.Context) (string, string) { return health.StateOK, "" }}}}
	degraded := health.Deps{Checks: []health.Check{
		{Name: "database", Critical: true, Probe: func(context.Context) (string, string) { return health.StateOK, "" }},
		{Name: "nats_bus", Probe: func(context.Context) (string, string) { return health.StateReconnecting, "reconnecting" }},
	}}
	for name, deps := range map[string]health.Deps{"ready": ok, "degraded": degraded} {
		rec := adminRequest(health.AdminHandler(deps), http.MethodGet, "/readyz")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", name, rec.Code)
		}
		if got := strings.TrimSpace(rec.Body.String()); got != `{"status":"ready"}` {
			t.Errorf("%s: body = %q", name, got)
		}
	}
}

// The database-only form of Deps (no Checks) keeps its answer too.
func TestAdminReadyzWithTheDatabaseOnlyDeps(t *testing.T) {
	down := health.AdminHandler(health.Deps{DB: &mockChecker{err: errors.New("db down")}})
	if rec := adminRequest(down, http.MethodGet, "/readyz"); rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "db") {
		t.Fatalf("db down: %d %q", rec.Code, rec.Body.String())
	}
	up := health.AdminHandler(health.Deps{DB: &mockChecker{}})
	if rec := adminRequest(up, http.MethodGet, "/readyz"); rec.Code != http.StatusOK {
		t.Fatalf("db up: %d", rec.Code)
	}
}

func TestAdminListenerAnswersOnlyTheProbePaths(t *testing.T) {
	handler := health.AdminHandler(health.Deps{Checks: downChecks()})
	for path, want := range map[string]int{"/healthz": 200, "/startupz": 200} {
		if rec := adminRequest(handler, http.MethodGet, path); rec.Code != want {
			t.Errorf("GET %s = %d, want %d", path, rec.Code, want)
		}
	}
	for _, path := range []string{"/", "/metrics", "/api/v2/anything", "/readyz/x", "/debug/pprof/"} {
		if rec := adminRequest(handler, http.MethodGet, path); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
	}
	if rec := adminRequest(handler, http.MethodPost, "/readyz"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /readyz = %d, want 405", rec.Code)
	}
}

// The public port keeps its rule: the detailed /readyz body is for a probe
// inside the container only. The admin listener does not change that.
func TestPublicReadyzStaysContainerLocalWithTheAdminListener(t *testing.T) {
	r := health.RoutesWithDeps(health.Deps{Checks: downChecks()})
	request := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	request.RemoteAddr = "10.0.0.7:51000"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, request)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("public /readyz from a pod peer = %d, want 404", rec.Code)
	}
}

// The gate holds /readyz at 503 until the public listener is serving, and
// drops it again when shutdown starts, whatever the dependencies say.
func TestAdminReadyzFollowsTheGate(t *testing.T) {
	gate := &health.Gate{}
	handler := health.AdminHandlerWithGate(health.Deps{DB: &mockChecker{}}, gate)
	if rec := adminRequest(handler, http.MethodGet, "/readyz"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("before serving: %d, want 503", rec.Code)
	}
	gate.MarkServing()
	if rec := adminRequest(handler, http.MethodGet, "/readyz"); rec.Code != http.StatusOK {
		t.Fatalf("while serving: %d, want 200", rec.Code)
	}
	gate.MarkDraining()
	if rec := adminRequest(handler, http.MethodGet, "/readyz"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("after shutdown started: %d, want 503", rec.Code)
	}
	if rec := adminRequest(handler, http.MethodGet, "/healthz"); rec.Code != http.StatusOK {
		t.Fatalf("/healthz must not follow the gate: %d", rec.Code)
	}
}
