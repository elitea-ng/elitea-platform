package adminui

// The admin shell after shared migration 0117.
//
// THE DEFECT THIS EXISTS TO PREVENT. This file's own comment already records
// an empty admin sidebar, caused by reading one credential source and not the
// other. 0117 opens the identical hole from the other side: the
// `elitea_session` cookie now carries an OPAQUE identifier and no claims, so
// the HMAC reader finds nothing in it, `Access` stays unauthenticated, and every
// nav item disappears again. The operator sees their own avatar and nothing
// else, and ten implemented pages are reachable only by typing a URL.
//
// Both cookie shapes are therefore held here, and so is the refusal: a session
// the store does not accept must inject NO identity, never a partial one.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
)

// stubSessions answers one prepared result, so this file tests what the SHELL
// does with each answer. browsersession's own suite proves which state
// produces which answer.
type stubSessions struct {
	session browsersession.Session
	err     error
}

func (s stubSessions) Validate(context.Context, string) (browsersession.Session, error) {
	if s.err != nil {
		return browsersession.Session{}, s.err
	}
	return s.session, nil
}

func adminSession() browsersession.Session {
	now := time.Now().UTC()
	return browsersession.Session{
		ID: "identifier", UserID: objectids.UserIDFromTestNumber(42), Email: "member@example.com",
		Provider:  browsersession.ProviderOIDC,
		CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(time.Hour),
		IdleTimeout: time.Hour,
	}
}

func adminResolver(permissions ...string) auth.PermissionResolver {
	return resolverFunc(func(
		context.Context, auth.User, string, string,
	) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{Permissions: permissions}, nil
	})
}

func serverSessionCookie(t *testing.T) string {
	t.Helper()
	id, err := browsersession.NewID()
	if err != nil {
		t.Fatal(err)
	}
	return browsersession.CookieValue(id)
}

// TestServeSPA_ServerSideSessionFillsTheOperatorIn is the empty-sidebar guard.
func TestServeSPA_ServerSideSessionFillsTheOperatorIn(t *testing.T) {
	t.Parallel()

	injected := serveAdminIndex(t, Config{
		Resolver: adminResolver("models.applications.detail"),
		Sessions: stubSessions{session: adminSession()},
	}, serverSessionCookie(t))

	// `user_id` is `any` on the injected object, so it round-trips as a JSON
	// number.
	if injected.UserID != objectids.UserIDFromTestNumber(42).String() {
		t.Fatalf("user_id = %v, want 42 — an opaque cookie the shell cannot read "+
			"is the empty-sidebar defect", injected.UserID)
	}
	if injected.UserEmail != "member@example.com" || injected.UserName != "member@example.com" {
		t.Fatalf("email/name = %q/%q, want the session's address",
			injected.UserEmail, injected.UserName)
	}
	if injected.Access != accessGranted {
		t.Fatalf("access = %q, want the resolver's answer", injected.Access)
	}
}

// TestServeSPA_RefusedServerSideSessionInjectsNothing. A revoked, expired or
// unknown session is not a partial operator.
func TestServeSPA_RefusedServerSideSessionInjectsNothing(t *testing.T) {
	t.Parallel()

	for _, refusal := range []error{
		browsersession.ErrNotFound,
		browsersession.ErrRevoked,
		browsersession.ErrExpired,
		browsersession.ErrIdle,
		errors.New("connection refused"),
	} {
		injected := serveAdminIndex(t, Config{
			Resolver: adminResolver("models.applications.detail"),
			Sessions: stubSessions{err: refusal},
		}, serverSessionCookie(t))

		if injected.UserID != nil || injected.UserEmail != "" || injected.Access == accessGranted {
			t.Fatalf("a session refused with %v injected %+v, want nothing", refusal, injected)
		}
	}
}

