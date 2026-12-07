package api_test

// Router-level wiring of the CSP report route (ADR-0058 E9.9a): POST
// /api/v2/telemetry/csp is public (no credential), answers 204 with no body
// and no CORS header, and offers a valid report's signal to the configured
// buffer's pre-authentication budget.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

type cspRecordingBuffer struct {
	mu     sync.Mutex
	offers []securitysignal.Budget
	types  []string
}

func (b *cspRecordingBuffer) Offer(budget securitysignal.Budget, in securitysignal.Input) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.offers = append(b.offers, budget)
	b.types = append(b.types, in.Type)
	return true
}

func TestCSPReportRouteIsPublicAndAlwaysAnswers204(t *testing.T) {
	cfg := buildMinimalRouterConfig(t, telemetryValidator{}, nil, nil)
	buf := &cspRecordingBuffer{}
	cfg.CSPSignals = buf
	r := api.NewRouter(cfg)

	post := func(contentType, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v2/telemetry/csp", strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	valid := `{"csp-report":{"effective-directive":"script-src","blocked-uri":"https://cdn.example.com/a.js","disposition":"enforce"}}`
	for _, c := range []struct{ name, contentType, body string }{
		{"valid", "application/csp-report", valid},
		{"malformed", "application/csp-report", "{"},
		{"oversize", "application/csp-report", strings.Repeat("x", 9<<10)},
	} {
		rec := post(c.contentType, c.body)
		if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Fatalf("%s: %d %q, want 204 with no body", c.name, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("%s: a CORS header was set", c.name)
		}
	}
	buf.mu.Lock()
	defer buf.mu.Unlock()
	if len(buf.offers) != 1 || buf.offers[0] != securitysignal.BudgetPreAuth || buf.types[0] != "device.csp_violation" {
		t.Fatalf("offers %v %v, want one device.csp_violation on the pre-authentication budget", buf.offers, buf.types)
	}
}
