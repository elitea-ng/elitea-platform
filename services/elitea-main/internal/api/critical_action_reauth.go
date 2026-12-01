package api

// Recent authentication for critical actions, enforced (ADR-0059 decision 6;
// story R4.1, issue 2547). The rule is adminaccess.RecentAuthenticationRequired;
// the check is apimw.RecentAuthentication of R1.10a with the deployment's own
// limit (ELITEA_SESSION_REAUTHENTICATION_MAX_AGE). This file finds the entry a
// request reaches, the way the token rule and the elevation restrictions do,
// and applies the check before the route's own gate: one place, from the
// action table, not per handler.
//
// It acts on a browser session only (session, form, sealed). A personal
// access token is the token rule's (R1.2b refuses it on critical actions
// already); a native session, a run token and the system token reach no
// critical action, and their route gate answers them. For a browser session
// on a critical entry whose sign-in is older than the limit, or not proven,
// it answers 401 `reauthentication_required` with the limit and the sign-in
// that renews the session (apimw.RecentAuthentication.Refuse): the console
// sends the person through that sign-in and back to the action.
//
// Entries the request alone cannot tell apart: when any of them is critical
// the request asks (the closed failure; see adminaccess/recent_authentication.go).

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type criticalActionReauth struct {
	routes chi.Routes
	// check is the zero value in production: the deployment's limit.
	check apimw.RecentAuthentication
}

// mark records the finished router; nothing writes it afterwards.
func (g *criticalActionReauth) mark(r chi.Routes) { g.routes = r }

func (g *criticalActionReauth) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := auth.UserFromContext(r.Context())
		if !ok || g.routes == nil || !principal.Credential().IsBrowserSession() {
			next.ServeHTTP(w, r)
			return
		}
		candidates, rctx := apimw.AdminActionCandidates(g.routes, r)
		if len(candidates) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		candidates, r = apimw.SelectAdminActions(candidates, r, rctx)
		if !adminaccess.AnyRecentAuthenticationRequired(candidates, principal.Credential().IsSealed()) {
			next.ServeHTTP(w, r)
			return
		}
		if _, recent := g.check.Check(r); !recent {
			g.check.Refuse(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
