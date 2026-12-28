package mcp

// A governed MCP refusal never waits for its signal (ADR-0058 E2, exit
// criterion 9 of #2356, #3445): with an ingest that never returns, 1 000
// refused tokens each keep their 401 and answer inside the deadline.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

func TestAGovernedMCPRefusalFloodNeverWaitsForTheSignalBuffer(t *testing.T) {
	h := newInboundHarness(t, false)
	router := h.router(true)
	foreign := "Bearer " + h.token(t, map[string]any{"aud": "https://other.example.com/mcp"})
	// The refusal is a signalled one.
	probe := &accesssignaltest.Recorder{}
	if recorder := callWithSink(router, probe, "/app/00000000-0000-0000-0000-000000000007/mcp", foreign); recorder.Code != http.StatusUnauthorized ||
		len(probe.Refusals()) != 1 || probe.Refusals()[0].Reason != SignalReasonTokenInvalid {
		t.Fatalf("status %d signals %+v, want 401 and one token_invalid", recorder.Code, probe.Refusals())
	}

	sink, stalled := signaltest.StalledRefusalSink(t)
	served := accesssignaltest.Wrap(router, sink, mcpClientKey)
	signaltest.RequireRefusalsNeverWait(t, stalled, 1000, 2*time.Second, func(ctx context.Context, _ int) int {
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/app/00000000-0000-0000-0000-000000000007/mcp",
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", foreign)
		recorder := httptest.NewRecorder()
		served.ServeHTTP(recorder, request)
		return recorder.Code
	}, signaltest.StatusIs(http.StatusUnauthorized))
}
