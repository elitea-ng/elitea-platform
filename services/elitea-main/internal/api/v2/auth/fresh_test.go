package auth

// The fresh sign-in of the OIDC and SAML planes (ADR-0064 §4, issue 3835),
// over the fake identity provider and the stand-in assertion the ordinary
// tests use, with the in-memory flow store that the PostgreSQL suite also
// holds to the same rules.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	saml2 "github.com/russellhaering/gosaml2"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth/freshauthtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identityrepo"
)

var freshPerson = objectids.UserIDFromTestNumber(7)

func newFreshService(t *testing.T) *freshauth.Service {
	t.Helper()
	service, err := freshauth.New(freshauthtest.NewMemory(),
		freshauth.WithOffered(func(context.Context, freshauth.Method) bool { return true }))
	require.NoError(t, err)
	return service
}

func beginFresh(t *testing.T, service *freshauth.Service, method freshauth.Method) freshauth.Flow {
	t.Helper()
	flow, err := service.Begin(context.Background(), freshauth.BeginInput{
		UserID: freshPerson, RequestID: "plan-1", Method: method, ReturnTo: "/approve?plan=1",
	})
	require.NoError(t, err)
	return flow
}

func consumeFresh(service *freshauth.Service, flow freshauth.Flow) (freshauth.Result, error) {
	return service.Consume(context.Background(), freshauth.ConsumeInput{ID: flow.ID, UserID: freshPerson, RequestID: "plan-1"})
}

// noSessionCookie fails when a response sets a cookie of a browser session.
func noSessionCookie(t *testing.T, recorder *httptest.ResponseRecorder) {
	t.Helper()
	for _, cookie := range recorder.Result().Cookies() {
		require.NotEqual(t, browsersession.CookieName, cookie.Name, "a session cookie was set: %+v", cookie)
	}
}

/* ── OpenID Connect ────────────────────────────────────────────────────── */

type oidcFreshRig struct {
	provider *fakeIdentityProvider
	handler  *OIDCHandler
	service  *freshauth.Service
	sessions *memorySessions
	user     objectids.UserID
	lookups  error
}

func newOIDCFreshRig(t *testing.T) *oidcFreshRig {
	t.Helper()
	rig := &oidcFreshRig{provider: newFakeIdentityProvider(t), service: newFreshService(t), sessions: newMemorySessions(), user: freshPerson}
	manager, err := browsersession.NewManager(rig.sessions, browsersession.Policy{IdleTimeout: time.Hour, AbsoluteLifetime: 24 * time.Hour})
	require.NoError(t, err)
	rig.handler = rig.provider.handler(t, nil).WithSessionManager(manager).WithFreshSignIn(rig.service)
	rig.handler.lookupFresh = func(context.Context, identityrepo.ProviderBinding, string) (objectids.UserID, error) {
		return rig.user, rig.lookups
	}
	return rig
}

func (rig *oidcFreshRig) start(t *testing.T, flow freshauth.Flow, extra string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.handler.FreshLogin(recorder, httptest.NewRequest(http.MethodGet, flow.URL+extra, nil))
	return recorder
}

// callback answers the provider's redirect of start with a code for authTime.
func (rig *oidcFreshRig) callback(t *testing.T, start *httptest.ResponseRecorder, authTime *time.Time, mutate func(*fakeAuthorization)) *httptest.ResponseRecorder {
	t.Helper()
	require.Equal(t, http.StatusFound, start.Code, start.Body.String())
	authorize, err := url.Parse(start.Header().Get("Location"))
	require.NoError(t, err)
	code := "code-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	authorization := fakeAuthorization{subject: "subject-1", email: "person@example.test",
		nonce: authorize.Query().Get("nonce"), authTime: authTime}
	if mutate != nil {
		mutate(&authorization)
	}
	rig.provider.mu.Lock()
	rig.provider.codes[code] = authorization
	rig.provider.mu.Unlock()
	request := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?code="+url.QueryEscape(code)+
		"&state="+url.QueryEscape(authorize.Query().Get("state")), nil)
	for _, cookie := range start.Result().Cookies() {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	rig.handler.Callback(recorder, request)
	return recorder
}

