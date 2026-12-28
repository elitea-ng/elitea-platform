package adminaccess_test

// "End now" of a sealed session, through apimw.Auth and the routes as the
// production router mounts them under /api/v2/console: the sealed cookie is read
// on the end route and on no other elevation route, a stale ordinary cookie of
// the same browser does not decide the request, and the answer signs the
// session out.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	console "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
)

// chainSessions is the session store of the browser: a live sealed session,
// and an ordinary session that is long idle.
type chainSessions struct {
	sealed       browsersession.Session
	sealedReads  int
	ordinaryRead int
}

func (c *chainSessions) Validate(context.Context, string) (browsersession.Session, error) {
	c.ordinaryRead++
	return browsersession.Session{}, browsersession.ErrIdle
}

func (c *chainSessions) ValidateSealed(context.Context, string) (browsersession.Session, error) {
	c.sealedReads++
	return c.sealed, nil
}

type acceptPrincipals struct{}

func (acceptPrincipals) ValidatePrincipal(_ context.Context, principal auth.User) (auth.User, error) {
	return principal, nil
}

const (
	chainSealedCookie   = "s1.sealed-session-identifier-0123456789abcdefghij"
	chainOrdinaryCookie = "s1.ordinary-session-identifier-0123456789abcdefgh"
)

func TestASealedSessionEndsItsElevationThroughTheAuthenticationChain(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	ref := sessionRefOf(requester)
	sessions := &chainSessions{sealed: browsersession.Session{
		ID: "sealed", UserID: requester, Provider: browsersession.ProviderSealed, Ref: ref,
	}}
	store := &fakeStarts{record: sealedElevation(id)}
	d := requestDirectory()
	central := func(permissions ...string) func(http.Handler) http.Handler {
		return apimw.RequireCentralPermissions(d, auth.PermissionModeAdministration, permissions...)
	}
	root := chi.NewRouter()
	root.Route("/api/v2/console", func(r chi.Router) {
		r.Use(apimw.Auth(apimw.AuthConfig{PrincipalValidator: acceptPrincipals{}, SessionStore: sessions}))
		console.NewElevationsHandler(&fakeElevations{}, breakGlassSettings, d).
			WithClock(func() time.Time { return requestClock }).
			WithStarts(store, func() bool { return true }).
			Register(r, console.ElevationGates{
				Request: central(registry.AccessBreakglassRequest),
				Approve: central(registry.AccessBreakglassApprove),
				History: central(registry.AccessRolesView),
				End:     central(registry.AccessBreakglassRequest, registry.AccessBreakglassApprove),
			})
	})
	send := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v2/console"+path, nil)
		req.AddCookie(&http.Cookie{Name: browsersession.SealedCookieName, Value: chainSealedCookie})
		req.AddCookie(&http.Cookie{Name: browsersession.CookieName, Value: chainOrdinaryCookie})
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, req)
		return rec
	}

	// The routes a sealed session never calls: the cookie is not read, and the
	// stale ordinary cookie of the browser decides (401).
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, startPath(id)},
		{http.MethodGet, "/access/elevations/mine"},
		{http.MethodGet, "/access/elevations/pending"},
		{http.MethodGet, "/access/elevations"},
		{http.MethodPost, "/access/elevations/" + id.String() + "/approve"},
	} {
		if rec := send(route.method, route.path); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: %d %s, want 401", route.method, route.path, rec.Code, rec.Body)
		}
	}
	if sessions.sealedReads != 0 || len(store.starts)+len(store.ends) != 0 {
		t.Fatalf("a route other than the end read the sealed session (%d) or reached the ledger", sessions.sealedReads)
	}

	// The end: the sealed session decides, whatever the ordinary cookie says.
	readsBefore := sessions.ordinaryRead
	rec := send(http.MethodPost, endPath(id))
	if rec.Code != http.StatusOK {
		t.Fatalf("the end: %d %s", rec.Code, rec.Body)
	}
	if len(store.ends) != 1 || store.ends[0].SealedSessionRef != ref || store.ends[0].ID != id {
		t.Fatalf("the ledger was asked %+v", store.ends)
	}
	if sessions.ordinaryRead != readsBefore {
		t.Errorf("the ordinary cookie was read %d times beside a live sealed session", sessions.ordinaryRead-readsBefore)
	}
	cleared := false
	for _, cookie := range rec.Result().Cookies() {
		cleared = cleared || (cookie.Name == browsersession.SealedCookieName && cookie.MaxAge < 0)
	}
	if !cleared {
		t.Errorf("the sealed cookie was not cleared: %v", rec.Result().Cookies())
	}
}
