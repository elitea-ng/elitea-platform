package middleware

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
	"github.com/go-chi/chi/v5"
)

// RequirePermissions gates a route on the permission set the caller ALREADY
// carries in `auth.User.Permissions`. It asks no resolver and reads no database.
//
// DO NOT USE IT ON A PRODUCTION ROUTE. Production never fills that field. The
// only source that assigns it is the legacy Redis-RPC validator at
// internal/infra/authsvc/rpc.go:121, and production wires
// `authsvc.NewPrincipalValidator` instead, which leaves the field nil. So a
// route gated this way answers 403 to EVERY caller, the operator included, and
// no migration can grant a way in.
//
// That defect shipped on the gateway governance routes and #386 fixed it. The
// route now uses RequireCentralPermissions. This constructor has no production
// call site today. Use RequireCentralPermissions for a platform-wide surface, or
// RequireResolvedPermissions for a project-scoped one. Both ask the resolver.
func RequirePermissions(required ...string) func(http.Handler) http.Handler {
	requiredSet := make(map[string]struct{}, len(required))
	for _, p := range required {
		requiredSet[p] = struct{}{}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, ok := auth.UserFromContext(r.Context())
			if !ok {
				apierr.WriteStatus(w, http.StatusUnauthorized, "authentication required")
				return
			}

			if !hasIntersection(requiredSet, permissionSet(user.Permissions)) {
				apierr.WriteStatus(w, http.StatusForbidden, "insufficient permissions")
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

func RequireResolvedPermissions(
	resolver auth.PermissionResolver,
	mode string,
	required ...string,
) func(http.Handler) http.Handler {
	return RequireResolvedPermissionsForProject(
		resolver,
		mode,
		func(r *http.Request) (string, bool) {
			projectID := chi.URLParam(r, "projectID")
			return projectID, projectID != ""
		},
		required...,
	)
}

// HoldsResolvedPermission answers, INSIDE a handler, whether the caller holds
// `permission` in the route's `{projectID}`, resolved the same way
// RequireResolvedPermissions resolves its gate.
//
// It is for a handler whose required permission depends on the request body
// or the stored row, so the route gate cannot state it: the dimension update
// needs dimension.create only when it promotes. A missing principal, project
// or resolver, and auth.ErrPermissionDenied, answer false; any other
// resolution failure is returned, so the caller fails the request instead of
// guessing.
func HoldsResolvedPermission(
	resolver auth.PermissionResolver,
	mode string,
	permission string,
) func(*http.Request) (bool, error) {
	return func(r *http.Request) (bool, error) {
		user, ok := auth.UserFromContext(r.Context())
		projectID := chi.URLParam(r, "projectID")
		if !ok || resolver == nil || projectID == "" {
			return false, nil
		}
		resolution, err := resolver.ResolvePermissions(r.Context(), user, mode, projectID)
		if errors.Is(err, auth.ErrPermissionDenied) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		_, held := permissionSet(resolution.Permissions)[permission]
		return held, nil
	}
}

// HoldsPermissionIn answers whether the caller holds permission in mode for
// a project the handler names (not the URL's), e.g. every project a request
// body lists. A denied resolution is false, not an error.
func HoldsPermissionIn(
	resolver auth.PermissionResolver,
	mode string,
	permission string,
) func(*http.Request, string) (bool, error) {
	return func(r *http.Request, projectID string) (bool, error) {
		user, ok := auth.UserFromContext(r.Context())
		if !ok || resolver == nil {
			return false, nil
		}
		resolution, err := resolver.ResolvePermissions(r.Context(), user, mode, projectID)
		if errors.Is(err, auth.ErrPermissionDenied) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		_, held := permissionSet(resolution.Permissions)[permission]
		return held, nil
	}
}

// HoldsMembershipPermission answers whether the caller holds permission in
// mode in AT LEAST ONE project they are a member of (the union
// RequireResolvedMembershipPermissions gates on), for a handler that
// combines it with another check. A missing principal or resolver, and
// auth.ErrPermissionDenied, answer false; any other resolution failure is
// returned.
func HoldsMembershipPermission(
	resolver auth.MembershipPermissionResolver,
	mode string,
	permission string,
) func(*http.Request) (bool, error) {
	return func(r *http.Request) (bool, error) {
		user, ok := auth.UserFromContext(r.Context())
		if !ok || resolver == nil {
			return false, nil
		}
		resolution, err := resolver.ResolveMembershipPermissions(r.Context(), user, mode)
		if errors.Is(err, auth.ErrPermissionDenied) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		_, held := permissionSet(resolution.Permissions)[permission]
		return held, nil
	}
}

// RequireCentralPermissions gates a route on a CENTRAL (project-less)
// permission — the `administration` and `developer` modes, where
// `legacyrbac.PostgresResolver` reads auth_core__user_role/auth_core__role
// directly and ignores the project id entirely.
//
// RequireResolvedPermissions cannot express this: its extractor demands a
// non-empty `{projectID}` URL param, and the admin-panel routes
// (`/admin/auth_users/{mode}`, `/admin/user_suspend/{mode}/{userID}`, …) have
// no project in their path. Before unit A14 that meant admin-panel writes had
// no route-level gate available at all.
func RequireCentralPermissions(
	resolver auth.PermissionResolver,
	mode string,
	required ...string,
) func(http.Handler) http.Handler {
	return RequireResolvedPermissionsForProject(
		resolver,
		mode,
		// Always valid, always empty: central modes ignore the project id.
		func(*http.Request) (string, bool) { return "", true },
		required...,
	)
}

// RequireResolvedMembershipPermissions gates a route on the caller holding one
// of `required` in AT LEAST ONE project they are a member of.
//
// Use it only where the handler's own answer is already scoped to those
// memberships. The project list is such a route: it returns the caller's
// projects and nothing else, so resolving its gate against one project in the
// URL asked a question the answer does not depend on — and refused every
// account that is not a member of that one project (#830).
//
// It is not a weaker gate than RequireResolvedPermissions. A caller with no
// membership resolves to an empty set and gets 403, and a caller whose roles
// grant nothing gets 403 as well.
func RequireResolvedMembershipPermissions(
	resolver auth.MembershipPermissionResolver,
	mode string,
	required ...string,
) func(http.Handler) http.Handler {
	requiredSet := permissionSet(required)

	return func(next http.Handler) http.Handler {
		return markAdministration(mode, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, ok := auth.UserFromContext(r.Context())
			if !ok {
				apierr.WriteStatus(w, http.StatusUnauthorized, "authentication required")
				return
			}
			// Fail closed, exactly as RequireResolvedPermissionsForProject
			// does: a route composed without a resolver refuses everyone
			// rather than running ungated.
			if resolver == nil {
				apierr.WriteStatus(w, http.StatusForbidden, "insufficient permissions")
				return
			}
			// The membership gate names no project: its signals are in the
			// platform partition.
			if nativeAtAdministrationGate(user, mode) {
				emitAuthzDenied(r, mode, "", callerUserID(user), required, AuthzReasonNativeSession)
				apierr.WriteStatus(w, http.StatusForbidden, "insufficient permissions")
				return
			}

			resolution, err := resolver.ResolveMembershipPermissions(r.Context(), user, mode)
			if err != nil {
				if errors.Is(err, auth.ErrPermissionDenied) {
					emitAuthzDenied(r, mode, "", callerUserID(user), required, AuthzReasonPrincipalDenied)
				}
				writeResolverError(w, r, err)
				return
			}
			if !hasIntersection(requiredSet, permissionSet(resolution.Permissions)) {
				emitAuthzDenied(r, mode, "", resolution.UserID, required, AuthzReasonNotHeld)
				apierr.WriteStatus(w, http.StatusForbidden, "insufficient permissions")
				return
			}

			user.UserID = strconv.FormatInt(resolution.UserID, 10)
			ctx := auth.ContextWithUser(r.Context(), user)
			next.ServeHTTP(w, r.WithContext(ctx))
		}))
	}
}

type ProjectIDExtractor func(*http.Request) (string, bool)

func ProjectIDFromQuery(parameter string) ProjectIDExtractor {
	return func(r *http.Request) (string, bool) {
		projectID := r.URL.Query().Get(parameter)
		value, err := strconv.ParseInt(projectID, 10, 64)
		return projectID, err == nil && value > 0 && strconv.FormatInt(value, 10) == projectID
	}
}

func RequireResolvedPermissionsForProject(
	resolver auth.PermissionResolver,
	mode string,
	projectID ProjectIDExtractor,
	required ...string,
) func(http.Handler) http.Handler {
	requiredSet := permissionSet(required)

	return func(next http.Handler) http.Handler {
		return markAdministration(mode, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, ok := auth.UserFromContext(r.Context())
			if !ok {
				apierr.WriteStatus(w, http.StatusUnauthorized, "authentication required")
				return
			}
			if resolver == nil || projectID == nil {
				apierr.WriteStatus(w, http.StatusForbidden, "insufficient permissions")
				return
			}

			resolvedProjectID, validProjectID := projectID(r)
			if !validProjectID {
				apierr.WriteStatus(w, http.StatusForbidden, "insufficient permissions")
				return
			}
			if nativeAtAdministrationGate(user, mode) {
				emitAuthzDenied(r, mode, resolvedProjectID, callerUserID(user), required, AuthzReasonNativeSession)
				apierr.WriteStatus(w, http.StatusForbidden, "insufficient permissions")
				return
			}

			resolution, err := resolver.ResolvePermissions(
				r.Context(),
				user,
				mode,
				resolvedProjectID,
			)
			if err != nil {
				if errors.Is(err, auth.ErrPermissionDenied) {
					emitAuthzDenied(r, mode, resolvedProjectID, callerUserID(user), required, AuthzReasonPrincipalDenied)
				}
				writeResolverError(w, r, err)
				return
			}
			if !hasIntersection(requiredSet, permissionSet(resolution.Permissions)) {
				emitAuthzDenied(r, mode, resolvedProjectID, resolution.UserID, required, AuthzReasonNotHeld)
				apierr.WriteStatus(w, http.StatusForbidden, "insufficient permissions")
				return
			}

			user.UserID = strconv.FormatInt(resolution.UserID, 10)
			ctx := auth.ContextWithUser(r.Context(), user)
			ctx = context.WithValue(ctx, resolvedProjectPermissionsKey{}, resolvedProjectPermissions{
				mode: mode, projectID: resolvedProjectID, permissions: append([]string(nil), resolution.Permissions...),
			})
			ctx = withEgressProject(ctx, resolvedProjectID)
			next.ServeHTTP(w, r.WithContext(ctx))
		}))
	}
}