func TestAnOIDCFreshSignInAsksTheProviderToAuthenticateAgainNow(t *testing.T) {
	rig := newOIDCFreshRig(t)
	flow := beginFresh(t, rig.service, freshauth.MethodOIDC)
	// Nothing in the query reaches the two requests.
	start := rig.start(t, flow, "&prompt=none&max_age=900")
	require.Equal(t, http.StatusFound, start.Code, start.Body.String())
	authorize, err := url.Parse(start.Header().Get("Location"))
	require.NoError(t, err)
	query := authorize.Query()
	require.Equal(t, "login", query.Get("prompt"))
	require.Equal(t, "0", query.Get("max_age"))
	require.NotEmpty(t, query.Get("nonce"))
	require.NotEmpty(t, query.Get("state"))
	require.Equal(t, "S256", query.Get("code_challenge_method"))
	require.NotEmpty(t, query.Get("code_challenge"))
	noSessionCookie(t, start)
	for _, cookie := range start.Result().Cookies() {
		require.True(t, strings.HasPrefix(cookie.Name, "oidc_fresh_"), "unexpected cookie %s", cookie.Name)
	}
	require.Empty(t, rig.sessions.rows)
}

func TestAnOIDCFreshSignInWithAVerifiedFreshAuthTimeCompletesWithoutASession(t *testing.T) {
	rig := newOIDCFreshRig(t)
	flow := beginFresh(t, rig.service, freshauth.MethodOIDC)
	authTime := time.Now().Add(-time.Second).Truncate(time.Second)

	recorder := rig.callback(t, rig.start(t, flow, ""), &authTime, nil)
	require.Equal(t, http.StatusFound, recorder.Code, recorder.Body.String())
	require.Equal(t, freshauth.ReturnURL("/approve?plan=1", flow.ID), recorder.Header().Get("Location"))
	noSessionCookie(t, recorder)
	require.Empty(t, rig.sessions.rows, "no browser session is created")
	for _, cookie := range recorder.Result().Cookies() {
		require.Negative(t, cookie.MaxAge, "the callback only clears the attempt's cookies: %+v", cookie)
	}

	result, err := consumeFresh(rig.service, flow)
	require.NoError(t, err)
	require.True(t, result.AuthenticatedAt.Equal(authTime), "the instant is the verified auth_time")
	_, err = consumeFresh(rig.service, flow)
	require.ErrorIs(t, err, freshauth.ErrConsumed)
}

func TestAnOIDCFreshSignInWithAnAbsentOrOldAuthTimeIsRefused(t *testing.T) {
	old := time.Now().Add(-90 * time.Second)
	for name, authTime := range map[string]*time.Time{"absent": nil, "before the start less 60 seconds": &old} {
		t.Run(name, func(t *testing.T) {
			rig := newOIDCFreshRig(t)
			flow := beginFresh(t, rig.service, freshauth.MethodOIDC)
			recorder := rig.callback(t, rig.start(t, flow, ""), authTime, nil)
			require.Equal(t, freshauth.ReturnURL("/approve?plan=1", flow.ID), recorder.Header().Get("Location"))
			noSessionCookie(t, recorder)
			require.Empty(t, rig.sessions.rows)
			_, err := consumeFresh(rig.service, flow)
			var refused *freshauth.RefusedError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, freshauth.RefusedNotRecent, refused.Reason)
		})
	}
}

func TestAnOIDCFreshSignInOfAnotherAccountIsRefused(t *testing.T) {
	now := time.Now()
	for name, setup := range map[string]func(*oidcFreshRig){
		"another account":   func(rig *oidcFreshRig) { rig.user = objectids.UserIDFromTestNumber(8) },
		"no account linked": func(rig *oidcFreshRig) { rig.lookups = errNoLinkedAccount },
	} {
		t.Run(name, func(t *testing.T) {
			rig := newOIDCFreshRig(t)
			setup(rig)
			flow := beginFresh(t, rig.service, freshauth.MethodOIDC)
			recorder := rig.callback(t, rig.start(t, flow, ""), &now, nil)
			require.Equal(t, http.StatusFound, recorder.Code)
			require.Empty(t, rig.sessions.rows)
			_, err := consumeFresh(rig.service, flow)
			var refused *freshauth.RefusedError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, freshauth.RefusedOtherPerson, refused.Reason)
		})
	}
}

