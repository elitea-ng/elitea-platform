package adminui

// The console shell reads the sealed break-glass session (ADR-0059 R2.7b):
// the sealed sign-in lands here, and a console that ignored the cookie would
// send the person to the identity provider that is down.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
)

type stubSealedSessions struct {
	stubSessions
	sealed    browsersession.Session
	sealedErr error
}

func (s stubSealedSessions) ValidateSealed(context.Context, string) (browsersession.Session, error) {
	return s.sealed, s.sealedErr
}

func serveWithCookies(t *testing.T, cfg Config, cookies ...*http.Cookie) adminUIConfig {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"),
		[]byte("<html><body><!-- admin_ui_config --></body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.StaticDir, cfg.SecretKey, cfg.BasePath = dir, testSecret, "/admin/app"
	req := httptest.NewRequest(http.MethodGet, "/admin/app/", nil)
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	NewHandler(cfg).ServeSPA(rec, req)
	match := injectedConfig.FindStringSubmatch(rec.Body.String())
	if rec.Code != http.StatusOK || match == nil {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
	}
	var injected adminUIConfig
	if err := json.Unmarshal([]byte(match[1]), &injected); err != nil {
		t.Fatal(err)
	}
	return injected
}

func sealedSession() browsersession.Session {
	now := time.Now().UTC()
	return browsersession.Session{
		ID: "sealed", Ref: 7, UserID: objectids.UserIDFromTestNumber(9), Email: "holder@example.com",
		Provider: browsersession.ProviderSealed, CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(time.Hour),
	}
}

func TestServeSPA_SealedSessionResolvesItsElevationOnly(t *testing.T) {
	t.Parallel()
	var seen auth.User
	resolver := resolverFunc(func(_ context.Context, user auth.User, mode, _ string) (auth.PermissionResolution, error) {
		if user.CredentialKind == auth.CredentialKindSealed {
			seen = user
			return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(9), Permissions: []string{"admin.auth.users"}}, nil
		}
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(42), Permissions: []string{"admin.everything"}}, nil
	})
	sessions := stubSealedSessions{stubSessions: stubSessions{session: adminSession()}, sealed: sealedSession()}
	injected := serveWithCookies(t, Config{Resolver: resolver, Sessions: sessions},
		&http.Cookie{Name: browsersession.SealedCookieName, Value: serverSessionCookie(t)},
		&http.Cookie{Name: "elitea_session", Value: serverSessionCookie(t)})
	if injected.Access != accessGranted || injected.UserID != objectids.UserIDFromTestNumber(9).String() {
		t.Fatalf("injected %+v, want the sealed session's elevation only", injected)
	}
	if seen.BrowserSessionRef != 7 || seen.BrowserSessionProvider != browsersession.ProviderSealed {
		t.Fatalf("resolved principal %+v, want the sealed session", seen)
	}
}

func TestServeSPA_SealedCookieThatIsNotLiveFallsThrough(t *testing.T) {
	t.Parallel()
	for name, err := range map[string]error{
		"revoked": browsersession.ErrRevoked, "expired": browsersession.ErrExpired, "unknown": browsersession.ErrNotFound,
	} {
		sessions := stubSealedSessions{stubSessions: stubSessions{session: adminSession()}, sealedErr: err}
		injected := serveWithCookies(t, Config{Resolver: adminResolver("admin.auth.users"), Sessions: sessions},
			&http.Cookie{Name: browsersession.SealedCookieName, Value: serverSessionCookie(t)},
			&http.Cookie{Name: "elitea_session", Value: serverSessionCookie(t)})
		if injected.Access != accessGranted || injected.UserID != objectids.UserIDFromTestNumber(42).String() {
			t.Fatalf("%s: injected %+v, want the ordinary session to decide", name, injected)
		}
	}
	sessions := stubSealedSessions{sealedErr: errors.New("pool timeout")}
	injected := serveWithCookies(t, Config{Resolver: adminResolver("admin.auth.users"), Sessions: sessions},
		&http.Cookie{Name: browsersession.SealedCookieName, Value: serverSessionCookie(t)})
	if injected.Access != accessUnavailable || injected.Access == accessGranted {
		t.Fatalf("store fault: injected %+v, want unavailable and nothing granted", injected)
	}
}
