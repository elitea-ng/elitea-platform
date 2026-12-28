package auth

// The single-sign-on planes' failure and limiter signals (ADR-0058 E2.1,
// #2357): one access.authn_failed per refusal branch of the OIDC callback
// and the SAML assertion consumer service, one access.authn_throttled per
// limiter refusal, none for a dependency fault, and nothing the caller or
// the identity provider sent in any of them.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	saml2 "github.com/russellhaering/gosaml2"
	"golang.org/x/oauth2"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
)

const signalClientKey = "198.51.100.4"

// hostileMarker is planted in every value the caller or the provider
// controls; no recorded signal may hold it.
const hostileMarker = "HOSTILE|role=admin\n<x>"

// oidcCall describes one callback around a real Login.
type oidcCall struct {
	loginQuery   string
	authorize    func(*fakeAuthorization)
	unregistered bool // the provider does not know the code
	query        func(url.Values)
	cookies      func([]*http.Cookie) []*http.Cookie
}

func runOIDCCallback(t *testing.T, provider *fakeIdentityProvider, handler *OIDCHandler, call oidcCall) (*httptest.ResponseRecorder, []accesssignal.Refusal) {
	t.Helper()
	loginQuery := call.loginQuery
	if loginQuery == "" {
		loginQuery = "target_to=%2F"
	}
	login := limitedLogin(handler, loginQuery)
	if login.Code != http.StatusFound {
		t.Fatalf("login = %d: %s", login.Code, login.Body.String())
	}
	authorizeURL, err := url.Parse(login.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	code := "code-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	authorization := fakeAuthorization{subject: "subject-1", email: "person@example.test", nonce: authorizeURL.Query().Get("nonce")}
	if call.authorize != nil {
		call.authorize(&authorization)
	}
	if !call.unregistered {
		provider.mu.Lock()
		provider.codes[code] = authorization
		provider.mu.Unlock()
	}
	query := url.Values{"code": {code}, "state": {authorizeURL.Query().Get("state")}}
	if call.query != nil {
		call.query(query)
	}
	request := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?"+query.Encode(), nil)
	cookies := login.Result().Cookies()
	if call.cookies != nil {
		cookies = call.cookies(cookies)
	}
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	sink := &accesssignaltest.Recorder{}
	recorder := httptest.NewRecorder()
	accesssignaltest.Wrap(http.HandlerFunc(handler.Callback), sink, signalClientKey).ServeHTTP(recorder, request)
	return recorder, sink.Refusals()
}

func withoutCookie(name string) func([]*http.Cookie) []*http.Cookie {
	return func(cookies []*http.Cookie) []*http.Cookie {
		kept := cookies[:0:0]
		for _, cookie := range cookies {
			if !strings.HasPrefix(cookie.Name, name+"_") {
				kept = append(kept, cookie)
			}
		}
		return kept
	}
}

func replacedCookie(name, value string) func([]*http.Cookie) []*http.Cookie {
	return func(cookies []*http.Cookie) []*http.Cookie {
		out := make([]*http.Cookie, 0, len(cookies))
		for _, cookie := range cookies {
			if strings.HasPrefix(cookie.Name, name+"_") {
				cookie = &http.Cookie{Name: cookie.Name, Value: value}
			}
			out = append(out, cookie)
		}
		return out
	}
}

func provisionAnswer(err error) func(context.Context, string, string) (string, error) {
	return func(context.Context, string, string) (string, error) { return "", err }
}

// requireOneFailure asserts exactly one access.authn_failed with reason.
func requireOneFailure(t *testing.T, got []accesssignal.Refusal, plane browserapp.SignInPlane, reason browserapp.SignInFailureReason, userID objectids.UserID) {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("signals = %+v, want exactly one %q", got, reason)
	}
	refusal := got[0]
	if refusal.Kind != accesssignal.KindAuthnFailed || refusal.Reason != string(reason) || refusal.Plane != string(plane) ||
		refusal.ClientKey != signalClientKey || refusal.UserGUID != userID || refusal.AccountIdentifier != "" {
		t.Fatalf("signal = %+v, want %s %q user %s with the request's client key", refusal, plane, reason, userID)
	}
}

