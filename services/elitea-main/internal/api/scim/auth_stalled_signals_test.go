package scim

// A SCIM credential refusal never waits for its signal (ADR-0058 E2, exit
// criterion 9 of #2356, #3445): with an ingest that never returns, 1 000
// refused bearers and 1 000 refused token requests (the failure limit
// included) each keep their status and answer inside the deadline.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

func TestASCIMRefusalFloodNeverWaitsForTheSignalBuffer(t *testing.T) {
	wrong := url.Values{"grant_type": {"client_credentials"}, "client_id": {"scimc_id"}, "client_secret": {"wrong"}}
	for _, test := range []struct {
		name    string
		handler http.Handler
		request func() *http.Request
		accept  func(int) bool
	}{
		{name: "bearer check", handler: bearerHandler(newAuthFixture()),
			request: func() *http.Request {
				request := httptest.NewRequest(http.MethodGet, BasePath+"/Users", nil)
				request.Header.Set("Authorization", "Bearer scim_revoked")
				return request
			}, accept: signaltest.StatusIs(http.StatusUnauthorized)},
		// The failure limit refuses after tokenFailureLimit: both answers
		// are refusals.
		{name: "token endpoint", handler: NewTokenHandler(newAuthFixture(), fixedAddress(signalClientKey)),
			request: func() *http.Request { return tokenRequest(wrong) },
			accept:  signaltest.StatusIs(http.StatusUnauthorized, http.StatusTooManyRequests)},
	} {
		t.Run(test.name, func(t *testing.T) {
			// The refusal is a signalled one.
			probe := &accesssignaltest.Recorder{}
			if recorder := serveWithSink(test.handler, probe, test.request()); !test.accept(recorder.Code) || len(probe.Refusals()) != 1 {
				t.Fatalf("status %d signals %+v, want a refusal and one signal", recorder.Code, probe.Refusals())
			}
			sink, stalled := signaltest.StalledRefusalSink(t)
			signaltest.RequireRefusalsNeverWait(t, stalled, 1000, 2*time.Second, func(ctx context.Context, _ int) int {
				return serveWithSink(test.handler, sink, test.request().WithContext(ctx)).Code
			}, test.accept)
		})
	}
}
