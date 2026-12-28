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
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
)

// browserJar is the cookie store of one browser. A later Set-Cookie of a name
// replaces the earlier value, a cleared cookie is gone, and cookies are sent
// oldest first, as browsers do.
type browserJar struct {
	names  []string
	values map[string]string
}

func newJar() *browserJar { return &browserJar{values: map[string]string{}} }

func (j *browserJar) set(name, value string) {
	if _, held := j.values[name]; !held {
		j.names = append(j.names, name)
	}
	j.values[name] = value
}

func (j *browserJar) remove(name string) {
	if _, held := j.values[name]; !held {
		return
	}
	delete(j.values, name)
	for i, n := range j.names {
		if n == name {
			j.names = append(j.names[:i:i], j.names[i+1:]...)
			break
		}
	}
}

func (j *browserJar) size() int { return len(j.names) }

func (j *browserJar) absorb(recorder *httptest.ResponseRecorder) {
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.MaxAge < 0 {
			j.remove(cookie.Name)
			continue
		}
		j.set(cookie.Name, cookie.Value)
	}
}

func (j *browserJar) attach(request *http.Request) {
	for _, name := range j.names {
		request.AddCookie(&http.Cookie{Name: name, Value: j.values[name]})
	}
}

type startedSignIn struct {
	state string
	nonce string
}

