package auth

// SEVERAL SIGN-INS STARTED IN ONE BROWSER (#4393).
//
// The state, nonce and PKCE cookies of an attempt had fixed names, so a second
// sign-in started in the same browser (a popup and the page, two tabs, a
// retry) overwrote the first one's cookies, and the first callback to finish
// cleared the cookies the other still needed. The callback that came second
// answered "Sign-in could not continue". These tests drive the real Login and
// Callback handlers through two starts and both callbacks.

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// browserJar is the cookie store of one browser: a later Set-Cookie of the same
// name replaces an earlier one, and a cleared cookie is gone.
type browserJar map[string]string

func (j browserJar) absorb(recorder *httptest.ResponseRecorder) {
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.MaxAge < 0 {
			delete(j, cookie.Name)
			continue
		}
		j[cookie.Name] = cookie.Value
	}
}

func (j browserJar) attach(request *http.Request) {
	for name, value := range j {
		request.AddCookie(&http.Cookie{Name: name, Value: value})
	}
}

type startedSignIn struct {
	state string
	nonce string
}

func startSignIn(t *testing.T, handler *OIDCHandler, jar browserJar, target string) startedSignIn {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/auth/oidc/login?target_to="+url.QueryEscape(target), nil)
	jar.attach(request)
	recorder := httptest.NewRecorder()
	handler.Login(recorder, request)
	if recorder.Code != http.StatusFound {
		t.Fatalf("login = %d: %s", recorder.Code, recorder.Body.String())
	}
	jar.absorb(recorder)
	authorize, err := url.Parse(recorder.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return startedSignIn{state: authorize.Query().Get("state"), nonce: authorize.Query().Get("nonce")}
}

func finishSignIn(t *testing.T, provider *fakeIdentityProvider, handler *OIDCHandler, jar browserJar, attempt startedSignIn) *httptest.ResponseRecorder {
	t.Helper()
	code := "code-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	provider.mu.Lock()
	provider.codes[code] = fakeAuthorization{subject: "subject-1", email: "person@example.test", nonce: attempt.nonce}
	provider.mu.Unlock()
	request := httptest.NewRequest(http.MethodGet,
		"/auth/oidc/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(attempt.state), nil)
	jar.attach(request)
	recorder := httptest.NewRecorder()
	handler.Callback(recorder, request)
	jar.absorb(recorder)
	return recorder
}

func refusedForMissingCookie(recorder *httptest.ResponseRecorder) bool {
	return recorder.Code == http.StatusBadRequest && strings.Contains(recorder.Body.String(), "Sign-in could not continue")
}

// Two sign-ins start, then the FIRST one's callback arrives. It was refused
// before; it now finds its own cookies, and the second sign-in is untouched.
func TestTwoSignInsStartedInOneBrowserDoNotShareCookies(t *testing.T) {
	provider := newFakeIdentityProvider(t)
	handler := provider.handler(t, nil)
	handler.provision = provisionAnswer(errReservedAccount)
	jar := browserJar{}

	first := startSignIn(t, handler, jar, "/first")
	second := startSignIn(t, handler, jar, "/second")
	if first.state == second.state {
		t.Fatal("two sign-ins share a state")
	}

	// The first one's callback is read against ITS cookies. The handler has
	// no pool here, so it stops at account provisioning; what matters is that
	// it got past the state, PKCE and nonce checks.
	recorder := finishSignIn(t, provider, handler, jar, first)
	if refusedForMissingCookie(recorder) || strings.Contains(recorder.Body.String(), "invalid state cookie") ||
		strings.Contains(recorder.Body.String(), "PKCE") {
		t.Fatalf("the first sign-in lost its cookies to the second: %d %s", recorder.Code, recorder.Body.String())
	}
	// Finishing the first cleared only the first one's cookies.
	again := finishSignIn(t, provider, handler, jar, second)
	if refusedForMissingCookie(again) || strings.Contains(again.Body.String(), "invalid state cookie") ||
		strings.Contains(again.Body.String(), "PKCE") {
		t.Fatalf("finishing the first sign-in cleared the second's cookies: %d %s", again.Code, again.Body.String())
	}
}

// The protection stays: a callback whose state names an attempt this browser
// never started, or whose state is another attempt's, is still refused.
func TestACallbackIsStillBoundToTheAttemptThatStartedIt(t *testing.T) {
	provider := newFakeIdentityProvider(t)
	handler := provider.handler(t, nil)
	jar := browserJar{}
	first := startSignIn(t, handler, jar, "/first")
	other := startSignIn(t, browserHandlerFor(provider, t), browserJar{}, "/other")

	// A state started in ANOTHER browser finds no cookie here.
	if recorder := finishSignIn(t, provider, handler, jar, other); !refusedForMissingCookie(recorder) {
		t.Fatalf("a foreign attempt was accepted: %d %s", recorder.Code, recorder.Body.String())
	}
	// A state with the first attempt's cookie name but another attempt's
	// signed value is refused.
	forged := browserJar{}
	for name, value := range jar {
		if strings.HasPrefix(name, oidcStateCookie+"_") {
			forged[name] = signBrowserValue(handler.secretKey, "nonce-x|/")
		} else {
			forged[name] = value
		}
	}
	if recorder := finishSignIn(t, provider, handler, forged, first); recorder.Code != http.StatusBadRequest ||
		!strings.Contains(recorder.Body.String(), "invalid state cookie") {
		t.Fatalf("a mismatched state cookie was accepted: %d %s", recorder.Code, recorder.Body.String())
	}
}

func browserHandlerFor(provider *fakeIdentityProvider, t *testing.T) *OIDCHandler {
	return provider.handler(t, nil)
}

// Each attempt keeps its own three cookies, and the callback clears only them.
func TestACallbackClearsOnlyItsOwnAttemptCookies(t *testing.T) {
	provider := newFakeIdentityProvider(t)
	handler := provider.handler(t, nil)
	handler.provision = provisionAnswer(errReservedAccount)
	jar := browserJar{}
	first := startSignIn(t, handler, jar, "/first")
	startSignIn(t, handler, jar, "/second")
	if len(jar) != 6 {
		t.Fatalf("browser holds %d attempt cookies, want 3 per attempt: %v", len(jar), jar)
	}
	finishSignIn(t, provider, handler, jar, first)
	if len(jar) != 3 {
		t.Fatalf("after one callback the browser holds %d cookies, want the other attempt's 3", len(jar))
	}
	for _, base := range []string{oidcStateCookie, oidcNonceCookie, oidcPKCECookie} {
		if _, gone := jar[oidcAttemptCookie(base, first.state)]; gone {
			t.Fatalf("the first attempt's %s cookie was not cleared", base)
		}
	}
}

// Every attempt cookie keeps the flags that protect it.
func TestAttemptCookiesKeepTheirProtections(t *testing.T) {
	provider := newFakeIdentityProvider(t)
	handler := provider.handler(t, nil)
	handler.secureCookies = true
	request := httptest.NewRequest(http.MethodGet, "/auth/oidc/login", nil)
	recorder := httptest.NewRecorder()
	handler.Login(recorder, request)
	cookies := recorder.Result().Cookies()
	if len(cookies) != 3 {
		t.Fatalf("login set %d cookies, want 3", len(cookies))
	}
	for _, cookie := range cookies {
		if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/" || cookie.MaxAge != 300 {
			t.Errorf("cookie %s lost a protection: %+v", cookie.Name, cookie)
		}
	}
}
