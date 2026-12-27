package auth

// The fresh sign-in of the OIDC and SAML planes (ADR-0064 §4, issue 3835),
// over the fake identity provider and the stand-in assertion the ordinary
// tests use, with the in-memory flow store that the PostgreSQL suite also
// holds to the same rules.

import (
	"context"
	"fmt"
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
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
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
		UserID: freshPerson, SessionDigest: freshauthtest.Session(1), RequestID: "plan-1", Method: method,
		ReturnTo: "/approve?plan=1",
	})
	require.NoError(t, err)
	return flow
}

func consumeFresh(service *freshauth.Service, flow freshauth.Flow) (freshauth.Result, error) {
	return service.Consume(context.Background(), freshauth.ConsumeInput{
		ID: flow.ID, UserID: freshPerson, RequestID: "plan-1", SessionDigest: freshauthtest.Session(1)})
}

// sessionCookie is the session cookie of browser n: the value freshauthtest.Session(n) is the digest of.
func sessionCookie(n int) *http.Cookie {
	return &http.Cookie{Name: browsersession.CookieName, Value: fmt.Sprintf("session-cookie-%d", n)}
}

// signalRecorder collects the refusals a request hands to its signal sink.
type signalRecorder struct{ refusals []accesssignal.Refusal }

func (r *signalRecorder) AccessRefused(refusal accesssignal.Refusal) {
	r.refusals = append(r.refusals, refusal)
}

func (r *signalRecorder) attach(request *http.Request) *http.Request {
	return request.WithContext(accesssignal.WithSink(request.Context(), r))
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
	// session is the browser that makes the requests: 0 none, n the cookie of sessionCookie(n).
	session int
	signals signalRecorder
}

func newOIDCFreshRig(t *testing.T) *oidcFreshRig {
	t.Helper()
	rig := &oidcFreshRig{provider: newFakeIdentityProvider(t), service: newFreshService(t), sessions: newMemorySessions(), user: freshPerson, session: 1}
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
	request := httptest.NewRequest(http.MethodGet, flow.URL+extra, nil)
	if rig.session > 0 {
		request.AddCookie(sessionCookie(rig.session))
	}
	rig.handler.FreshLogin(recorder, request)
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
	if rig.session > 0 {
		request.AddCookie(sessionCookie(rig.session))
	}
	recorder := httptest.NewRecorder()
	rig.handler.Callback(recorder, rig.signals.attach(request))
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
		request.AddCookie(sessionCookie(1))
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
	// session is the browser that makes the requests: 0 none, n the cookie of sessionCookie(n).
	session int
	signals signalRecorder
	// requests are the SAML request IDs the flows were started with.
	requests map[objectids.ObjectID]string
}

func newSAMLFreshRig(t *testing.T) *samlFreshRig {
	t.Helper()
	rig := &samlFreshRig{service: newFreshService(t), sessions: newMemorySessions(), user: freshPerson, session: 1,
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
	request := httptest.NewRequest(http.MethodGet, flow.URL, nil)
	if rig.session > 0 {
		request.AddCookie(sessionCookie(rig.session))
	}
	rig.handler.FreshLogin(recorder, request)
	document := samlRequestDocument(t, recorder)
	row, err := rig.service.Open(context.Background(), flow.ID, freshauth.MethodSAML, []string{freshauthtest.Session(1)})
	require.NoError(t, err)
	rig.requests[flow.ID] = row.SAMLRequestID
	return recorder, samlFreshSetCookie(t, recorder), document
}

// samlFreshSetCookie is the fresh request cookie a response set.
func samlFreshSetCookie(t *testing.T, recorder *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == samlFreshRequestCookie {
			return cookie
		}
	}
	require.FailNow(t, "no fresh request cookie was set")
	return nil
}

// acs posts the answer to the ACS with the given cookies; hop is the marker
// of the re-post the same-site hop page makes.
func (rig *samlFreshRig) acs(t *testing.T, cookies []*http.Cookie, hop bool, relayState string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"SAMLResponse": {"stand-in"}}
	if relayState != "" {
		form.Set("RelayState", relayState)
	}
	if hop {
		form.Set(samlHopField, "1")
	}
	request := httptest.NewRequest(http.MethodPost, "/auth/saml/acs", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	rig.handler.ACS(recorder, rig.signals.attach(request))
	return recorder
}