func startSignIn(t *testing.T, handler *OIDCHandler, jar *browserJar, target string) startedSignIn {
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

func finishSignIn(t *testing.T, provider *fakeIdentityProvider, handler *OIDCHandler, jar *browserJar, attempt startedSignIn) *httptest.ResponseRecorder {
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
	jar := newJar()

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
	jar := newJar()
	first := startSignIn(t, handler, jar, "/first")
	other := startSignIn(t, browserHandlerFor(provider, t), newJar(), "/other")

	// A state started in ANOTHER browser finds no cookie here.
	if recorder := finishSignIn(t, provider, handler, jar, other); !refusedForMissingCookie(recorder) {
		t.Fatalf("a foreign attempt was accepted: %d %s", recorder.Code, recorder.Body.String())
	}
	// A state with the first attempt's cookie name but another attempt's
	// signed value is refused.
	forged := newJar()
	for _, name := range jar.names {
		if strings.HasPrefix(name, oidcStateCookie+"_") {
			forged.set(name, signBrowserValue(handler.secretKey, "nonce-x|/"))
		} else {
			forged.set(name, jar.values[name])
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
	jar := newJar()
	first := startSignIn(t, handler, jar, "/first")
	startSignIn(t, handler, jar, "/second")
	if jar.size() != 6 {
		t.Fatalf("browser holds %d attempt cookies, want 3 per attempt: %v", jar.size(), jar.values)
	}
	finishSignIn(t, provider, handler, jar, first)
	if jar.size() != 3 {
		t.Fatalf("after one callback the browser holds %d cookies, want the other attempt's 3", jar.size())
	}
	for _, base := range []string{oidcStateCookie, oidcNonceCookie, oidcPKCECookie} {
		if _, held := jar.values[oidcAttemptCookie(base, first.state)]; held {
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

// A burst of starts cannot grow the Cookie header without bound: the browser
// keeps the newest attempts only, three cookies each.
func TestABurstOfSignInStartsKeepsABoundedNumberOfAttempts(t *testing.T) {
	provider := newFakeIdentityProvider(t)
	handler := provider.handler(t, nil)
	jar := newJar()
	var started []startedSignIn
	for i := 0; i < 30; i++ {
		started = append(started, startSignIn(t, handler, jar, "/"))
	}
	if got, want := jar.size(), 3*oidcMaxOpenAttempts; got != want {
		t.Fatalf("browser holds %d cookies after 30 starts, want %d", got, want)
	}
	// The newest attempts survive, the oldest are gone.
	for _, base := range []string{oidcStateCookie, oidcNonceCookie, oidcPKCECookie} {
		if _, held := jar.values[oidcAttemptCookie(base, started[29].state)]; !held {
			t.Fatalf("the newest attempt lost its %s cookie", base)
		}
		if _, held := jar.values[oidcAttemptCookie(base, started[0].state)]; held {
			t.Fatalf("the oldest attempt kept its %s cookie", base)
		}
	}
}

// A REPEATED CALLBACK of a sign-in that already completed.

type repeatFixture struct {
	handler *OIDCHandler
	jar     *browserJar
	attempt startedSignIn
}

// completedSignIn runs a whole sign-in through the real handlers with a live
// session manager, and returns the browser as it is afterwards.
func completedSignIn(t *testing.T, target string) repeatFixture {
	t.Helper()
	provider := newFakeIdentityProvider(t)
	handler := provider.handler(t, nil)
	manager, _ := newTestSessions(t)
	handler.WithSessionManager(manager)
	handler.provision = provisionAnswer(nil)
	handler.provision = func(context.Context, string, string) (string, error) {
		return objectids.UserIDFromTestNumber(7).String(), nil
	}
	jar := newJar()
	attempt := startSignIn(t, handler, jar, target)
	first := finishSignIn(t, provider, handler, jar, attempt)
	if first.Code != http.StatusFound || first.Header().Get("Location") != target {
		t.Fatalf("the sign-in did not complete: %d %q %s", first.Code, first.Header().Get("Location"), first.Body.String())
	}
	return repeatFixture{handler: handler, jar: jar, attempt: attempt}
}

// mark writes a completion mark as the server would, for tests that need one
// the real flow does not produce.
func (f repeatFixture) mark(state, sessionCookie string, at time.Time, key string) {
	value := strconv.FormatInt(at.Unix(), 10) + "|" + sessionDigest(sessionCookie) + "|" + state
	f.jar.set(oidcAttemptCookie(oidcDoneCookie, state), signBrowserValue(key, value))
}

func (f repeatFixture) session() string { return f.jar.values[browsersession.CookieName] }

func (f repeatFixture) repeat(t *testing.T, state string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?code=again&state="+url.QueryEscape(state), nil)
	f.jar.attach(request)
	recorder := httptest.NewRecorder()
	f.handler.Callback(recorder, request)
	return recorder
}

func TestARepeatedCallbackOfACompletedSignInGoesToItsVerifiedTarget(t *testing.T) {
	f := completedSignIn(t, "/projects/7")
	recorder := f.repeat(t, f.attempt.state)
	if recorder.Code != http.StatusFound || recorder.Header().Get("Location") != "/projects/7" {
		t.Fatalf("repeat = %d %q, want 302 to /projects/7", recorder.Code, recorder.Header().Get("Location"))
	}
}

// A state this browser never completed gets the refusal page, with a live
// session, whatever target the state names.
func TestARepeatedCallbackWithAForgedOrForeignStateIsRefused(t *testing.T) {
	f := completedSignIn(t, "/projects/7")
	for name, state := range map[string]string{
		"a forged state naming another path":  "nonce-x|/admin",
		"a forged state naming another site":  "nonce-x|https://evil.example/",
		"a state that was never started here": "someone-else|/",
	} {
		t.Run(name, func(t *testing.T) {
			recorder := f.repeat(t, state)
			if recorder.Code != http.StatusBadRequest || recorder.Header().Get("Location") != "" ||
				!refusedForMissingCookie(recorder) {
				t.Fatalf("repeat = %d %q: %s", recorder.Code, recorder.Header().Get("Location"), recorder.Body.String())
			}
		})
	}
	// Another attempt's mark does not answer this state either.
	f.mark("nonce-y|/admin", f.session(), time.Now(), oidcDoneKey(f.handler.secretKey))
	f.jar.set(oidcAttemptCookie(oidcDoneCookie, "nonce-x|/admin"), f.jar.values[oidcAttemptCookie(oidcDoneCookie, "nonce-y|/admin")])
	if recorder := f.repeat(t, "nonce-x|/admin"); recorder.Header().Get("Location") != "" {
		t.Fatalf("a mark signed over another state was followed: %q", recorder.Header().Get("Location"))
	}
	// A mark signed with another key is not this server's.
	f.mark("nonce-z|/admin", f.session(), time.Now(), oidcDoneKey("another-secret"))
	if recorder := f.repeat(t, "nonce-z|/admin"); recorder.Header().Get("Location") != "" {
		t.Fatalf("a mark signed with another key was followed: %q", recorder.Header().Get("Location"))
	}
	// A well-formed mark signed with the secret itself, the key of the state
	// cookie, is not a mark: the two purposes use separate keys.
	f.mark("nonce-w|/admin", f.session(), time.Now(), f.handler.secretKey)
	if recorder := f.repeat(t, "nonce-w|/admin"); recorder.Header().Get("Location") != "" {
		t.Fatalf("a state cookie was accepted as a mark: %q", recorder.Header().Get("Location"))
	}
}

// The mark's age is signed: an old mark is refused whatever the cookie's own
// lifetime says, and so is one dated in the future.
func TestARepeatedCallbackWithAnOldOrFutureMarkIsRefused(t *testing.T) {
	f := completedSignIn(t, "/projects/7")
	key := oidcDoneKey(f.handler.secretKey)
	f.mark(f.attempt.state, f.session(), time.Now().Add(-oidcDoneLifetime-time.Minute), key)
	if recorder := f.repeat(t, f.attempt.state); recorder.Header().Get("Location") != "" {
		t.Fatalf("an expired mark was followed: %q", recorder.Header().Get("Location"))
	}
	f.mark(f.attempt.state, f.session(), time.Now().Add(time.Hour), key)
	if recorder := f.repeat(t, f.attempt.state); recorder.Header().Get("Location") != "" {
		t.Fatalf("a future mark was followed: %q", recorder.Header().Get("Location"))
	}
	f.mark(f.attempt.state, f.session(), time.Now(), key)
	if recorder := f.repeat(t, f.attempt.state); recorder.Header().Get("Location") != "/projects/7" {
		t.Fatalf("a fresh mark was refused: %d", recorder.Code)
	}
}

// Another person's live session in the same browser is not the session this
// sign-in issued: the repeat is refused, so it never reads as the first
// person's successful sign-in.
func TestARepeatedCallbackWithAnotherPersonsSessionIsRefused(t *testing.T) {
	f := completedSignIn(t, "/projects/7")
	other, err := f.handler.sessions.Create(context.Background(), browsersession.NewSession{
		UserID: objectids.UserIDFromTestNumber(8), Email: "other@example.test", Provider: browsersession.ProviderOIDC,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.jar.set(browsersession.CookieName, other)
	if recorder := f.repeat(t, f.attempt.state); !refusedForMissingCookie(recorder) {
		t.Fatalf("repeat under another session = %d %q", recorder.Code, recorder.Header().Get("Location"))
	}
}

// A burst of starts also bounds the completion marks.
func TestABurstOfCompletionMarksIsBounded(t *testing.T) {
	f := completedSignIn(t, "/projects/7")
	for i := 0; i < 10; i++ {
		f.mark("nonce-"+strconv.Itoa(i)+"|/", f.session(), time.Now(), oidcDoneKey(f.handler.secretKey))
	}
	startSignIn(t, f.handler, f.jar, "/")
	marks := 0
	for _, name := range f.jar.names {
		if strings.HasPrefix(name, oidcDoneCookie+"_") {
			marks++
		}
	}
	if marks > oidcMaxOpenAttempts {
		t.Fatalf("the browser keeps %d completion marks, want at most %d", marks, oidcMaxOpenAttempts)
	}
}

// Without a live session even the completed attempt is refused.
func TestARepeatedCallbackWithoutALiveSessionIsRefused(t *testing.T) {
	f := completedSignIn(t, "/projects/7")
	f.jar.remove(browsersession.CookieName)
	if recorder := f.repeat(t, f.attempt.state); !refusedForMissingCookie(recorder) {
		t.Fatalf("repeat without a session = %d %q", recorder.Code, recorder.Header().Get("Location"))
	}
}

// A target that is not a same-origin path is never followed, even when the
// mark is validly signed by this server.
func TestARepeatedCallbackNeverFollowsATargetThatIsNotASameOriginPath(t *testing.T) {
	f := completedSignIn(t, "/projects/7")
	// "/" is the fallback the signed state is narrowed to; "" is a refusal
	// (the browser's cookie syntax drops a backslash, so that mark cannot verify).
	for target, want := range map[string]string{
		"https://evil.example/": "/", "//evil.example/": "/", "/\\evil.example": "",
		"javascript:alert(1)": "/", "evil": "/",
	} {
		t.Run(target, func(t *testing.T) {
			state := "nonce-q|" + target
			f.mark(state, f.session(), time.Now(), oidcDoneKey(f.handler.secretKey))
			recorder := f.repeat(t, state)
			if location := recorder.Header().Get("Location"); location != want {
				t.Fatalf("Location = %q, want %q", location, want)
			}
		})
	}
}

// A callback that fails sets no completion mark and leaves none of its own
// cookies behind, even when it ends before the code exchange.
func TestAFailedCallbackSetsNoMarkAndClearsItsCookies(t *testing.T) {
	provider := newFakeIdentityProvider(t)
	handler := provider.handler(t, nil)
	handler.provision = provisionAnswer(errReservedAccount)
	jar := newJar()
	attempt := startSignIn(t, handler, jar, "/")
	if recorder := finishSignIn(t, provider, handler, jar, attempt); recorder.Code != http.StatusForbidden {
		t.Fatalf("callback = %d", recorder.Code)
	}
	other := startSignIn(t, handler, jar, "/")
	cancelled := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?error=access_denied&state="+url.QueryEscape(other.state), nil)
	jar.attach(cancelled)
	recorder := httptest.NewRecorder()
	handler.Callback(recorder, cancelled)
	jar.absorb(recorder)
	if jar.size() != 0 {
		t.Fatalf("failed callbacks left cookies behind: %v", jar.names)
	}
}

// A long target is not carried: it would outgrow a cookie.
func TestALongSignInTargetFallsBackToTheRoot(t *testing.T) {
	provider := newFakeIdentityProvider(t)
	handler := provider.handler(t, nil)
	long := "/" + strings.Repeat("a", oidcMaxTargetBytes)
	jar := newJar()
	attempt := startSignIn(t, handler, jar, long)
	login, ok := handler.consumeState(jar.values[oidcAttemptCookie(oidcStateCookie, attempt.state)], attempt.state)
	if !ok || login.targetTo != "/" {
		t.Fatalf("target = %q (ok %v), want the fallback /", login.targetTo, ok)
	}
}

// A mark signed under a previous secret still verifies; an unknown one does not.
func TestARepeatedCallbackAcceptsAMarkOfAPreviousSecretOnly(t *testing.T) {
	f := completedSignIn(t, "/projects/7")
	f.handler.WithPreviousSecrets("older-secret")
	f.mark(f.attempt.state, f.session(), time.Now(), oidcDoneKey("older-secret"))
	if got := f.repeat(t, f.attempt.state).Header().Get("Location"); got != "/projects/7" {
		t.Fatalf("a mark of a previous secret was refused: %q", got)
	}
	f.mark(f.attempt.state, f.session(), time.Now(), oidcDoneKey("unknown-secret"))
	if got := f.repeat(t, f.attempt.state).Header().Get("Location"); got != "" {
		t.Fatalf("a mark of an unknown secret was followed: %q", got)
	}
}

// The mark carries the same protections as the other attempt cookies.
func TestTheCompletionMarkKeepsItsProtections(t *testing.T) {
	provider := newFakeIdentityProvider(t)
	handler := provider.handler(t, nil)
	handler.secureCookies = true
	recorder := httptest.NewRecorder()
	handler.markAttemptDone(recorder, "nonce|/", "session-cookie", time.Now())
	cookies := recorder.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("set %d cookies, want 1", len(cookies))
	}
	c := cookies[0]
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.MaxAge != 120 {
		t.Fatalf("the mark lost a protection: %+v", c)
	}
	none := httptest.NewRecorder()
	handler.markAttemptDone(none, "nonce|/", "", time.Now())
	if len(none.Result().Cookies()) != 0 {
		t.Fatal("a mark was written for a sign-in that issued no session")
	}
}