// TestServeSPA_LegacyCookieStillFillsTheOperatorIn. An operator who reopened
// the legacy window (ELITEA_SESSION_REJECT_LEGACY_COOKIES=false) keeps the
// signed cookie readable here, and the PREFIX decides which reader runs.
func TestServeSPA_LegacyCookieStillFillsTheOperatorIn(t *testing.T) {
	t.Parallel()

	injected := serveAdminIndex(t, Config{
		Resolver: adminResolver("models.applications.detail"),
		// The store is configured AND would refuse everything. A legacy cookie
		// must never reach it.
		Sessions: stubSessions{err: browsersession.ErrNotFound},
	}, validCookie(t))

	if injected.UserID != objectids.UserIDFromTestNumber(42).String() || injected.UserEmail != "member@example.com" {
		t.Fatalf("injected %+v, want the legacy cookie's operator", injected)
	}
}

// TestServeSPA_TheLegacySwitchRefusesTheSignedCookie. The shell follows the
// same switch as apimw.Auth (issue 2962): with the window closed, the
// default, a signed cookie names no operator.
func TestServeSPA_TheLegacySwitchRefusesTheSignedCookie(t *testing.T) {
	t.Parallel()

	injected := serveAdminIndex(t, Config{
		Resolver:                   adminResolver("models.applications.detail"),
		Sessions:                   stubSessions{err: browsersession.ErrNotFound},
		RejectLegacySessionCookies: true,
	}, validCookie(t))

	if injected.UserID != nil || injected.UserEmail != "" || injected.Access == accessGranted {
		t.Fatalf("a refused legacy cookie injected %+v, want nothing", injected)
	}
}

// TestServeSPA_TheResolverSeesABrowserSession. Since ADR-0059 R1.2a the
// credential decides the administration set and a principal without a kind
// resolves none, so the shell must hand the resolver the browser session the
// cookie named. The resolver here answers the way legacyrbac does (empty for
// the zero kind); without the kind both cookie shapes get an empty sidebar.
func TestServeSPA_TheResolverSeesABrowserSession(t *testing.T) {
	t.Parallel()

	session := adminSession()
	session.Ref = 314
	for _, tc := range []struct {
		name    string
		cookie  string
		wantRef int64
	}{
		{"server-side session", serverSessionCookie(t), 314},
		{"legacy signed cookie", validCookie(t), 0},
	} {
		var seen auth.User
		resolver := resolverFunc(func(_ context.Context, principal auth.User, _, _ string) (auth.PermissionResolution, error) {
			seen = principal
			if principal.CredentialKind == auth.CredentialKindNone {
				return auth.PermissionResolution{Permissions: []string{}}, nil
			}
			return auth.PermissionResolution{Permissions: []string{"admin.auth.users"}}, nil
		})
		injected := serveAdminIndex(t, Config{Resolver: resolver, Sessions: stubSessions{session: session}}, tc.cookie)
		if seen.CredentialKind != auth.CredentialKindSession || seen.BrowserSessionRef != tc.wantRef {
			t.Fatalf("%s: the resolver got kind %q ref %d, want session ref %d",
				tc.name, seen.CredentialKind, seen.BrowserSessionRef, tc.wantRef)
		}
		if injected.Access != accessGranted {
			t.Fatalf("%s: access = %q, want the operator's", tc.name, injected.Access)
		}
	}
}

// Issue 2972: a legacy cookie signed under an earlier sso_session key names
// the operator while that key is in PreviousSecretKeys, and not otherwise.
func TestServeSPA_ALegacyCookieOfAPreviousKeyNamesTheOperatorInsideItsWindow(t *testing.T) {
	t.Parallel()
	cookie := validCookie(t) // signed with testSecret
	request := httptest.NewRequest(http.MethodGet, "/admin/app", nil)
	rotated := NewHandler(Config{SecretKey: "the-key-after-the-rotation", PreviousSecretKeys: []string{testSecret}})
	if userID, _, _, _ := rotated.sessionIdentity(request, cookie); userID != objectids.UserIDFromTestNumber(42) {
		t.Fatalf("user = %s, want the previous key's cookie to name 42", userID)
	}
	closed := NewHandler(Config{SecretKey: "the-key-after-the-rotation"})
	if userID, _, _, _ := closed.sessionIdentity(request, cookie); userID != objectids.UserIDFromTestNumber(0) {
		t.Fatalf("user = %s, want nothing after the window", userID)
	}
}
