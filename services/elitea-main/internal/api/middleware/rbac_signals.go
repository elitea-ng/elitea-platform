package middleware

// Authorization denials become security signals (ADR-0058 E2.6a, #2365).
//
// Each real refusal of the permission gate (the caller does not hold any of
// the required permissions, the resolver refuses the principal, a native
// device session at an administration gate) hands one access.authz_denied to
// the sink the request's context carries (internal/accesssignal). The
// configuration faults (no resolver, no project id) and the 500 for an
// unclassified resolver error refuse nobody in particular and send nothing.
//
// The signal never changes the answer: the hand-off is non-blocking, and the
// status, body and headers are written exactly as before. It names the
// matched route template, the mode, the reason and the permissions the gate
// REQUIRES (registry names, never the caller's own set), and it lands in the
// platform partition for a project-less gate (the central administration
// gate) and in the project's partition for a project route.

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel/trace"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The reasons an access.authz_denied names (label reason:<value>).
const (
	// AuthzReasonNotHeld: the caller holds none of the required permissions.
	AuthzReasonNotHeld = "permission_not_held"
	// AuthzReasonPrincipalDenied: the resolver refused the principal
	// (auth.ErrPermissionDenied).
	AuthzReasonPrincipalDenied = "principal_denied"
	// AuthzReasonNativeSession: a native device session at an
	// administration-mode route gate (ADR-0059 decision 7).
	AuthzReasonNativeSession = "native_session"
	// AuthzReasonInHandler: an in-handler check refused (SignalAuthzDenied).
	AuthzReasonInHandler = "in_handler"
)

// maxSignalPermissions bounds the permission names one signal carries; the
// ledger keeps at most 16 labels and the mode and reason take two.
const maxSignalPermissions = 14

// SignalAuthzDenied raises one access.authz_denied for an in-handler refusal
// of permission in mode (the ADR-0059 in-handler administration-mode checks
// call it beside their 403). The partition is the route's {projectID} when
// it has one, else the platform. It never blocks and changes no answer; a
// request with no signal sink sends nothing.
func SignalAuthzDenied(r *http.Request, mode, permission string) {
	if r == nil {
		return
	}
	var userID int64
	if user, ok := auth.UserFromContext(r.Context()); ok {
		userID, _ = user.OwningUserID()
	}
	emitAuthzDenied(r, mode, routeProjectID(r), userID, []string{permission}, AuthzReasonInHandler)
}

// emitAuthzDenied hands one refusal of the gate to the request's sink.
// projectID is the gate's project ("" or not a positive id: the platform).
func emitAuthzDenied(r *http.Request, mode, projectID string, userID int64, required []string, reason string) {
	sink := accesssignal.SinkFrom(r.Context())
	if sink == nil {
		return
	}
	refusal := accesssignal.Refusal{
		Kind:        accesssignal.KindAuthzDenied,
		ProjectID:   partitionOf(projectID),
		UserID:      max(userID, 0),
		Route:       signalRoute(r),
		Mode:        mode,
		Permissions: boundedPermissions(required),
		Code:        reason,
	}
	if span := trace.SpanContextFromContext(r.Context()); span.HasTraceID() {
		refusal.TraceID = span.TraceID().String()
	}
	accesssignal.Emit(r.Context(), refusal)
}

// callerUserID is the caller's own user id, from the principal (the
// resolver's id is preferred where the gate has one).
func callerUserID(user auth.User) int64 {
	id, _ := user.OwningUserID()
	return id
}

// partitionOf is the project partition of a gate's project id: 0 (the
// platform partition) unless it is a positive decimal id.
func partitionOf(projectID string) int64 {
	id, err := strconv.ParseInt(projectID, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != projectID {
		return 0
	}
	return id
}

// signalRoute is the route template of the request, or "" when the router
// matches none (an unmatched request is never a template; ingest would
// drop it). A gate attached with Use on a mounted sub-router runs before
// chi has matched the endpoint, so the pattern so far ends in "/*": the
// template is then found from the root router, without changing the
// request's routing context.
func signalRoute(r *http.Request) string {
	rc := chi.RouteContext(r.Context())
	if rc == nil {
		return ""
	}
	pattern := rc.RoutePattern()
	if (pattern == "" || strings.HasSuffix(pattern, "*")) && rc.Routes != nil {
		path := r.URL.RawPath
		if path == "" {
			path = r.URL.Path
		}
		if found := rc.Routes.Find(chi.NewRouteContext(), r.Method, path); found != "" {
			pattern = found
		}
	}
	return pattern
}

// boundedPermissions copies at most maxSignalPermissions names, in order,
// skipping empty and repeated names. The required set is code, not caller
// input; ingest still checks each label's grammar.
func boundedPermissions(required []string) []string {
	out := make([]string, 0, min(len(required), maxSignalPermissions))
	seen := make(map[string]struct{}, len(required))
	for _, name := range required {
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		if len(out) == maxSignalPermissions {
			break
		}
		out = append(out, name)
	}
	return out
}

// routeProjectID is the route's {projectID}, "" when it has none.
func routeProjectID(r *http.Request) string {
	return chi.URLParam(r, "projectID")
}
