package configurations_test

// The global provider writes derive platform.llm_route_changed from their
// admin.access.changed events (ADR-0059 R1.6, issue #2510), in the write's
// transaction.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

func TestGlobalProviderRouteChangesDeriveOneSignalEach(t *testing.T) {
	pool := newCreateEchoPool(t)
	signaltest.ApplyLedger(t, pool)
	signaltest.Install(t)
	router := providerEventRouter(pool)

	created := platformSurfacePost(t, router, "/gateway/providers", map[string]any{
		"elitea_title": "autotest_provider_signals",
		"type":         "open_ai",
		"data":         map[string]any{"api_base": "http://autotest.invalid/v1"},
	})
	if created.Code != http.StatusCreated && created.Code != http.StatusOK {
		t.Fatalf("POST = %d: %s", created.Code, created.Body.String())
	}
	var row struct {
		ID objectids.ConfigurationID `json:"id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &row); err != nil || row.ID == (objectids.ConfigurationID{}) {
		t.Fatalf("decode the created provider %s: %v", created.Body.String(), err)
	}
	path := "/gateway/providers/" + row.ID.String()
	// Changing the base URL.
	if recorder := adminProviderDo(t, router, http.MethodPut, path,
		map[string]any{"data": map[string]any{"api_base": "http://moved.autotest.invalid/v1"}}); recorder.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", recorder.Code, recorder.Body.String())
	}
	// A label edit is no route change: no event, no signal.
	if recorder := adminProviderDo(t, router, http.MethodPut, path, map[string]any{"label": "Renamed"}); recorder.Code != http.StatusOK {
		t.Fatalf("PUT label = %d: %s", recorder.Code, recorder.Body.String())
	}
	if recorder := adminProviderDo(t, router, http.MethodDelete, path, nil); recorder.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d: %s", recorder.Code, recorder.Body.String())
	}

	signals := signaltest.Signals(t, pool)
	if len(signals) != 3 || len(providerEvents(t, pool)) != 3 {
		t.Fatalf("signals = %+v, want one per route change (create, base URL, delete)", signals)
	}
	for _, s := range signals {
		if s.Type != securitysignal.TypeLLMRouteChanged || s.Severity != securitysignal.SeverityHigh || s.ProjectID != objectids.ProjectIDFromTestNumber(0) {
			t.Errorf("signal %+v", s)
		}
		if s.Actor.Type != "user" || s.Actor.ID == "00000000-0000-0000-0000-000000000007" {
			t.Errorf("actor %+v, want a subject surrogate", s.Actor)
		}
	}
}
