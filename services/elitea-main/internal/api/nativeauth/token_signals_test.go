package nativeauth_test

// The native sign-in refusals become signals (ADR-0058 E2.3, #2359): one
// access.authn_failed per refused token request (invalid_client,
// invalid_grant, code_replay, and the refresh refusals), one
// access.authn_throttled per failure-limit refusal, none for a malformed
// request, and nothing the caller sent in any field. The first tests need
// no database; the grant tests run on the PostgreSQL harness.

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
	nativeapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/nativeauth"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

const nativeClientKey = "198.51.100.7"

func signalRouter(t *testing.T) http.Handler {
	t.Helper()
	handler := nativeapi.New(nativeapi.Config{
		Registry:     domain.NewRegistry([]domain.Client{fileClient()}, nil),
		PublicOrigin: testOrigin,
		Addresses:    fixedAddress(nativeClientKey),
	})
	router := chi.NewRouter()
	handler.Mount(router)
	return router
}

func postNative(router http.Handler, sink accesssignal.Sink, path, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder := httptest.NewRecorder()
	accesssignaltest.Wrap(router, sink, nativeClientKey).ServeHTTP(recorder, request)
	return recorder
}

func requireOne(t *testing.T, got []accesssignal.Refusal, kind accesssignal.Kind, reason, stage string) {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("signals = %+v, want one", got)
	}
	r := got[0]
	if r.Kind != kind || r.Reason != reason || r.Stage != stage || r.Plane != nativeapi.SignalPlane ||
		r.ProjectID.Valid() || r.UserGUID != (objectids.UserID{}) || r.ClientKey != nativeClientKey {
		t.Fatalf("signal = %+v, want %s %s%s", r, kind, reason, stage)
	}
	if reason != "" && !slices.Contains(nativeapi.SignalReasons, reason) {
		t.Fatalf("reason %q is not in the closed set", reason)
	}
}

func TestANativeTokenRequestForAnUnknownClientGivesOneSignal(t *testing.T) {
	sink := &accesssignaltest.Recorder{}
	body := "grant_type=authorization_code&client_id=dev.elitea.nobody&code=x&redirect_uri=x&code_verifier=" + testVerifier
	if rec := postNative(signalRouter(t), sink, nativeapi.TokenPath, body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rec.Code)
	}
	requireOne(t, sink.Refusals(), accesssignal.KindAuthnFailed, nativeapi.SignalReasonInvalidClient, "")
}

func TestAMalformedNativeTokenRequestGivesNoSignal(t *testing.T) {
	sink := &accesssignaltest.Recorder{}
	router := signalRouter(t)
	for _, body := range []string{
		"grant_type=authorization_code",
		"grant_type=password&client_id=" + testClientID,
		"grant_type=authorization_code&client_id=" + testClientID + "&code=x&redirect_uri=x&code_verifier=short",
	} {
		if rec := postNative(router, sink, nativeapi.TokenPath, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%q answered %d, want 400", body, rec.Code)
		}
	}
	if got := sink.Refusals(); len(got) != 0 {
		t.Fatalf("signals = %+v, want none for a malformed request", got)
	}
}

func TestANativeTokenLimiterRefusalGivesOneThrottledSignal(t *testing.T) {
	sink := &accesssignaltest.Recorder{}
	router := signalRouter(t)
	body := "grant_type=authorization_code&client_id=dev.elitea.nobody&code=x&redirect_uri=x&code_verifier=" + testVerifier
	for attempt := 1; attempt <= 20; attempt++ {
		postNative(router, sink, nativeapi.TokenPath, body)
	}
	// Each refused request, also the one that reached the limit, is one
	// failed signal.
	if got := sink.Refusals(); len(got) != 20 {
		t.Fatalf("got %d signals for 20 refused requests", len(got))
	}
	sink.Reset()
	if rec := postNative(router, sink, nativeapi.TokenPath, body); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", rec.Code)
	}
	requireOne(t, sink.Refusals(), accesssignal.KindAuthnThrottled, "", nativeapi.SignalStageToken)
}

func TestANativeRevokeLimiterRefusalGivesOneThrottledSignal(t *testing.T) {
	sink := &accesssignaltest.Recorder{}
	router := signalRouter(t)
	for attempt := 1; attempt <= 60; attempt++ {
		postNative(router, sink, nativeapi.RevokePath, "token=x")
	}
	if got := sink.Refusals(); len(got) != 0 {
		t.Fatalf("signals = %+v before the limit, want none", got)
	}
	if rec := postNative(router, sink, nativeapi.RevokePath, "token=x"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", rec.Code)
	}
	requireOne(t, sink.Refusals(), accesssignal.KindAuthnThrottled, "", nativeapi.SignalStageRevoke)
}

func TestANativeRevokeForAnUnknownClientGivesOneSignal(t *testing.T) {
	sink := &accesssignaltest.Recorder{}
	body := "token=x&client_id=dev.elitea.nobody"
	if rec := postNative(signalRouter(t), sink, nativeapi.RevokePath, body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rec.Code)
	}
	requireOne(t, sink.Refusals(), accesssignal.KindAuthnFailed, nativeapi.SignalReasonInvalidClient, "")
}

