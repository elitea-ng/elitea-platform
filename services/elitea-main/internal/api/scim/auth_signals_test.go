package scim

// The SCIM refusals become signals (ADR-0058 E2.3, #2359): one per refused
// credential of the bearer check and of the token endpoint, one throttled
// signal per failure-limit refusal, none for a request with no credential
// or a dependency fault, and no signal holds what the caller sent.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
)

const signalClientKey = "203.0.113.9"

// serveWithSink runs handler with sink on the request, as the composition
// root does.
func serveWithSink(handler http.Handler, sink accesssignal.Sink, request *http.Request) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	accesssignaltest.Wrap(handler, sink, signalClientKey).ServeHTTP(recorder, request)
	return recorder
}

func bearerHandler(credentials Credentials) http.Handler {
	return Authenticate(credentials)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
}

func TestEveryRefusedSCIMBearerGivesOneSignal(t *testing.T) {
	credentials := newAuthFixture()
	for _, test := range []struct {
		name    string
		prepare func(*http.Request)
		reason  string // "" = no signal
	}{
		{name: "unknown bearer", reason: SignalReasonBearerInvalid,
			prepare: func(r *http.Request) { r.Header.Set("Authorization", "Bearer scim_revoked") }},
		{name: "basic credentials", reason: SignalReasonBearerMalformed,
			prepare: func(r *http.Request) { r.SetBasicAuth("scimc_id", "scimcs_secret") }},
		{name: "empty bearer", reason: SignalReasonBearerMalformed,
			prepare: func(r *http.Request) { r.Header.Set("Authorization", "Bearer ") }},
		{name: "no authorization header", prepare: func(*http.Request) {}},
		{name: "a browser session only", prepare: func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: "elitea_session", Value: "opaque"})
		}},
		{name: "accepted bearer", prepare: func(r *http.Request) { r.Header.Set("Authorization", "Bearer scim_bearer") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			sink := &accesssignaltest.Recorder{}
			request := httptest.NewRequest(http.MethodGet, BasePath+"/Users", nil)
			test.prepare(request)
			serveWithSink(bearerHandler(credentials), sink, request)
			got := sink.Refusals()
			if test.reason == "" {
				require.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			require.Equal(t, accesssignal.KindAuthnFailed, got[0].Kind)
			require.Equal(t, test.reason, got[0].Reason)
			require.Equal(t, SignalPlaneBearer, got[0].Plane)
			require.Equal(t, signalClientKey, got[0].ClientKey)
			require.Zero(t, got[0].ProjectID)
			require.Zero(t, got[0].UserGUID)
			require.True(t, slices.Contains(SignalReasons, got[0].Reason))
		})
	}
}

