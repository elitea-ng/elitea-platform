package auth

// A limited sign-in renews the session that started it in place (ADR-0059
// decision 5, "Path 1" step 4; issue 2597). The store's rules are the DB
// tests of internal/auth/browsersession; these hold the planes to them: the
// login binds the session, and the callback renews only that session when it
// presents it again, and writes a new one otherwise.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
)

// steppingSessions is memorySessions with references and the step-up write.
type steppingSessions struct {
	*memorySessions
	next int64
}

func (s *steppingSessions) Insert(ctx context.Context, session browsersession.Session) error {
	s.next++
	session.Ref = s.next
	return s.memorySessions.Insert(ctx, session)
}

func (s *steppingSessions) StepUp(_ context.Context, step browsersession.StepUp) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.rows[step.OldID]
	if !ok || row.Ref != step.Ref || row.RevokedAt != nil {
		return false, nil
	}
	delete(s.rows, step.OldID)
	row.ID, row.AuthenticatedAt, row.AuthenticationProven = step.NewID, step.AuthenticatedAt, true
	s.rows[step.NewID] = row
	return true, nil
}

func newSteppingSessions(t *testing.T) (*browsersession.Manager, *steppingSessions) {
	t.Helper()
	store := &steppingSessions{memorySessions: newMemorySessions()}
	manager, err := browsersession.NewManager(store, browsersession.Policy{
		IdleTimeout: time.Hour, AbsoluteLifetime: 24 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	return manager, store
}

func signedInCookie(t *testing.T, manager *browsersession.Manager, userID int64) (*http.Cookie, browsersession.Session) {
	t.Helper()
	value, err := manager.Create(t.Context(), browsersession.NewSession{
		UserID: userID, Email: "person@example.test", Provider: browsersession.ProviderOIDC,
		AuthenticatedAt: time.Now().Add(-time.Hour), AuthenticationProven: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	session, err := manager.Validate(t.Context(), value)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: browsersession.CookieName, Value: value}, session
}

func TestALimitedOIDCSignInBindsTheSessionThatStartedIt(t *testing.T) {
	provider := newFakeIdentityProvider(t)
	manager, _ := newSteppingSessions(t)
	handler := provider.handler(t, nil).WithSessionManager(manager)
	cookie, session := signedInCookie(t, manager, 7)

	state := func(query string, cookies ...*http.Cookie) oidcLoginState {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/auth/oidc/login?"+query, nil)
		for _, c := range cookies {
			request.AddCookie(c)
		}
		recorder := httptest.NewRecorder()
		handler.Login(recorder, request)
		authorizeURL, err := url.Parse(recorder.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range recorder.Result().Cookies() {
			if c.Name == oidcStateCookie {
				login, ok := handler.consumeState(c.Value, authorizeURL.Query().Get("state"))
				if !ok {
					t.Fatal("the state does not verify")
				}
				return login
			}
		}
		t.Fatal("no state cookie")
		return oidcLoginState{}
	}
	if login := state("max_age=900&target_to=%2Fadmin", cookie); login.sessionRef != session.Ref ||
		!login.limited || login.limit != 15*time.Minute || login.targetTo != "/admin" {
		t.Fatalf("a limited sign-in from a session: %+v, want ref %d and the 15m limit", login, session.Ref)
	}
	if login := state("max_age=900&target_to=%2Fadmin"); login.sessionRef != 0 {
		t.Fatalf("a limited sign-in with no session bound ref %d", login.sessionRef)
	}
	if login := state("target_to=%2Fadmin", cookie); login.sessionRef != 0 || login.limited {
		t.Fatalf("an ordinary sign-in bound %+v", login)
	}
	revoked := &http.Cookie{Name: browsersession.CookieName, Value: cookie.Value}
	if err := manager.Revoke(t.Context(), cookie.Value); err != nil {
		t.Fatal(err)
	}
	if login := state("max_age=900&target_to=%2Fadmin", revoked); login.sessionRef != 0 {
		t.Fatalf("a revoked session was bound: ref %d", login.sessionRef)
	}
}

func TestTheCallbackRenewsOnlyTheBoundSession(t *testing.T) {
	fresh := func(userID int64) browsersession.NewSession {
		return browsersession.NewSession{UserID: userID, Email: "person@example.test",
			Provider: browsersession.ProviderOIDC, AuthenticatedAt: time.Now().Add(-time.Second), AuthenticationProven: true}
	}
	complete := func(t *testing.T, manager *browsersession.Manager, ref int64, request browsersession.NewSession, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback", nil)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		issued, _ := issueOrStepUpBrowserSession(w, manager, "unused-secret", true, ref, request, r)
		if !issued {
			t.Fatalf("the sign-in was refused: %s", w.Body)
		}
		return w
	}

	t.Run("the bound session, presented again, is renewed in place", func(t *testing.T) {
		manager, store := newSteppingSessions(t)
		cookie, session := signedInCookie(t, manager, 7)
		w := complete(t, manager, session.Ref, fresh(7), cookie)
		renewed := store.only(t)
		issued := sessionCookieOf(t, w)
		if renewed.Ref != session.Ref || issued.Value == cookie.Value ||
			browsersession.CookieValue(renewed.ID) != issued.Value || !renewed.AuthenticationProven {
			t.Fatalf("renewed %+v with cookie %q, want ref %d under a new cookie", renewed, issued.Value, session.Ref)
		}
		if issued.MaxAge <= 0 || time.Duration(issued.MaxAge)*time.Second > time.Until(session.ExpiresAt)+time.Second {
			t.Fatalf("cookie MaxAge %d outlives the session's expiry %s", issued.MaxAge, session.ExpiresAt)
		}
	})
	for name, c := range map[string]struct {
		ref     func(browsersession.Session) int64
		request browsersession.NewSession
		cookie  bool
	}{
		"no session presented":         {func(s browsersession.Session) int64 { return s.Ref }, fresh(7), false},
		"another session bound":        {func(s browsersession.Session) int64 { return s.Ref + 9 }, fresh(7), true},
		"another person signed in":     {func(s browsersession.Session) int64 { return s.Ref }, fresh(8), true},
		"an ordinary sign-in (no ref)": {func(browsersession.Session) int64 { return 0 }, fresh(7), true},
	} {
		t.Run(name+" writes a new session", func(t *testing.T) {
			manager, store := newSteppingSessions(t)
			cookie, session := signedInCookie(t, manager, 7)
			presented := cookie
			if !c.cookie {
				presented = nil
			}
			complete(t, manager, c.ref(session), c.request, presented)
			if len(store.rows) != 2 {
				t.Fatalf("the store holds %d sessions, want the old one and a new one", len(store.rows))
			}
			if _, err := manager.Validate(t.Context(), cookie.Value); err != nil {
				t.Fatalf("the old session was touched: %v", err)
			}
		})
	}
}

func TestALimitedSAMLSignInBindsTheSessionThatStartedIt(t *testing.T) {
	manager, _ := newSteppingSessions(t)
	handler := samlCookieHandler(t, true)
	handler.sessions = manager
	cookie, session := signedInCookie(t, manager, 7)
	request := httptest.NewRequest(http.MethodGet, "/auth/saml/login?max_age=900&target_to=%2Fadmin", nil)
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	handler.Login(recorder, request)
	login := samlCookieHead(t, handler, samlRequestSetCookie(t, recorder))
	if login.sessionRef != session.Ref || !login.limited || login.limit != 15*time.Minute || login.requestID == "" {
		t.Fatalf("the signed cookie = %+v, want ref %d with the limit", login, session.Ref)
	}
}

// The callback hands the step-up the provider's statement as stated, not its
// clock-skew reading: an old auth_time admitted by the skew alone is read
// forward, and the statement is what proves (or does not prove) a new
// authentication.
func TestTheStepUpIsGivenTheStatedAuthenticationTime(t *testing.T) {
	now := time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)
	stated := now.Add(-5*time.Minute - 10*time.Second)
	raw := float64(stated.Unix())
	login := oidcLoginState{limited: true, limit: 5 * time.Minute}
	read, recent := checkAuthTime(&raw, login, now)
	if !recent {
		t.Fatal("the skew did not admit the auth_time")
	}
	if !read.After(stated) {
		t.Fatalf("the reading %s is not after the statement %s; the test proves nothing", read, stated)
	}
	if got := statedAuthTime(&raw); !got.Equal(stated) {
		t.Fatalf("statedAuthTime = %s, want %s", got, stated)
	}
	if got := statedAuthTime(nil); !got.IsZero() {
		t.Fatalf("no auth_time gave %s", got)
	}
	instant := stated
	if got := statedAuthnInstant(&instant, true); !got.Equal(stated) {
		t.Fatalf("statedAuthnInstant = %s, want %s", got, stated)
	}
	if got := statedAuthnInstant(&instant, false); !got.IsZero() {
		t.Fatalf("an unproven AuthnInstant gave %s", got)
	}
}

// A step-up retires the session's old cookie value, and the Entra custody is
// bound to that value's digest: a later logout presents the new value and
// could never revoke what the old one holds. The callback releases it.
func TestAStepUpReleasesTheDelegationsOfTheRetiredCookie(t *testing.T) {
	manager, _ := newSteppingSessions(t)
	cookie, session := signedInCookie(t, manager, 7)
	r := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback", nil)
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	issued, replaced := issueOrStepUpBrowserSession(w, manager, "unused-secret", true, session.Ref,
		browsersession.NewSession{UserID: 7, Email: "person@example.test", Provider: browsersession.ProviderOIDC,
			AuthenticatedAt: time.Now().Add(-time.Second), AuthenticationProven: true}, r)
	if !issued || replaced != cookie.Value {
		t.Fatalf("issued %v, replaced %q; want the retired value %q", issued, replaced, cookie.Value)
	}

	custody := &recordingCustody{}
	h := &OIDCHandler{entraCustody: custody}
	h.releaseReplacedSession(t.Context(), replaced)
	if len(custody.revoked) != 1 || browsersession.CookieValue(custody.revoked[0]) != cookie.Value {
		t.Fatalf("revoked %v, want the retired session's id", custody.revoked)
	}

	// A sign-in that wrote a new session retires nothing.
	fresh := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback", nil)
	issued, replaced = issueOrStepUpBrowserSession(httptest.NewRecorder(), manager, "unused-secret", true, 0,
		browsersession.NewSession{UserID: 7, Email: "person@example.test", Provider: browsersession.ProviderOIDC}, fresh)
	if !issued || replaced != "" {
		t.Fatalf("an ordinary sign-in: issued %v, replaced %q", issued, replaced)
	}
	h.releaseReplacedSession(t.Context(), replaced)
	if len(custody.revoked) != 1 {
		t.Fatalf("an ordinary sign-in revoked %v", custody.revoked)
	}
}

// TODAY'S SAML LIMIT, pinned (issue 2597): the identity provider returns a
// SAML sign-in with a cross-site POST, and the browser does not send the
// SameSite=Lax session cookie with it. The ACS then cannot present the bound
// session, so the limited sign-in writes a NEW session with a new reference,
// and the elevation start in it is refused as another session
// (elevation_other_session). When a follow-up lets the ACS present the bound
// session, this test changes with it.
func TestASAMLReauthenticationWithoutTheSessionCookieWritesANewSession(t *testing.T) {
	manager, store := newSteppingSessions(t)
	value, err := manager.Create(t.Context(), browsersession.NewSession{
		UserID: 7, Email: "person@example.test", Provider: browsersession.ProviderSAML,
		AuthenticatedAt: time.Now().Add(-time.Hour), AuthenticationProven: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	bound, err := manager.Validate(t.Context(), value)
	if err != nil {
		t.Fatal(err)
	}
	// The cross-site POST of the ACS: no session cookie.
	r := httptest.NewRequest(http.MethodPost, "/auth/saml/acs", nil)
	w := httptest.NewRecorder()
	issued, replaced := issueOrStepUpBrowserSession(w, manager, "unused-secret", true, bound.Ref,
		browsersession.NewSession{UserID: 7, Email: "person@example.test", Provider: browsersession.ProviderSAML,
			AuthenticatedAt: time.Now().Add(-time.Second), AuthenticationProven: true}, r)
	if !issued || replaced != "" {
		t.Fatalf("issued %v, replaced %q; want a new session and nothing retired", issued, replaced)
	}
	fresh, err := manager.Validate(t.Context(), sessionCookieOf(t, w).Value)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Ref == bound.Ref || len(store.rows) != 2 {
		t.Fatalf("the SAML sign-in renewed the bound session (ref %d, %d rows); the limit changed, update the docs",
			fresh.Ref, len(store.rows))
	}
}