// answer sets what the provider's response says: an assertion whose AuthnInstant
// is instant and which answers inResponseTo ("": the request of the flow).
func (rig *samlFreshRig) answer(flow freshauth.Flow, instant *time.Time, inResponseTo string) {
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
}

// post is what a browser does with the provider's answer: a cross-site POST,
// which carries no Lax session cookie, then (when the ACS asks for it) the
// same-site re-post of the hop page, which carries the session cookie of the
// browser.
func (rig *samlFreshRig) post(t *testing.T, cookie *http.Cookie, flow freshauth.Flow, instant *time.Time, inResponseTo string) *httptest.ResponseRecorder {
	t.Helper()
	rig.answer(flow, instant, inResponseTo)
	first := rig.acs(t, []*http.Cookie{cookie}, false, samlFreshRelayState)
	if !strings.Contains(first.Body.String(), samlHopField) {
		return first
	}
	require.Empty(t, first.Result().Cookies(), "the hop neither clears nor sets a cookie")
	second := []*http.Cookie{cookie}
	if rig.session > 0 {
		second = append(second, sessionCookie(rig.session))
	}
	return rig.acs(t, second, true, samlFreshRelayState)
}

func TestASAMLFreshSignInForcesAuthenticationAndBindsTheRequest(t *testing.T) {
	rig := newSAMLFreshRig(t)
	flow := beginFresh(t, rig.service, freshauth.MethodSAML)
	recorder, cookie, document := rig.start(t, flow)
	require.Contains(t, document, `ForceAuthn="true"`)
	require.Empty(t, rig.sessions.rows)
	for _, set := range recorder.Result().Cookies() {
		require.Equal(t, samlFreshRequestCookie, set.Name)
	}
	// The cookie verifies as a fresh one only: the ordinary reader refuses it.
	ordinary := httptest.NewRequest(http.MethodPost, "/auth/saml/acs", nil)
	ordinary.AddCookie(cookie)
	_, ok := rig.handler.readRequestCookie(ordinary)
	require.False(t, ok)
	row, err := rig.service.Open(context.Background(), flow.ID, freshauth.MethodSAML, []string{freshauthtest.Session(1)})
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
		"a response of an old ask": {instant: &now, inResponseTo: "_old"},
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
			if testCase.wantReason == "" {
				// An answer of another request is refused and leaves the flow open: a
				// second visit of the route binds a later request.
				require.ErrorIs(t, err, freshauth.ErrNotCompleted)
				return
			}
			var refused *freshauth.RefusedError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, testCase.wantReason, refused.Reason)
		})
	}
}

/* ── The flow belongs to the browser session that began it ───────────── */

func TestAnOIDCFreshFlowIsServedOnlyToTheSessionThatBeganIt(t *testing.T) {
	now := time.Now()
	rig := newOIDCFreshRig(t)
	flow := beginFresh(t, rig.service, freshauth.MethodOIDC)

	// Another browser of the same person, and a browser with no session.
	for _, session := range []int{2, 0} {
		rig.session = session
		start := rig.start(t, flow, "")
		require.Equal(t, http.StatusForbidden, start.Code, "session %d", session)
		require.Empty(t, start.Result().Cookies(), "nothing of the flow reaches that browser")
		require.NotContains(t, start.Header().Get("Location"), "login")
	}

	// The right browser starts; another browser cannot finish what it started.
	rig.session = 1
	start := rig.start(t, flow, "")
	require.Equal(t, http.StatusFound, start.Code, start.Body.String())
	rig.session = 2
	other := rig.callback(t, start, &now, nil)
	require.Equal(t, http.StatusForbidden, other.Code)
	_, err := consumeFresh(rig.service, flow)
	require.ErrorIs(t, err, freshauth.ErrNotCompleted, "it changed nothing: the flow is still open")

	rig.session = 1
	done := rig.callback(t, rig.start(t, flow, ""), &now, nil)
	require.Equal(t, http.StatusFound, done.Code, done.Body.String())
	// Another session cannot consume; the right one can.
	_, err = rig.service.Consume(context.Background(), freshauth.ConsumeInput{
		ID: flow.ID, UserID: freshPerson, RequestID: "plan-1", SessionDigest: freshauthtest.Session(2)})
	require.ErrorIs(t, err, freshauth.ErrFlowUnknown)
	_, err = consumeFresh(rig.service, flow)
	require.NoError(t, err)
}