func TestEveryRefusedSCIMTokenRequestGivesOneSignal(t *testing.T) {
	for _, test := range []struct {
		name   string
		form   url.Values
		reason string
	}{
		{name: "wrong secret", reason: SignalReasonClientInvalid,
			form: url.Values{"grant_type": {"client_credentials"}, "client_id": {"scimc_id"}, "client_secret": {"wrong"}}},
		{name: "unknown client", reason: SignalReasonClientInvalid,
			form: url.Values{"grant_type": {"client_credentials"}, "client_id": {"scimc_nobody"}, "client_secret": {"x"}}},
		{name: "a client id without a secret", reason: SignalReasonClientCredentialsIncomplete,
			form: url.Values{"grant_type": {"client_credentials"}, "client_id": {"scimc_id"}}},
		{name: "no client credential", form: url.Values{"grant_type": {"client_credentials"}}},
		{name: "unsupported grant", form: url.Values{"grant_type": {"password"}}},
		{name: "issued", form: url.Values{"grant_type": {"client_credentials"}, "client_id": {"scimc_id"}, "client_secret": {"scimcs_secret"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			sink := &accesssignaltest.Recorder{}
			handler := NewTokenHandler(newAuthFixture(), fixedAddress(signalClientKey))
			serveWithSink(handler, sink, tokenRequest(test.form))
			got := sink.Refusals()
			if test.reason == "" {
				require.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			require.Equal(t, accesssignal.KindAuthnFailed, got[0].Kind)
			require.Equal(t, test.reason, got[0].Reason)
			require.Equal(t, SignalPlaneToken, got[0].Plane)
		})
	}
}

func tokenRequest(form url.Values) *http.Request {
	request := httptest.NewRequest(http.MethodPost, TokenPath, strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return request
}

func TestASCIMTokenLimiterRefusalGivesOneThrottledSignal(t *testing.T) {
	sink := &accesssignaltest.Recorder{}
	handler := NewTokenHandler(newAuthFixture(), fixedAddress(signalClientKey))
	wrong := url.Values{"grant_type": {"client_credentials"}, "client_id": {"scimc_id"}, "client_secret": {"wrong"}}
	for i := 0; i < tokenFailureLimit; i++ {
		serveWithSink(handler, sink, tokenRequest(wrong))
	}
	// Each failure, also the one that reached the limit (answered 429), is
	// one failed signal.
	require.Len(t, sink.Refusals(), tokenFailureLimit)
	sink.Reset()
	recorder := serveWithSink(handler, sink, tokenRequest(wrong))
	require.Equal(t, http.StatusTooManyRequests, recorder.Code)
	got := sink.Refusals()
	require.Len(t, got, 1)
	require.Equal(t, accesssignal.KindAuthnThrottled, got[0].Kind)
	require.Equal(t, SignalStageToken, got[0].Stage)
	require.Equal(t, SignalPlaneToken, got[0].Plane)
}

func TestNoSCIMSignalHoldsWhatTheCallerSent(t *testing.T) {
	const (
		bearer = "scim_hostile_bearer_<script>"
		client = "scimc_hostile_client"
		secret = "scimcs_hostile_secret"
	)
	sink := &accesssignaltest.Recorder{}
	request := httptest.NewRequest(http.MethodGet, BasePath+"/Users", nil)
	request.Header.Set("Authorization", "Bearer "+bearer)
	serveWithSink(bearerHandler(newAuthFixture()), sink, request)
	request = httptest.NewRequest(http.MethodGet, BasePath+"/Users", nil)
	request.Header.Set("Authorization", "Hostile "+bearer)
	serveWithSink(bearerHandler(newAuthFixture()), sink, request)
	handler := NewTokenHandler(newAuthFixture(), fixedAddress(signalClientKey))
	serveWithSink(handler, sink, tokenRequest(url.Values{
		"grant_type": {"client_credentials"}, "client_id": {client}, "client_secret": {secret},
	}))
	serveWithSink(handler, sink, tokenRequest(url.Values{"grant_type": {"client_credentials"}, "client_id": {client}}))
	basic := tokenRequest(url.Values{"grant_type": {"client_credentials"}})
	basic.SetBasicAuth(client, secret)
	serveWithSink(handler, sink, basic)
	got := sink.Refusals()
	require.Len(t, got, 5)
	require.Empty(t, accesssignaltest.FieldsHolding(got, bearer, client, secret, "hostile"))
}

func TestSCIMDependencyFaultsGiveNoSignal(t *testing.T) {
	failing := newAuthFixture()
	failing.fail = errors.New("connection refused")
	sink := &accesssignaltest.Recorder{}
	request := httptest.NewRequest(http.MethodGet, BasePath+"/Users", nil)
	request.Header.Set("Authorization", "Bearer scim_bearer")
	require.Equal(t, http.StatusServiceUnavailable, serveWithSink(bearerHandler(failing), sink, request).Code)
	require.Equal(t, http.StatusServiceUnavailable, serveWithSink(bearerHandler(nil), sink, request).Code)
	recorder := serveWithSink(NewTokenHandler(failing, fixedAddress(signalClientKey)), sink, tokenRequest(url.Values{
		"grant_type": {"client_credentials"}, "client_id": {"scimc_id"}, "client_secret": {"scimcs_secret"},
	}))
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
	require.Empty(t, sink.Refusals())
}