func TestEveryOIDCCallbackRefusalGivesOneSignalWithItsReason(t *testing.T) {
	provider := newFakeIdentityProvider(t)
	for name, testCase := range map[string]struct {
		call      oidcCall
		provision error
		status    int
		want      browserapp.SignInFailureReason
		wantUser  objectids.UserID
	}{
		"no state cookie": {
			call: oidcCall{cookies: withoutCookie(oidcStateCookie)}, status: http.StatusBadRequest, want: browserapp.SignInStateInvalid,
		},
		"a state that is not this login's": {
			call:   oidcCall{query: func(q url.Values) { q.Set("state", hostileMarker) }},
			status: http.StatusBadRequest, want: browserapp.SignInStateInvalid,
		},
		"the provider ended the login with an error": {
			call:   oidcCall{query: func(q url.Values) { q.Del("code"); q.Set("error", hostileMarker) }},
			status: http.StatusFound, want: browserapp.SignInProviderRefused,
		},
		"no code and no error": {
			call: oidcCall{query: func(q url.Values) { q.Del("code") }}, status: http.StatusBadRequest, want: browserapp.SignInCodeMissing,
		},
		"no PKCE verifier cookie": {
			call: oidcCall{cookies: withoutCookie(oidcPKCECookie)}, status: http.StatusBadRequest, want: browserapp.SignInStateInvalid,
		},
		"the provider refuses the code": {
			call:   oidcCall{unregistered: true, query: func(q url.Values) { q.Set("code", hostileMarker) }},
			status: http.StatusInternalServerError, want: browserapp.SignInCodeRejected,
		},
		"the id_token answers another browser's nonce": {
			call:   oidcCall{cookies: replacedCookie(oidcNonceCookie, "another-nonce")},
			status: http.StatusUnauthorized, want: browserapp.SignInTokenInvalid,
		},
		"a limited sign-in without a recent authentication": {
			call: oidcCall{loginQuery: "max_age=600&target_to=%2Fadmin"}, status: http.StatusFound, want: browserapp.SignInAuthenticationNotRecent,
		},
		"no email claim": {
			call: oidcCall{authorize: func(a *fakeAuthorization) { a.email = "" }}, status: http.StatusBadRequest, want: browserapp.SignInEmailMissing,
		},
		"an email the provider states is unverified": {
			call:   oidcCall{authorize: func(a *fakeAuthorization) { a.unverified = true }},
			status: http.StatusForbidden, want: browserapp.SignInEmailUnverified,
		},
		"a suspended account names that account as the actor": {
			provision: &suspendedError{userID: objectids.UserIDFromTestNumber(42)}, status: http.StatusForbidden, want: browserapp.SignInAccountSuspended, wantUser: objectids.UserIDFromTestNumber(42),
		},
		"a suspended account whose id was not read": {
			provision: errUserSuspended, status: http.StatusForbidden, want: browserapp.SignInAccountSuspended,
		},
		"the reserved break-glass account": {
			provision: errReservedAccount, status: http.StatusForbidden, want: browserapp.SignInReservedAccount,
		},
		"two accounts named": {
			provision: newIdentityConflict(conflictOIDCSubjectHeld), status: http.StatusConflict, want: browserapp.SignInIdentityConflict,
		},
		"a new subject without a verified address": {
			provision: errEmailNotVerified, status: http.StatusForbidden, want: browserapp.SignInEmailUnverified,
		},
	} {
		t.Run(name, func(t *testing.T) {
			handler := provider.handler(t, nil)
			handler.provision = provisionAnswer(testCase.provision)
			recorder, got := runOIDCCallback(t, provider, handler, testCase.call)
			if recorder.Code != testCase.status {
				t.Fatalf("status = %d, want %d: %s", recorder.Code, testCase.status, recorder.Body.String())
			}
			requireOneFailure(t, got, browserapp.SignInPlaneOIDC, testCase.want, testCase.wantUser)
			assertNoCallerText(t, got)
		})
	}
}

func TestAnOIDCDependencyFaultGivesNoSignal(t *testing.T) {
	provider := newFakeIdentityProvider(t)
	handler := provider.handler(t, nil)
	handler.provision = provisionAnswer(errors.New("database unavailable"))
	recorder, got := runOIDCCallback(t, provider, handler, oidcCall{})
	if recorder.Code != http.StatusInternalServerError || len(got) != 0 {
		t.Fatalf("status = %d signals = %+v, want 500 and none", recorder.Code, got)
	}
}

// samlCall describes one ACS post around a real Login.
type samlCall struct {
	noCookie    bool
	noResponse  bool
	response    string
	retrieveErr error
	assertion   func(*saml2.AssertionInfo)
	loginQuery  string
	instant     *time.Time
	provisioned error
}