func TestAnOIDCFreshSignInChecksStateNoncePKCEAndTheCookieKind(t *testing.T) {
	now := time.Now()
	t.Run("a nonce the browser did not send", func(t *testing.T) {
		rig := newOIDCFreshRig(t)
		flow := beginFresh(t, rig.service, freshauth.MethodOIDC)
		recorder := rig.callback(t, rig.start(t, flow, ""), &now, func(a *fakeAuthorization) { a.nonce = "other" })
		require.Equal(t, http.StatusUnauthorized, recorder.Code)
		_, err := consumeFresh(rig.service, flow)
		require.ErrorIs(t, err, freshauth.ErrRefused)
	})
	t.Run("a missing PKCE verifier", func(t *testing.T) {
		rig := newOIDCFreshRig(t)
		flow := beginFresh(t, rig.service, freshauth.MethodOIDC)
		start := rig.start(t, flow, "")
		authorize, _ := url.Parse(start.Header().Get("Location"))
		request := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?code=x&state="+url.QueryEscape(authorize.Query().Get("state")), nil)
		for _, cookie := range start.Result().Cookies() {
			if !strings.HasPrefix(cookie.Name, oidcFreshPKCECookie) {
				request.AddCookie(cookie)
			}
		}
		recorder := httptest.NewRecorder()
		rig.handler.Callback(recorder, request)
		require.Equal(t, http.StatusBadRequest, recorder.Code)
		_, err := consumeFresh(rig.service, flow)
		require.ErrorIs(t, err, freshauth.ErrRefused)
	})
	t.Run("another state than the cookie holds", func(t *testing.T) {
		rig := newOIDCFreshRig(t)
		flow := beginFresh(t, rig.service, freshauth.MethodOIDC)
		start := rig.start(t, flow, "")
		request := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?code=x&state=forged", nil)
		for _, cookie := range start.Result().Cookies() {
			request.AddCookie(cookie)
		}
		recorder := httptest.NewRecorder()
		rig.handler.Callback(recorder, request)
		require.NotEqual(t, http.StatusFound, recorder.Code)
		require.Empty(t, rig.sessions.rows)
		_, err := consumeFresh(rig.service, flow)
		require.ErrorIs(t, err, freshauth.ErrNotCompleted, "a forged callback does not even close the flow")
	})
	t.Run("an ordinary state cookie is not a fresh one", func(t *testing.T) {
		rig := newOIDCFreshRig(t)
		ordinary := httptest.NewRecorder()
		rig.handler.Login(ordinary, httptest.NewRequest(http.MethodGet, "/auth/oidc/login", nil))
		authorize, _ := url.Parse(ordinary.Header().Get("Location"))
		var stateValue string
		for _, cookie := range ordinary.Result().Cookies() {
			if strings.HasPrefix(cookie.Name, oidcStateCookie+"_") {
				stateValue = cookie.Value
			}
		}
		flow := beginFresh(t, rig.service, freshauth.MethodOIDC)
		_, ok := rig.handler.consumeFreshState(stateValue, authorize.Query().Get("state"))
		require.False(t, ok)
		_ = flow
	})
}

func TestAnOIDCFreshRouteNeedsAnOpenFlowOfItsOwnMethod(t *testing.T) {
	rig := newOIDCFreshRig(t)
	for name, target := range map[string]string{
		"no flow":      "/auth/oidc/fresh",
		"unknown flow": "/auth/oidc/fresh?flow=" + objectids.UserIDFromTestNumber(99).String(),
		"a SAML flow":  beginFresh(t, rig.service, freshauth.MethodSAML).URL,
	} {
		recorder := httptest.NewRecorder()
		rig.handler.FreshLogin(recorder, httptest.NewRequest(http.MethodGet, target, nil))
		require.Equal(t, http.StatusBadRequest, recorder.Code, name)
	}
	bare := rig.provider.handler(t, nil)
	recorder := httptest.NewRecorder()
	bare.FreshLogin(recorder, httptest.NewRequest(http.MethodGet, "/auth/oidc/fresh?flow="+objectids.UserIDFromTestNumber(1).String(), nil))
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code, "without the primitive the route is unavailable")
}

/* ── SAML ──────────────────────────────────────────────────────────────── */

type samlFreshRig struct {
	handler  *SAMLHandler
	service  *freshauth.Service
	sessions *memorySessions
	user     objectids.UserID
	// requests are the SAML request IDs the flows were started with.
	requests map[objectids.ObjectID]string
}

func newSAMLFreshRig(t *testing.T) *samlFreshRig {
	t.Helper()
	rig := &samlFreshRig{service: newFreshService(t), sessions: newMemorySessions(), user: freshPerson,
		requests: map[objectids.ObjectID]string{}}
	manager, err := browsersession.NewManager(rig.sessions, browsersession.Policy{IdleTimeout: time.Hour, AbsoluteLifetime: 24 * time.Hour})
	require.NoError(t, err)
	rig.handler = samlCookieHandler(t, true).WithSessionManager(manager).WithFreshSignIn(rig.service)
	rig.handler.lookupFresh = func(context.Context, identityrepo.ProviderBinding, string) (objectids.UserID, error) {
		return rig.user, nil
	}
	return rig
}

func (rig *samlFreshRig) start(t *testing.T, flow freshauth.Flow) (*httptest.ResponseRecorder, *http.Cookie, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.handler.FreshLogin(recorder, httptest.NewRequest(http.MethodGet, flow.URL, nil))
	document := samlRequestDocument(t, recorder)
	row, err := rig.service.Open(context.Background(), flow.ID, freshauth.MethodSAML)
	require.NoError(t, err)
	rig.requests[flow.ID] = row.SAMLRequestID
	return recorder, samlRequestSetCookie(t, recorder), document
}

