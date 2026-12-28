package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
)

// consoleTestSessionSecret is the RouterConfig.SessionSecret of the routers
// asConsoleSession wraps. The session itself is server-side (consoleTestSessions).
const consoleTestSessionSecret = "console-test-session-secret"

// consoleTestSessions is the RouterConfig.SessionStore of every router
// asConsoleSession wraps: it reads back the server-side session cookie
// asConsoleSession sends.
var consoleTestSessions apimw.BrowserSessionValidator = consoleSessionStore{}

// consoleSessionStore answers the session asConsoleSession encoded in its
// cookie: an OIDC session whose sign-in is a minute old and proven, so a
// critical action (ADR-0059 R4.1) is decided by permissions and elevation,
// exactly as for an administrator who has just signed in.
type consoleSessionStore struct{}

// consoleTestSessionRef is the browser_sessions reference of every console
// session: high enough that no row a test writes shares it.
const consoleTestSessionRef = 900_000_001

func (consoleSessionStore) Validate(_ context.Context, cookieValue string) (browsersession.Session, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(cookieValue, browsersession.CookieValuePrefix))
	if err != nil {
		return browsersession.Session{}, browsersession.ErrMalformedCookie
	}
	var claims struct {
		UID   string `json:"uid"`
		Email string `json:"email"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		return browsersession.Session{}, browsersession.ErrMalformedCookie
	}
	uid, ok := objectids.Param[objectids.UserID](claims.UID)
	if !ok {
		return browsersession.Session{}, browsersession.ErrMalformedCookie
	}
	now := time.Now()
	return browsersession.Session{
		// An OIDC row always has a reference; no elevation names this one.
		ID: "console-test", Ref: consoleTestSessionRef, UserID: uid, Email: claims.Email, Provider: "oidc",
		CreatedAt: now.Add(-time.Minute), AuthenticatedAt: now.Add(-time.Minute), AuthenticationProven: true,
		LastSeenAt: now, ExpiresAt: now.Add(time.Hour),
	}, nil
}

// asConsoleSession serves router as a browser session of user: it drops the
// request's Authorization header and sends a server-side `elitea_session`
// cookie instead, which the router's SessionStore (consoleTestSessions) reads
// as a freshly signed-in OIDC session.
//
// Since ADR-0059 R1.2a the credential decides the administration set: a
// principal a token validator returns over the Bearer path has no browser
// kind and resolves no administration permission, whatever its AuthType
// says. A test that drives an administration route as an administrator's
// console therefore has to arrive as one. Since R4.1 a critical action also
// needs a proven, recent sign-in, which the pre-0117 signed cookie never has.
func asConsoleSession(router http.Handler, user auth.User) http.Handler {
	payload, err := json.Marshal(map[string]any{"uid": user.UserID, "email": user.Email})
	if err != nil {
		panic(err)
	}
	cookie := &http.Cookie{
		Name:  "elitea_session",
		Value: browsersession.CookieValuePrefix + base64.RawURLEncoding.EncodeToString(payload),
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("Authorization")
		r.AddCookie(cookie)
		router.ServeHTTP(w, r)
	})
}
