package api

import (
	"errors"
	"net/http"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

var ErrInvalidProductionRuntimeRoutes = errors.New("invalid production runtime routes")

// ProductionRuntimeRoutes is an opaque route pair. Construction binds both
// runtime handlers to the active-principal check so production routing cannot
// mount either handler without it.
type ProductionRuntimeRoutes struct {
	validation      http.Handler
	executionEvents http.Handler
	// authenticate is the group's authentication, kept so a route added after
	// the build (the console assistant's events) is bound to the same one.
	authenticate func(http.Handler) http.Handler
	// assistantEvents is the event stream of a turn of the console assistant;
	// nil mounts none.
	assistantEvents http.Handler
}

// ConsoleAssistantEventsPath is where the events of a turn of the console
// assistant are read. It sits below the console, and the generic execution
// events route refuses the hidden project it runs in.
const ConsoleAssistantEventsPath = "/api/v2/console/assistant/turns/{projectID}/{executionID}/events"

// WithConsoleAssistantEvents adds the event stream of the console assistant's
// turns, behind the group's authentication and the runtime principal check. A
// nil handler adds nothing.
func (routes *ProductionRuntimeRoutes) WithConsoleAssistantEvents(events http.Handler) *ProductionRuntimeRoutes {
	if routes != nil && events != nil {
		routes.assistantEvents = routes.authenticate(requireRuntimePrincipal(events))
	}
	return routes
}

// group is the /api/v2 group's own apimw.AuthConfig. These two routes read
// every credential the group reads: the session cookie fields AND the token
// validator.
//
// THE TOKEN VALIDATOR USED TO BE DROPPED HERE ON PURPOSE, to keep these two
// routes "narrower than the group". That narrowing had no caller it protected
// and one it broke (#289, regression finding F2): a personal access token
// starts a turn on the agent-start route (group credentials) and is then
// refused 401 `token_rejected` on the events stream of the SAME execution,
// because a nil Validator rejects every bearer. An SDK or a server-side
// client could admit a run and never read its result. Widening to the token
// does not widen what a caller may SEE: the events handler authorizes each
// request against the execution's project and capability, exactly as it does
// for a session.
//
// It is a whole AuthConfig rather than the loose fields it used to be —
// `sessionSecret string` — because a browser cookie must be read the SAME WAY
// on every route that a browser reaches, and the only way to keep that true is
// to take the value the group already composed instead of building a second
// one here. The second one is what shipped: when the browser session became a
// server-side row (migrations/shared/0117), the group's AuthConfig gained
// SessionStore and this literal did not, so an `elitea_session` cookie holding
// an opaque `s1.` identifier reached the LEGACY HMAC reader on this path
// alone. It answered 401, and the events stream — the one surface an
// EventSource can authenticate on nothing but a cookie — became unreadable for
// every browser while every other route worked. The index journey saw a run
// admitted with 200 and then no terminal event at all.
//
// An edge-only deployment still passes the zero AuthConfig and behaves exactly
// as before: no cookie of any shape and no bearer token is read.
//
// The browser is admitted here at all because the chat surface reads the
// execution-events stream with an EventSource, which can send a cookie and
// nothing else — no bearer (#93). Composing these routes for an edge-projected
// identity alone made that stream unreadable by the product's own UI while
// every server-side hop worked, which is the shape #248's audit kept finding.
//
// There is no edge-projected identity any more (#1359): the worker's own
// bearer token authenticates it here, and a browser authenticates with either
// session cookie — `elitea_session`, or the Form plane's cookie, which
// group.FormSessions reads.
//
// Accepting a session here does not widen what a caller may SEE. The routes
// still require a runtime principal, and auth.RuntimePrincipalFromContext
// already admits AuthenticationSourceSession alongside token/API-key
// — a session-authenticated user was always a valid runtime principal, it just
// had no way to prove it here. The events handler then authorizes per request
// against the execution's project and capability
// (runtimecomposition.postgresPublicAuthorizer.AuthorizeExecutionEvents), so
// membership and permission checks are unchanged.
func NewProductionRuntimeRoutes(
	validation http.Handler,
	executionEvents http.Handler,
	principalValidator apimw.PrincipalValidator,
	group apimw.AuthConfig,
) (*ProductionRuntimeRoutes, error) {
	if validation == nil || executionEvents == nil || principalValidator == nil {
		return nil, ErrInvalidProductionRuntimeRoutes
	}

	authenticate := apimw.Auth(apimw.AuthConfig{
		PrincipalValidator: principalValidator,
		// The Form session cookie, from the group like the others below.
		FormSessions: group.FormSessions,
		// The bearer and API-key validator (#289). A nil one admits no token,
		// which is how a PAT came to start a run it could not follow.
		Validator: group.Validator,
		// The three cookie fields, copied together. apimw.Auth reads exactly
		// these when it finds an `elitea_session` cookie; a copy that took
		// fewer of them is the defect described above.
		SessionSecret:              group.SessionSecret,
		SessionSecretPrevious:      group.SessionSecretPrevious,
		SessionStore:               group.SessionStore,
		RejectLegacySessionCookies: group.RejectLegacySessionCookies,
	})
	return &ProductionRuntimeRoutes{
		validation:      authenticate(requireRuntimePrincipal(validation)),
		executionEvents: authenticate(requireRuntimePrincipal(executionEvents)),
		authenticate:    authenticate,
	}, nil
}

func requireRuntimePrincipal(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if _, ok := auth.RuntimePrincipalFromContext(request.Context()); !ok {
			apierr.WriteStatus(writer, http.StatusUnauthorized, "runtime authentication required")
			return
		}
		next.ServeHTTP(writer, request)
	})
}