func TestASAMLFreshFlowIsServedOnlyToTheSessionThatBeganIt(t *testing.T) {
	now := time.Now()
	t.Run("another browser of the same person is refused when the sign-in starts", func(t *testing.T) {
		rig := newSAMLFreshRig(t)
		flow := beginFresh(t, rig.service, freshauth.MethodSAML)
		for _, session := range []int{2, 0} {
			rig.session = session
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, flow.URL, nil)
			if session > 0 {
				request.AddCookie(sessionCookie(session))
			}
			rig.handler.FreshLogin(recorder, request)
			require.Equal(t, http.StatusForbidden, recorder.Code, "session %d", session)
			require.Empty(t, recorder.Result().Cookies())
		}
	})
	t.Run("the answer is posted again from this origin, and another browser is refused there", func(t *testing.T) {
		rig := newSAMLFreshRig(t)
		flow := beginFresh(t, rig.service, freshauth.MethodSAML)
		_, cookie, _ := rig.start(t, flow)
		rig.answer(flow, &now, "")

		// The cross-site POST carries no session cookie: the hop, nothing consumed.
		first := rig.acs(t, []*http.Cookie{cookie}, false, samlFreshRelayState)
		require.Equal(t, http.StatusOK, first.Code)
		require.Contains(t, first.Body.String(), samlHopField)
		require.Empty(t, first.Result().Cookies())

		// The same-site re-post of another browser's session is refused and changes nothing.
		other := rig.acs(t, []*http.Cookie{cookie, sessionCookie(2)}, true, samlFreshRelayState)
		require.Equal(t, http.StatusForbidden, other.Code)
		_, err := consumeFresh(rig.service, flow)
		require.ErrorIs(t, err, freshauth.ErrNotCompleted, "the flow was not ended by another browser")

		// A browser that still sends no session cookie is refused too, and the hop does not loop.
		none := rig.acs(t, []*http.Cookie{cookie}, true, samlFreshRelayState)
		require.Equal(t, http.StatusForbidden, none.Code)
		require.NotContains(t, none.Body.String(), samlHopField)

		// The right browser completes it with its own session cookie.
		ok := rig.acs(t, []*http.Cookie{cookie, sessionCookie(1)}, true, samlFreshRelayState)
		require.Equal(t, http.StatusFound, ok.Code, ok.Body.String())
		noSessionCookie(t, ok)
		_, err = rig.service.Consume(context.Background(), freshauth.ConsumeInput{
			ID: flow.ID, UserID: freshPerson, RequestID: "plan-1", SessionDigest: freshauthtest.Session(2)})
		require.ErrorIs(t, err, freshauth.ErrFlowUnknown, "another session cannot consume")
		_, err = consumeFresh(rig.service, flow)
		require.NoError(t, err)
	})
}

/* ── A refusal of another person is not that person's failure ───────── */

func TestAFreshSignInOfAnotherPersonIsNotAFailureOfThatPerson(t *testing.T) {
	now := time.Now()
	other := objectids.UserIDFromTestNumber(8)
	t.Run("OpenID Connect", func(t *testing.T) {
		rig := newOIDCFreshRig(t)
		rig.user = other
		flow := beginFresh(t, rig.service, freshauth.MethodOIDC)
		recorder := rig.callback(t, rig.start(t, flow, ""), &now, nil)
		require.Equal(t, http.StatusFound, recorder.Code)
		require.NotEmpty(t, rig.signals.refusals)
		for _, refusal := range rig.signals.refusals {
			require.NotEqual(t, other, refusal.UserGUID, "the other person's own sign-in signal is not touched")
			require.NotEqual(t, freshPerson, refusal.UserGUID)
		}
	})
	t.Run("SAML", func(t *testing.T) {
		rig := newSAMLFreshRig(t)
		rig.user = other
		flow := beginFresh(t, rig.service, freshauth.MethodSAML)
		_, cookie, _ := rig.start(t, flow)
		rig.post(t, cookie, flow, &now, "")
		require.NotEmpty(t, rig.signals.refusals)
		for _, refusal := range rig.signals.refusals {
			require.NotEqual(t, other, refusal.UserGUID)
		}
	})
}