func TestNoNativeSignalHoldsWhatTheCallerSent(t *testing.T) {
	sink := &accesssignaltest.Recorder{}
	router := signalRouter(t)
	hostile := url.Values{
		"grant_type": {"authorization_code"}, "client_id": {"hostile.client"}, "code": {"elnac_hostile_code"},
		"redirect_uri": {"hostile:/cb"}, "code_verifier": {testVerifier},
	}
	postNative(router, sink, nativeapi.TokenPath, hostile.Encode())
	got := sink.Refusals()
	if len(got) != 1 {
		t.Fatalf("got %d signals, want 1", len(got))
	}
	if held := accesssignaltest.FieldsHolding(got, "hostile", testVerifier); len(held) != 0 {
		t.Fatalf("a signal holds caller text: %v", held)
	}
}

/* ── grants, on the PostgreSQL harness ───────────────────────────────────── */

func withSignals(s *stack, sink accesssignal.Sink) {
	s.router = accesssignaltest.Wrap(s.router, sink, nativeClientKey)
}

func TestEveryRefusedNativeGrantGivesOneSignal(t *testing.T) {
	s := newStack(t, withRedelivery(30*time.Second))
	sink := &accesssignaltest.Recorder{}
	withSignals(s, sink)
	userID := s.seedUser("signals@example.test")
	codeForm := func(code string) url.Values {
		return url.Values{
			"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {testRedirect},
			"client_id": {testClientID}, "code_verifier": {testVerifier},
		}
	}

	// An invalid code.
	sink.Reset()
	if rec, _ := s.token(codeForm("elnac_unknown")); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid code = %d", rec.Code)
	}
	requireReason(t, sink.Refusals(), nativeapi.SignalReasonInvalidGrant)

	// A replayed code: the replay also revokes the device and keeps its
	// audit row.
	code := s.signIn(userID, "signals@example.test")
	pair := s.exchange(code)
	sink.Reset()
	if rec, _ := s.token(codeForm(code)); rec.Code != http.StatusBadRequest {
		t.Fatalf("replay = %d", rec.Code)
	}
	requireReason(t, sink.Refusals(), nativeapi.SignalReasonCodeReplay)
	if !slices.ContainsFunc(s.audit.actions(), func(a string) bool { return strings.Contains(a, "authorization code replayed") }) {
		t.Fatalf("the replay audit row is missing: %q", s.audit.actions())
	}
	// The replay revoked the family: its refresh token is a revoked device.
	sink.Reset()
	if rec, _ := s.refresh(pair.RefreshToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("refresh of a revoked family = %d", rec.Code)
	}
	requireReason(t, sink.Refusals(), nativeapi.SignalReasonDeviceRevoked)

	// An invalid refresh token.
	sink.Reset()
	if rec, _ := s.refresh("elnrt_unknown"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid refresh = %d", rec.Code)
	}
	requireReason(t, sink.Refusals(), nativeapi.SignalReasonRefreshInvalid)

	// A reused refresh token outside the re-delivery window.
	pair = s.exchange(s.signIn(userID, "signals@example.test"))
	if rec, _ := s.refresh(pair.RefreshToken); rec.Code != http.StatusOK {
		t.Fatalf("first refresh = %d", rec.Code)
	}
	s.advance(31 * time.Second)
	sink.Reset()
	if rec, _ := s.refresh(pair.RefreshToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("reuse = %d", rec.Code)
	}
	requireReason(t, sink.Refusals(), nativeapi.SignalReasonRefreshReuse)

	// A grant that succeeds gives none.
	sink.Reset()
	s.exchange(s.signIn(userID, "signals@example.test"))
	for _, r := range sink.Refusals() {
		if r.Kind == accesssignal.KindAuthnFailed && r.Plane == nativeapi.SignalPlane {
			t.Fatalf("a successful sign-in gave %+v", r)
		}
	}
}

func requireReason(t *testing.T, got []accesssignal.Refusal, reason string) {
	t.Helper()
	var native []accesssignal.Refusal
	for _, r := range got {
		if r.Plane == nativeapi.SignalPlane {
			native = append(native, r)
		}
	}
	requireOne(t, native, accesssignal.KindAuthnFailed, reason, "")
}

func TestANativeAuthorizeLimiterRefusalGivesOneThrottledSignal(t *testing.T) {
	s := newStack(t, withAddresses(fixedAddress(nativeClientKey)))
	sink := &accesssignaltest.Recorder{}
	withSignals(s, sink)
	for attempt := 1; attempt <= 30; attempt++ {
		if got := authorizeOutcome(t, s); got != "continue" {
			t.Fatalf("authorization %d = %q, want continue", attempt, got)
		}
	}
	if got := sink.Refusals(); len(got) != 0 {
		t.Fatalf("signals = %+v before the limit, want none", got)
	}
	if got := authorizeOutcome(t, s); got != "temporarily_unavailable" {
		t.Fatalf("31st authorization = %q, want temporarily_unavailable", got)
	}
	requireOne(t, sink.Refusals(), accesssignal.KindAuthnThrottled, "", nativeapi.SignalStageAuthorize)
}
