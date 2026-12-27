package auth

// The same-site hop of a limited SAML sign-in (issue 3178, saml_hop.go): the
// ACS posts a bound, cookie-less assertion back from this origin, so that
// the second POST presents the session and the step-up renews it in place.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	saml2 "github.com/russellhaering/gosaml2"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
)

// hopRig drives Login and the ACS of a limited SAML sign-in started from a
// live SAML session of person 7.
type hopRig struct {
	handler  *SAMLHandler
	manager  *browsersession.Manager
	store    *steppingSessions
	session  *http.Cookie
	bound    browsersession.Session
	verified int
	instant  time.Time
	// person is the account the assertion provisions.
	person string
}

func newHopRig(t *testing.T) *hopRig {
	t.Helper()
	manager, store := newSteppingSessions(t)
	value, err := manager.Create(t.Context(), browsersession.NewSession{
		UserID: objectids.UserIDFromTestNumber(7), Email: "person@example.test", Provider: browsersession.ProviderSAML,
		AuthenticatedAt: time.Now().Add(-time.Hour), AuthenticationProven: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	bound, err := manager.Validate(t.Context(), value)
	if err != nil {
		t.Fatal(err)
	}
	rig := &hopRig{
		manager: manager, store: store, bound: bound, person: "00000000-0000-0000-0000-000000000007",
		session: &http.Cookie{Name: browsersession.CookieName, Value: value},
		instant: time.Now().Add(-time.Minute).UTC().Truncate(time.Second),
	}
	rig.handler = samlCookieHandler(t, true).WithSessionManager(manager)
	rig.handler.provision = func(context.Context, *samlRuntime, string, string, string) (string, error) {
		return rig.person, nil
	}
	return rig
}

// login starts the sign-in with query, from the bound session when fromSession,
// and answers the request cookie.
func (rig *hopRig) login(t *testing.T, query string, fromSession bool) *http.Cookie {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/auth/saml/login?"+query, nil)
	if fromSession {
		request.AddCookie(rig.session)
	}
	recorder := httptest.NewRecorder()
	rig.handler.Login(recorder, request)
	cookie := samlRequestSetCookie(t, recorder)
	requestID := samlCookieHead(t, rig.handler, cookie).requestID
	rig.handler.retrieveAssertion = func(*samlRuntime, string) (*saml2.AssertionInfo, error) {
		rig.verified++
		assertion := validAssertion()
		data := assertion.Assertions[0].Subject.SubjectConfirmation.SubjectConfirmationData
		data.InResponseTo = requestID
		data.Recipient = "https://elitea.example.com/auth/saml/acs"
		instant := rig.instant
		assertion.AuthnInstant = &instant
		return assertion, nil
	}
	return cookie
}

// post sends one ACS POST with form and cookies.
func (rig *hopRig) post(t *testing.T, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/auth/saml/acs", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, cookie := range cookies {
		if cookie != nil {
			request.AddCookie(cookie)
		}
	}
	recorder := httptest.NewRecorder()
	rig.handler.ACS(recorder, request)
	return recorder
}

// identityProviderForm is the cross-site POST of the identity provider.
func identityProviderForm() url.Values {
	return url.Values{"SAMLResponse": {`stand-in"><script>alert(1)</script>`}, "RelayState": {"relay&state"}}
}

// hoppedForm is the form the hop page posts.
func hoppedForm() url.Values {
	form := identityProviderForm()
	form.Set(samlHopField, "1")
	return form
}

func requestCookieCleared(recorder *httptest.ResponseRecorder) bool {
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == samlRequestCookie && cookie.MaxAge < 0 {
			return true
		}
	}
	return false
}