// administrationGate is the handler an administration-mode route gate of this
// package wraps its route in. The type is the mark IsAdministrationGate reads:
// the maintenance gate lets a holder of any administration permission through
// to a route behind one, and the route gate decides (ADR-0059 R0.4b).
type administrationGate struct{ http.Handler }

// markAdministration wraps h in the mark when mode is the administration mode.
func markAdministration(mode string, h http.Handler) http.Handler {
	if isAdministrationMode(mode) {
		return administrationGate{h}
	}
	return h
}

func isAdministrationMode(mode string) bool {
	return strings.EqualFold(strings.TrimSpace(mode), auth.PermissionModeAdministration)
}

// IsAdministrationGated reports whether h is a handler an administration-mode
// route gate of this package built, or one MarkAdministrationRoute marked.
func IsAdministrationGated(h http.Handler) bool {
	_, ok := h.(administrationGate)
	return ok
}

// MarkAdministrationRoute marks a route whose administration-mode check is in
// its handler, so that the maintenance gate treats it like a route behind an
// administration gate (ADR-0059 R0.4b). It decides nothing. Use it only on a
// route whose handler refuses every caller its administration check refuses,
// or on a read-only route that answers every signed-in caller only about the
// caller and the registry (the console capability document and its item
// route, ADR-0059 R3.1a): a holder of any administration permission reaches
// the handler during a window. A caller with none is refused by the window
// on every route, marked or not.
func MarkAdministrationRoute(next http.Handler) http.Handler { return administrationGate{next} }

