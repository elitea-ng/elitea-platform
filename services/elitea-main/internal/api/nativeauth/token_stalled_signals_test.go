package nativeauth_test

// A native token refusal never waits for its signal (ADR-0058 E2, exit
// criterion 9 of #2356, #3445): with an ingest that never returns, 1 000
// refused token requests (the failure limit included) each keep their
// status and answer inside the deadline.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
	nativeapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

func TestANativeTokenRefusalFloodNeverWaitsForTheSignalBuffer(t *testing.T) {
	body := "grant_type=authorization_code&client_id=dev.elitea.nobody&code=x&redirect_uri=x&code_verifier=" + testVerifier
	// The refusal is a signalled one.
	probe := &accesssignaltest.Recorder{}
	if rec := postNative(signalRouter(t), probe, nativeapi.TokenPath, body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rec.Code)
	}
	requireOne(t, probe.Refusals(), accesssignal.KindAuthnFailed, nativeapi.SignalReasonInvalidClient, "")

	sink, stalled := signaltest.StalledRefusalSink(t)
	served := accesssignaltest.Wrap(signalRouter(t), sink, nativeClientKey)
	// The failure limit refuses after 20: both answers are refusals.
	signaltest.RequireRefusalsNeverWait(t, stalled, 1000, 2*time.Second, func(ctx context.Context, _ int) int {
		request := httptest.NewRequestWithContext(ctx, http.MethodPost, nativeapi.TokenPath, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recorder := httptest.NewRecorder()
		served.ServeHTTP(recorder, request)
		return recorder.Code
	}, signaltest.StatusIs(http.StatusUnauthorized, http.StatusTooManyRequests))
}
