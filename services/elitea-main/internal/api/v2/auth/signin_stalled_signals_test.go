package auth

// A single-sign-on refusal never waits for its signal (ADR-0058 E2, exit
// criterion 9 of #2356, #3445): with an ingest that never returns, 1 000
// refused OIDC callbacks and 1 000 refused SAML assertions each keep their
// status and answer inside the deadline.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

const stalledDeadline = 2 * time.Second

// oidcStateRefusal is a callback whose state cookie is not this server's.
func oidcStateRefusal(ctx context.Context) *http.Request {
	request := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?code=c&state=s", nil).WithContext(ctx)
	request.AddCookie(&http.Cookie{Name: oidcAttemptCookie(oidcStateCookie, "s"), Value: "not-this-servers"})
	return request
}

// samlCookieRefusal is an assertion post without the login request cookie.
func samlCookieRefusal(ctx context.Context) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "/auth/saml/acs",
		strings.NewReader(url.Values{"SAMLResponse": {"stand-in"}}.Encode())).WithContext(ctx)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return request
}

func TestAnOIDCCallbackFloodNeverWaitsForTheSignalBuffer(t *testing.T) {
	handler := http.HandlerFunc(envOnlyOIDCHandler().Callback)
	// The refusal is a signalled one.
	probe := &accesssignaltest.Recorder{}
	recorder := httptest.NewRecorder()
	accesssignaltest.Wrap(handler, probe, signalClientKey).ServeHTTP(recorder, oidcStateRefusal(context.Background()))
	requireOneFailure(t, probe.Refusals(), browserapp.SignInPlaneOIDC, browserapp.SignInStateInvalid, objectids.UserID{})

	sink, stalled := signaltest.StalledRefusalSink(t)
	served := accesssignaltest.Wrap(handler, sink, signalClientKey)
	signaltest.RequireRefusalsNeverWait(t, stalled, 1000, stalledDeadline, func(ctx context.Context, _ int) int {
		recorder := httptest.NewRecorder()
		served.ServeHTTP(recorder, oidcStateRefusal(ctx))
		return recorder.Code
	}, signaltest.StatusIs(http.StatusBadRequest))
}

func TestASAMLAssertionFloodNeverWaitsForTheSignalBuffer(t *testing.T) {
	handler := http.HandlerFunc(samlCookieHandler(t, true).ACS)
	probe := &accesssignaltest.Recorder{}
	recorder := httptest.NewRecorder()
	accesssignaltest.Wrap(handler, probe, signalClientKey).ServeHTTP(recorder, samlCookieRefusal(context.Background()))
	requireOneFailure(t, probe.Refusals(), browserapp.SignInPlaneSAML, browserapp.SignInStateInvalid, objectids.UserID{})

	sink, stalled := signaltest.StalledRefusalSink(t)
	served := accesssignaltest.Wrap(handler, sink, signalClientKey)
	signaltest.RequireRefusalsNeverWait(t, stalled, 1000, stalledDeadline, func(ctx context.Context, _ int) int {
		recorder := httptest.NewRecorder()
		served.ServeHTTP(recorder, samlCookieRefusal(ctx))
		return recorder.Code
	}, signaltest.StatusIs(http.StatusBadRequest))
}