// ModeGatedEndpoint is an endpoint whose {mode} path segment selects its gate
// at request time, so no route-level middleware shows it (the secrets routes
// serve the project vault and the global vault on one route). The router asks
// it, with the {mode} of the request, whether an administration-mode route
// gate decides that request.
type ModeGatedEndpoint interface {
	AdministrationGated(mode string) bool
}

// IsAdministrationGate reports whether mw is an administration-mode route gate
// of this package: RequireCentralPermissions, RequireResolvedPermissions,
// RequireResolvedPermissionsForProject or RequireResolvedMembershipPermissions
// built for the administration mode. It wraps a handler that serves nothing to
// read the mark, so call it on middleware, never per request.
//
// The router calls it once for each middleware of each route at start-up, as
// chi already wraps each inline middleware once per route. That holds only
// while wrapping is cheap: every middleware of the router builds its state
// in its constructor and allocates nothing but the returned handler when it
// wraps (audited for R0.4b: RequestID, cors, OtelMiddleware, the JSON
// compressor, Auth, Audit, Maintenance and the gates of this file).
func IsAdministrationGate(mw func(http.Handler) http.Handler) bool {
	if mw == nil {
		return false
	}
	return IsAdministrationGated(mw(http.NotFoundHandler()))
}

// nativeAtAdministrationGate reports a native device session (desktop,
// mobile) at an administration-mode ROUTE gate. No such gate admits one
// (ADR-0059 decision 7, "Native sessions"): the two permissions a native
// session keeps (registry rows marked native_client) serve the two
// in-application checks that call the resolver themselves, the maintenance
// bypass and Marketplace moderation. Without this, `runtime.plugins`, a legacy
// name many administration routes still accept, would open those routes to a
// stolen desktop refresh token.
func nativeAtAdministrationGate(user auth.User, mode string) bool {
	return user.CredentialKind == auth.CredentialKindNative && isAdministrationMode(mode)
}