// post answers the request with an assertion whose AuthnInstant is instant
// and which answers inResponseTo ("": the request of the flow).
func (rig *samlFreshRig) post(t *testing.T, cookie *http.Cookie, flow freshauth.Flow, instant *time.Time, inResponseTo string) *httptest.ResponseRecorder {
	t.Helper()
	if inResponseTo == "" {
		inResponseTo = rig.requests[flow.ID]
	}
	rig.handler.retrieveAssertion = func(*samlRuntime, string) (*saml2.AssertionInfo, error) {
		assertion := validAssertion()
		data := assertion.Assertions[0].Subject.SubjectConfirmation.SubjectConfirmationData
		data.InResponseTo = inResponseTo
		data.Recipient = "https://elitea.example.com/auth/saml/acs"
		assertion.AuthnInstant = instant
		return assertion, nil
	}
	request := httptest.NewRequest(http.MethodPost, "/auth/saml/acs",
		strings.NewReader(url.Values{"SAMLResponse": {"stand-in"}}.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	rig.handler.ACS(recorder, request)
	return recorder
}

func TestASAMLFreshSignInForcesAuthenticationAndBindsTheRequest(t *testing.T) {
	rig := newSAMLFreshRig(t)
	flow := beginFresh(t, rig.service, freshauth.MethodSAML)
	recorder, cookie, document := rig.start(t, flow)
	require.Contains(t, document, `ForceAuthn="true"`)
	require.Empty(t, rig.sessions.rows)
	for _, set := range recorder.Result().Cookies() {
		require.Equal(t, samlRequestCookie, set.Name)
	}
	// The cookie verifies as a fresh one only: the ordinary reader refuses it.
	ordinary := httptest.NewRequest(http.MethodPost, "/auth/saml/acs", nil)
	ordinary.AddCookie(cookie)
	_, ok := rig.handler.readRequestCookie(ordinary)
	require.False(t, ok)
	row, err := rig.service.Open(context.Background(), flow.ID, freshauth.MethodSAML)
	require.NoError(t, err)
	require.NotEmpty(t, row.SAMLRequestID)
	require.Contains(t, document, row.SAMLRequestID)
}

func TestASAMLFreshSignInWithAFreshAuthnInstantCompletesWithoutASession(t *testing.T) {
	rig := newSAMLFreshRig(t)
	flow := beginFresh(t, rig.service, freshauth.MethodSAML)
	_, cookie, _ := rig.start(t, flow)
	instant := time.Now().Add(-time.Second).UTC().Truncate(time.Second)

	recorder := rig.post(t, cookie, flow, &instant, "")
	require.Equal(t, http.StatusFound, recorder.Code, recorder.Body.String())
	require.Equal(t, freshauth.ReturnURL("/approve?plan=1", flow.ID), recorder.Header().Get("Location"))
	noSessionCookie(t, recorder)
	require.Empty(t, rig.sessions.rows)
	result, err := consumeFresh(rig.service, flow)
	require.NoError(t, err)
	require.True(t, result.AuthenticatedAt.Equal(instant))

	// One time: the same response posted again finds no open flow.
	again := rig.post(t, cookie, flow, &instant, "")
	require.Equal(t, http.StatusBadRequest, again.Code)
	require.Empty(t, rig.sessions.rows)
}

func TestASAMLFreshSignInRefusesOldMissingForeignAndUnboundAnswers(t *testing.T) {
	old := time.Now().Add(-5 * time.Minute)
	now := time.Now()
	for name, testCase := range map[string]struct {
		instant      *time.Time
		inResponseTo string
		user         objectids.UserID
		wantReason   freshauth.Refusal
	}{
		"an old AuthnInstant":      {instant: &old, wantReason: freshauth.RefusedNotRecent},
		"no AuthnInstant":          {wantReason: freshauth.RefusedNotRecent},
		"another person":           {instant: &now, user: objectids.UserIDFromTestNumber(8), wantReason: freshauth.RefusedOtherPerson},
		"a response of an old ask": {instant: &now, inResponseTo: "_old", wantReason: freshauth.RefusedUnbound},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newSAMLFreshRig(t)
			if testCase.user.Valid() {
				rig.user = testCase.user
			}
			flow := beginFresh(t, rig.service, freshauth.MethodSAML)
			_, cookie, _ := rig.start(t, flow)
			recorder := rig.post(t, cookie, flow, testCase.instant, testCase.inResponseTo)
			noSessionCookie(t, recorder)
			require.Empty(t, rig.sessions.rows)
			_, err := consumeFresh(rig.service, flow)
			var refused *freshauth.RefusedError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, testCase.wantReason, refused.Reason)
		})
	}
}