// The cross-site POST of a bound limited sign-in answers the hop page and
// verifies nothing; the hopped POST presents the session and renews it in
// place; a replay is refused.
func TestASAMLReauthenticationWithoutTheSessionCookieRenewsTheBoundSession(t *testing.T) {
	rig := newHopRig(t)
	requestCookie := rig.login(t, "max_age=900&target_to=%2Fconsole", true)

	hop := rig.post(t, identityProviderForm(), requestCookie)
	if hop.Code != http.StatusOK || !strings.HasPrefix(hop.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("the cross-site POST: %d %q, want the hop page", hop.Code, hop.Header().Get("Content-Type"))
	}
	if rig.verified != 0 || len(rig.store.rows) != 1 || requestCookieCleared(hop) {
		t.Fatalf("the hop verified %d assertions, holds %d sessions, cleared the request cookie %v; want none of them",
			rig.verified, len(rig.store.rows), requestCookieCleared(hop))
	}
	for _, cookie := range hop.Result().Cookies() {
		if cookie.Name == browsersession.CookieName {
			t.Fatalf("the hop set a session cookie: %+v", cookie)
		}
	}
	body := hop.Body.String()
	for _, want := range []string{
		`name="SAMLResponse" value="stand-in&#34;&gt;&lt;script&gt;alert(1)&lt;/script&gt;"`,
		`name="RelayState" value="relay&amp;state"`,
		`name="` + samlHopField + `"`,
		`<script>` + samlHopScript + `</script>`,
		`<noscript>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the hop page lacks %s:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<script>alert(1)") {
		t.Fatalf("the hop page reflects the posted value unescaped:\n%s", body)
	}
	digest := sha256.Sum256([]byte(samlHopScript))
	policy := hop.Header().Get("Content-Security-Policy")
	for _, want := range []string{
		"default-src 'none'", "script-src 'sha256-" + base64.StdEncoding.EncodeToString(digest[:]) + "'",
		"form-action 'self'", "frame-ancestors 'none'", "report-uri /api/v2/telemetry/csp",
	} {
		if !strings.Contains(policy, want) {
			t.Errorf("the hop policy %q lacks %q", policy, want)
		}
	}
	if hop.Header().Get("Cache-Control") != "no-store" || hop.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("the hop page may be cached or sends a referrer: %v", hop.Header())
	}

	// The hopped POST is same-site: the browser sends the session cookie,
	// and the step-up renews THAT session in place.
	stepped := rig.post(t, hoppedForm(), requestCookie, rig.session)
	if stepped.Code != http.StatusFound || stepped.Header().Get("Location") != "/console" {
		t.Fatalf("the hopped POST: %d %q %s", stepped.Code, stepped.Header().Get("Location"), stepped.Body)
	}
	renewed := rig.store.only(t)
	issued := sessionCookieOf(t, stepped)
	if renewed.Ref != rig.bound.Ref || issued.Value == rig.session.Value ||
		browsersession.CookieValue(renewed.ID) != issued.Value || !renewed.ExpiresAt.Equal(rig.bound.ExpiresAt) ||
		!renewed.AuthenticatedAt.Equal(rig.instant) {
		t.Fatalf("renewed %+v under %q; want ref %d, a new cookie, the expiry %s and the time %s",
			renewed, issued.Value, rig.bound.Ref, rig.bound.ExpiresAt, rig.instant)
	}
	if rig.verified != 1 || !requestCookieCleared(stepped) {
		t.Fatalf("verified %d times, request cookie cleared %v; want once, cleared", rig.verified, requestCookieCleared(stepped))
	}

	// The assertion is consumed once: the browser holds no request cookie
	// any more, and a replay is refused before any verification.
	replay := rig.post(t, hoppedForm(), &http.Cookie{Name: browsersession.CookieName, Value: issued.Value})
	if replay.Code != http.StatusBadRequest || rig.verified != 1 {
		t.Fatalf("a replay: %d, verified %d times; want 400 and no verification", replay.Code, rig.verified)
	}
}

// A POST that carries the hop marker never hops again: a browser that still
// sends no session cookie completes as an ordinary sign-in, in a new session.
func TestTheHopPostNeverHopsAgain(t *testing.T) {
	rig := newHopRig(t)
	requestCookie := rig.login(t, "max_age=900&target_to=%2Fconsole", true)
	recorder := rig.post(t, hoppedForm(), requestCookie)
	if recorder.Code != http.StatusFound || rig.verified != 1 || len(rig.store.rows) != 2 {
		t.Fatalf("a second hop: %d, verified %d, %d sessions; want a redirect and a new session",
			recorder.Code, rig.verified, len(rig.store.rows))
	}
	if _, err := rig.manager.Validate(t.Context(), rig.session.Value); err != nil {
		t.Fatalf("the bound session was touched: %v", err)
	}
}

// A sign-in that binds no session never hops: an ordinary sign-in, and a
// limited one started without a session.
func TestAnUnboundSAMLSignInDoesNotHop(t *testing.T) {
	for name, start := range map[string]struct {
		query       string
		fromSession bool
	}{
		"an ordinary sign-in from a session":    {"target_to=%2Fapp", true},
		"a limited sign-in without a session":   {"max_age=900&target_to=%2Fconsole", false},
		"an ordinary sign-in without a session": {"target_to=%2Fapp", false},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newHopRig(t)
			requestCookie := rig.login(t, start.query, start.fromSession)
			recorder := rig.post(t, identityProviderForm(), requestCookie)
			if recorder.Code != http.StatusFound || rig.verified != 1 || len(rig.store.rows) != 2 ||
				!requestCookieCleared(recorder) {
				t.Fatalf("%d, verified %d, %d sessions; want a redirect, one verification and a new session",
					recorder.Code, rig.verified, len(rig.store.rows))
			}
		})
	}
}

// After the hop, every case but the bound session of the same person with a
// newer authentication writes a new session and leaves the bound one alone.
func TestAHoppedSAMLSignInRenewsOnlyTheBoundSession(t *testing.T) {
	for name, c := range map[string]struct {
		setup   func(t *testing.T, rig *hopRig) *http.Cookie
		instant func(rig *hopRig) time.Time
	}{
		"another session presented": {
			setup: func(t *testing.T, rig *hopRig) *http.Cookie {
				value, err := rig.manager.Create(t.Context(), browsersession.NewSession{
					UserID: objectids.UserIDFromTestNumber(7), Email: "person@example.test", Provider: browsersession.ProviderSAML,
					AuthenticatedAt: time.Now().Add(-time.Hour), AuthenticationProven: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				return &http.Cookie{Name: browsersession.CookieName, Value: value}
			},
		},
		"another person signed in": {
			setup: func(_ *testing.T, rig *hopRig) *http.Cookie {
				rig.person = "00000000-0000-0000-0000-000000000008"
				return rig.session
			},
		},
		"no newer AuthnInstant": {
			setup:   func(_ *testing.T, rig *hopRig) *http.Cookie { return rig.session },
			instant: func(rig *hopRig) time.Time { return rig.bound.AuthenticatedAt },
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newHopRig(t)
			requestCookie := rig.login(t, "max_age=7200&target_to=%2Fconsole", true)
			presented := c.setup(t, rig)
			if c.instant != nil {
				rig.instant = c.instant(rig)
			}
			before := len(rig.store.rows)
			if hop := rig.post(t, identityProviderForm(), requestCookie); hop.Code != http.StatusOK {
				t.Fatalf("the cross-site POST: %d, want the hop page", hop.Code)
			}
			recorder := rig.post(t, hoppedForm(), requestCookie, presented)
			if recorder.Code != http.StatusFound || len(rig.store.rows) != before+1 {
				t.Fatalf("%d, %d sessions (were %d); want a redirect and one new session: %s",
					recorder.Code, len(rig.store.rows), before, recorder.Body)
			}
			if _, err := rig.manager.Validate(t.Context(), rig.session.Value); err != nil {
				t.Fatalf("the bound session was touched: %v", err)
			}
		})
	}
}