/* ── The SAML request cookie of a fresh sign-in is its own ─────────── */

func TestAFreshSAMLSignInAndAnOrdinaryOneDoNotDisturbEachOther(t *testing.T) {
	now := time.Now()
	startOrdinary := func(rig *samlFreshRig) *http.Cookie {
		recorder := httptest.NewRecorder()
		rig.handler.Login(recorder, httptest.NewRequest(http.MethodGet, "/auth/saml/login", nil))
		return samlRequestSetCookie(t, recorder)
	}
	for _, ordinaryFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("ordinary first: %v", ordinaryFirst), func(t *testing.T) {
			rig := newSAMLFreshRig(t)
			flow := beginFresh(t, rig.service, freshauth.MethodSAML)
			var ordinary, fresh *http.Cookie
			if ordinaryFirst {
				ordinary = startOrdinary(rig)
				_, fresh, _ = rig.start(t, flow)
			} else {
				_, fresh, _ = rig.start(t, flow)
				ordinary = startOrdinary(rig)
			}
			require.NotEqual(t, ordinary.Name, fresh.Name)

			// The fresh answer, with both cookies in the browser, completes the fresh flow
			// and clears only its own cookie.
			rig.answer(flow, &now, "")
			recorder := rig.acs(t, []*http.Cookie{ordinary, fresh, sessionCookie(1)}, true, samlFreshRelayState)
			require.Equal(t, http.StatusFound, recorder.Code, recorder.Body.String())
			noSessionCookie(t, recorder)
			for _, set := range recorder.Result().Cookies() {
				require.Equal(t, samlFreshRequestCookie, set.Name, "the ordinary request cookie is not touched")
			}
			_, err := consumeFresh(rig.service, flow)
			require.NoError(t, err)

			// An ordinary answer with both cookies in the browser is not taken for the fresh one:
			// it has no fresh RelayState, so the ordinary request cookie answers it.
			again := beginFresh(t, rig.service, freshauth.MethodSAML)
			_, fresh2, _ := rig.start(t, again)
			rig.handler.retrieveAssertion = func(*samlRuntime, string) (*saml2.AssertionInfo, error) {
				return nil, fmt.Errorf("not the answer of this test")
			}
			answer := rig.acs(t, []*http.Cookie{ordinary, fresh2, sessionCookie(1)}, true, "")
			require.Equal(t, http.StatusUnauthorized, answer.Code, "refused by the ordinary path")
			for _, set := range answer.Result().Cookies() {
				require.Equal(t, samlRequestCookie, set.Name, "the ordinary path clears its own cookie only")
			}
			_, err = consumeFresh(rig.service, again)
			require.ErrorIs(t, err, freshauth.ErrNotCompleted, "the fresh flow is untouched by it")
		})
	}
}

/* ── A reload of the sign-in route does not end the flow ───────────── */

func TestAReloadOfTheFreshSAMLRouteBindsTheLatestRequest(t *testing.T) {
	now := time.Now()
	rig := newSAMLFreshRig(t)
	flow := beginFresh(t, rig.service, freshauth.MethodSAML)
	_, firstCookie, _ := rig.start(t, flow)
	first := rig.requests[flow.ID]
	_, secondCookie, _ := rig.start(t, flow)
	second := rig.requests[flow.ID]
	require.NotEqual(t, first, second)

	// The answer to the first request is not taken, and does not end the flow.
	rig.requests[flow.ID] = first
	early := rig.post(t, firstCookie, flow, &now, "")
	require.Equal(t, http.StatusUnauthorized, early.Code)
	_, err := consumeFresh(rig.service, flow)
	require.ErrorIs(t, err, freshauth.ErrNotCompleted, "the flow is still open")

	// The answer to the latest request completes it.
	rig.requests[flow.ID] = second
	late := rig.post(t, secondCookie, flow, &now, "")
	require.Equal(t, http.StatusFound, late.Code, late.Body.String())
	_, err = consumeFresh(rig.service, flow)
	require.NoError(t, err)
}