// AdministrationGatesRefuse reports whether every administration-mode route
// gate of this package refuses user before it resolves anything: a native
// device session. The console capability document (ADR-0059 R3.1a) asks it,
// so the document opens no item a gate would refuse.
func AdministrationGatesRefuse(user auth.User) bool {
	return nativeAtAdministrationGate(user, auth.PermissionModeAdministration)
}

type resolvedProjectPermissionsKey struct{}

type resolvedProjectPermissions struct {
	mode, projectID string
	permissions     []string
}

// ResolvedProjectPermissions answers the permission set
// RequireResolvedPermissionsForProject resolved for this request's caller in
// projectID under mode, so a handler that needs a second permission of the same
// project (an optional part of its answer) reads it here instead of asking the
// resolver again. ok is false when the gate did not run for that project and
// mode.
func ResolvedProjectPermissions(ctx context.Context, mode, projectID string) ([]string, bool) {
	resolved, ok := ctx.Value(resolvedProjectPermissionsKey{}).(resolvedProjectPermissions)
	if !ok || resolved.mode != mode || resolved.projectID != projectID {
		return nil, false
	}
	return append([]string(nil), resolved.permissions...), true
}

// writeResolverError answers a permission-resolver error.
//
// The resolver reports a REFUSAL as auth.ErrPermissionDenied. Every other
// error is an infrastructure failure: a saturated connection pool, a query
// timeout, or a scan failure. The two must not share one status code. When
// they do, a database outage reaches the user as "insufficient permissions" on
// every screen. It reaches the operator as a wall of 403 answers with no 5xx
// and no error rate alert.
//
// A canceled request context means the client went away. It gets no status and
// no log line, because a 5xx there is a false alarm.
func writeResolverError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, auth.ErrPermissionDenied):
		apierr.WriteStatus(w, http.StatusForbidden, "insufficient permissions")
	case errors.Is(err, context.Canceled), errors.Is(r.Context().Err(), context.Canceled):
		return
	default:
		slog.ErrorContext(r.Context(), "permission resolution failed",
			"error", err,
			"method", r.Method,
			"path", r.URL.Path,
		)
		apierr.WriteStatus(w, http.StatusInternalServerError, "permission resolution failed")
	}
}

func permissionSet(perms []string) map[string]struct{} {
	result := make(map[string]struct{}, len(perms))
	for _, p := range perms {
		result[p] = struct{}{}
	}
	return result
}

func hasIntersection(required, userPerms map[string]struct{}) bool {
	for k := range required {
		if _, ok := userPerms[k]; ok {
			return true
		}
	}
	return false
}

// hasAll reports whether userPerms holds EVERY permission in required. An
// empty required set is false: a check that requires nothing must not pass.
//
// It is the AND counterpart of hasIntersection, for the governed credential
// decision (ADR-0039 decision 7, internal/authzcompose). hasIntersection and
// the route gates that call it keep their any-overlap semantics.
func hasAll(required, userPerms map[string]struct{}) bool {
	if len(required) == 0 {
		return false
	}
	for k := range required {
		if _, ok := userPerms[k]; !ok {
			return false
		}
	}
	return true
}

// HoldsAllPermissions reports whether held contains every name in required
// (hasAll). Empty required is false.
func HoldsAllPermissions(required, held []string) bool {
	return hasAll(permissionSet(required), permissionSet(held))
}