func runSAMLACS(t *testing.T, call samlCall) (*httptest.ResponseRecorder, []accesssignal.Refusal) {
	t.Helper()
	rig := newACSRig(t)
	rig.handler.provision = func(context.Context, *samlRuntime, string, string, string) (string, error) {
		if call.provisioned != nil {
			return "", call.provisioned
		}
		return objectids.UserIDFromTestNumber(7).String(), nil
	}
	loginQuery := call.loginQuery
	if loginQuery == "" {
		loginQuery = "target_to=%2F"
	}
	login := httptest.NewRecorder()
	rig.handler.Login(login, httptest.NewRequest(http.MethodGet, "/auth/saml/login?"+loginQuery, nil))
	cookie := samlRequestSetCookie(t, login)
	requestID := samlCookieHead(t, rig.handler, cookie).requestID
	rig.handler.retrieveAssertion = func(*samlRuntime, string) (*saml2.AssertionInfo, error) {
		if call.retrieveErr != nil {
			return nil, call.retrieveErr
		}
		assertion := validAssertion()
		data := assertion.Assertions[0].Subject.SubjectConfirmation.SubjectConfirmationData
		data.InResponseTo = requestID
		data.Recipient = "https://elitea.example.com/auth/saml/acs"
		assertion.AuthnInstant = call.instant
		if call.assertion != nil {
			call.assertion(assertion)
		}
		return assertion, nil
	}
	form := url.Values{}
	if !call.noResponse {
		response := call.response
		if response == "" {
			response = "stand-in"
		}
		form.Set("SAMLResponse", response)
	}
	request := httptest.NewRequest(http.MethodPost, "/auth/saml/acs", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if !call.noCookie {
		request.AddCookie(cookie)
	}
	sink := &accesssignaltest.Recorder{}
	recorder := httptest.NewRecorder()
	accesssignaltest.Wrap(http.HandlerFunc(rig.handler.ACS), sink, signalClientKey).ServeHTTP(recorder, request)
	return recorder, sink.Refusals()
}

func TestEverySAMLACSRefusalGivesOneSignalWithItsReason(t *testing.T) {
	stale := time.Now().Add(-2 * time.Hour)
	for name, testCase := range map[string]struct {
		call     samlCall
		status   int
		want     browserapp.SignInFailureReason
		wantUser objectids.UserID
	}{
		"no login request cookie": {call: samlCall{noCookie: true}, status: http.StatusBadRequest, want: browserapp.SignInStateInvalid},
		"no SAMLResponse":         {call: samlCall{noResponse: true}, status: http.StatusBadRequest, want: browserapp.SignInRequestInvalid},
		"the assertion fails verification": {
			call:   samlCall{response: hostileMarker, retrieveErr: errors.New("signature invalid")},
			status: http.StatusUnauthorized, want: browserapp.SignInAssertionInvalid,
		},
		"the assertion answers another request": {
			call: samlCall{assertion: func(a *saml2.AssertionInfo) {
				a.Assertions[0].Subject.SubjectConfirmation.SubjectConfirmationData.InResponseTo = "another-request"
			}},
			status: http.StatusUnauthorized, want: browserapp.SignInAssertionInvalid,
		},
		"a ForceAuthn sign-in with a stale AuthnInstant": {
			call:   samlCall{loginQuery: "max_age=900&target_to=%2Fadmin", instant: &stale},
			status: http.StatusFound, want: browserapp.SignInAuthenticationNotRecent,
		},
		"no email address": {
			call:   samlCall{assertion: func(a *saml2.AssertionInfo) { a.NameID = "opaque-" + hostileMarker }},
			status: http.StatusBadRequest, want: browserapp.SignInEmailMissing,
		},
		"a suspended account names that account as the actor": {
			call: samlCall{provisioned: &suspendedError{userID: objectids.UserIDFromTestNumber(9)}}, status: http.StatusForbidden,
			want: browserapp.SignInAccountSuspended, wantUser: objectids.UserIDFromTestNumber(9),
		},
		"the reserved break-glass account": {
			call: samlCall{provisioned: errReservedAccount}, status: http.StatusForbidden, want: browserapp.SignInReservedAccount,
		},
		"a link bound to another provider": {
			call: samlCall{provisioned: newIdentityConflict(conflictProviderNotBound)}, status: http.StatusConflict,
			want: browserapp.SignInIdentityConflict,
		},
		"two accounts named": {
			call: samlCall{provisioned: newIdentityConflict(conflictOIDCSubjectHeld)}, status: http.StatusConflict,
			want: browserapp.SignInIdentityConflict,
		},
	} {
		t.Run(name, func(t *testing.T) {
			recorder, got := runSAMLACS(t, testCase.call)
			if recorder.Code != testCase.status {
				t.Fatalf("status = %d, want %d: %s", recorder.Code, testCase.status, recorder.Body.String())
			}
			requireOneFailure(t, got, browserapp.SignInPlaneSAML, testCase.want, testCase.wantUser)
			assertNoCallerText(t, got)
		})
	}
}

func TestASAMLDependencyFaultAndASuccessGiveNoSignal(t *testing.T) {
	recorder, got := runSAMLACS(t, samlCall{provisioned: errors.New("database unavailable")})
	if recorder.Code != http.StatusInternalServerError || len(got) != 0 {
		t.Fatalf("dependency fault: status = %d signals = %+v", recorder.Code, got)
	}
	recorder, got = runSAMLACS(t, samlCall{})
	if recorder.Code != http.StatusFound || len(got) != 0 {
		t.Fatalf("success: status = %d signals = %+v", recorder.Code, got)
	}
}

// A limiter refusal at the single-sign-on writer gives one
// access.authn_throttled with the key the attempt was counted under and the
// stage; the 429 and Retry-After are unchanged.
func TestASingleSignOnLimiterRefusalGivesOneThrottledSignal(t *testing.T) {
	for name, testCase := range map[string]struct {
		serve func(http.ResponseWriter, *http.Request)
		path  string
		stage browserapp.BrowserAttemptStage
		plane browserapp.SignInPlane
	}{
		"OIDC callback": {
			serve: envOnlyOIDCHandler().WithAttemptLimiter(&countingAdmitter{limit: 0, retry: 2 * time.Second}, peerAddresses{}).Callback,
			path:  "/auth/oidc/callback?code=" + url.QueryEscape(hostileMarker), stage: browserapp.BrowserAttemptOIDCCallback,
			plane: browserapp.SignInPlaneOIDC,
		},
		"SAML ACS": {
			serve: samlCookieHandler(t, true).WithAttemptLimiter(&countingAdmitter{limit: 0, retry: 2 * time.Second}, peerAddresses{}).ACS,
			path:  "/auth/saml/acs", stage: browserapp.BrowserAttemptSAMLACS, plane: browserapp.SignInPlaneSAML,
		},
	} {
		t.Run(name, func(t *testing.T) {
			sink := &accesssignaltest.Recorder{}
			recorder := httptest.NewRecorder()
			request := signInRequest(http.MethodPost, testCase.path, "192.0.2.7:4000")
			// The request's own client key differs: the signal carries the
			// limiter's key.
			accesssignaltest.Wrap(http.HandlerFunc(testCase.serve), sink, signalClientKey).ServeHTTP(recorder, request)
			if recorder.Code != http.StatusTooManyRequests || recorder.Header().Get("Retry-After") != "2" {
				t.Fatalf("status = %d Retry-After = %q", recorder.Code, recorder.Header().Get("Retry-After"))
			}
			got := sink.Refusals()
			if len(got) != 1 || got[0].Kind != accesssignal.KindAuthnThrottled || got[0].ClientKey != "192.0.2.7" ||
				got[0].Stage != string(testCase.stage) || got[0].Plane != string(testCase.plane) {
				t.Fatalf("signals = %+v, want one throttled with the limiter's key and stage", got)
			}
			assertNoCallerText(t, got)
		})
	}
}

// assertNoCallerText fails when any recorded field holds the hostile
// marker or the address the provider asserted.
func assertNoCallerText(t *testing.T, got []accesssignal.Refusal) {
	t.Helper()
	for _, refusal := range got {
		serialized, err := json.Marshal(refusal)
		if err != nil {
			t.Fatal(err)
		}
		for _, planted := range []string{"HOSTILE", "person@example.test", "alice@corp.com", "opaque-"} {
			if strings.Contains(string(serialized), planted) {
				t.Fatalf("signal holds caller-supplied text %q: %s", planted, serialized)
			}
		}
	}
}

// Only a refusal of the code is the caller's: a timeout or a rate limit of
// the token endpoint is a dependency fault (#2357 review).
func TestOnlyARefusedCodeIsCodeRejected(t *testing.T) {
	for status, want := range map[int]bool{
		http.StatusBadRequest: true, http.StatusUnauthorized: true, http.StatusForbidden: true,
		http.StatusNotFound: false, http.StatusRequestTimeout: false, http.StatusTooManyRequests: false,
		http.StatusInternalServerError: false, http.StatusBadGateway: false,
	} {
		err := fmt.Errorf("exchange: %w", &oauth2.RetrieveError{Response: &http.Response{StatusCode: status}})
		if got := codeRejected(err); got != want {
			t.Errorf("codeRejected(%d) = %v, want %v", status, got, want)
		}
	}
	if codeRejected(errors.New("dial tcp: refused")) {
		t.Error("a network error is code_rejected")
	}
}
