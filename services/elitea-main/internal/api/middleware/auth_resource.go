package middleware

// The access tokens of the coding resources (ADR-0064 Amendment 2, A2.1 and
// A2.3): a session of an `mcp` client signed in for the project MCP server or
// the model endpoint.
//
// A route group opts in with AuthConfig.Resources. Everywhere else the general
// path below refuses such a token with 403 before any handler runs, because the
// general validator refuses every session that has an audience. Even on an
// opted-in route the token is read by ONE authenticator, the one the route's
// resolver names for that very request, so it is accepted only at the resource
// it names (and, for the project MCP server, only for the project in its
// audience), whatever the route group mounts below.
//
// Three rules hold here, in this order:
//
//  1. The resolver says whether the request is for a resource that is open. A
//     closed resource, or a path that names none, leaves the request to the
//     general path, which answers as it did before this file existed.
//  2. The person is read live: the authenticator checks the session, the
//     client and the person's roles, and the principal validator checks the
//     account, on every call. A scope is checked only after both.
//  3. A scope only cuts. No scope holds the person's permissions open and none
//     adds to them: the permission resolver reads an `mcp` credential's
//     administration set as the standing set cut to the administration scopes,
//     which a coding scope is not, so it adds nothing. A token with no scope at
//     all opens nothing.

import (
	"net/http"
	"slices"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The credential sources a coding resource names in a refusal log line and its
// signal.
const (
	SourceProjectMCPToken = "project_mcp_token"
	SourceModelToken      = "model_token"
)

// reasonResourceScopeMissing is a token that holds none of the scopes its
// route needs. The credential and the person were both validated, so it is an
// authenticated caller's refusal. 403.
const reasonResourceScopeMissing = "resource_scope_missing"

// reasonResourceDisabled is a live token of a resource that is switched off.
// 403.
const reasonResourceDisabled = "resource_disabled"

// ResourceTokens makes a route group read the tokens of coding resources.
type ResourceTokens struct {
	// Prefix is the start of an access token this reads (`elnat_`). A bearer
	// that does not start with it never reaches Route.
	Prefix string
	// Route says which resource the request is for, and false when it is for
	// none that is open now: then the general path decides.
	Route func(r *http.Request) (ResourceRoute, bool)
}

// ResourceRoute is the resource one request is for.
type ResourceRoute struct {
	// Source names the resource in the log line and the signal of a refusal
	// (SourceProjectMCPToken, SourceModelToken).
	Source string
	// Authenticate reads the token for this resource and nothing else. carryOn
	// is true for a token that is no resource token at all (an `app` session),
	// which the general path then reads. The error is one of the general
	// validator's kinds: auth.ErrMCPTokenNotAccepted for a token of another
	// resource, auth.ErrDeviceRevoked, a wrapped auth.ErrCredentialRejected, or
	// a dependency fault.
	Authenticate func(r *http.Request, token string) (user auth.User, carryOn bool, err error)
	// Scopes are the scopes the request needs, of which one is enough. Nil
	// means no scope opens this request: the route is not part of the resource.
	Scopes []string
}

// serveResourceToken reads a bearer token that may be a coding resource's. It
// reports whether it answered the request (served, or refused).
func serveResourceToken(next http.Handler, w http.ResponseWriter, r *http.Request, cfg AuthConfig, token string) bool {
	tokens := cfg.Resources
	if tokens == nil || tokens.Route == nil || tokens.Prefix == "" || !strings.HasPrefix(token, tokens.Prefix) {
		return false
	}
	route, open := tokens.Route(r)
	if !open || route.Authenticate == nil {
		return false
	}
	user, carryOn, err := route.Authenticate(r, token)
	if carryOn {
		return false
	}
	if err != nil {
		writeTokenRefusal(w, r, route.Source, cfg, err)
		return true
	}
	if user.CredentialKind != auth.CredentialKindMCP || user.NativeClientID == "" {
		// An authenticator that admits another credential is a composition
		// error; the route does not serve it.
		logCredentialRefusal(r, route.Source, reasonMCPTokenNotAccepted)
		writeMCPTokenRefusal(w, r)
		return true
	}
	claimed := user
	user, err = validatePrincipal(r.Context(), cfg, user)
	if err != nil {
		writePrincipalRefusal(w, r, route.Source, claimed, err)
		return true
	}
	// What the authenticator read, kept whatever the principal validator
	// rebuilt: the kind decides the administration set, the scopes cut it, and
	// the project and roles are the ones read for this call.
	user.CredentialKind = auth.CredentialKindMCP
	user.CredentialScopes = claimed.CredentialScopes
	user.NativeClientID, user.NativePlatform = claimed.NativeClientID, claimed.NativePlatform
	user.ProjectID, user.Roles = claimed.ProjectID, claimed.Roles
	user.DefaultProjectID = claimed.DefaultProjectID
	if route.Scopes == nil {
		logCredentialRefusal(r, route.Source, reasonMCPTokenNotAccepted)
		writeMCPTokenRefusal(w, r)
		return true
	}
	if !slices.ContainsFunc(route.Scopes, func(scope string) bool { return slices.Contains(user.CredentialScopes, scope) }) {
		RefuseInsufficientScope(w, r, route.Source, user, route.Scopes[0])
		return true
	}
	serveAuthenticated(next, w, r, user, auth.AuthenticationSourceToken)
	return true
}

// InsufficientScopeChallenge is the WWW-Authenticate value of a token that
// lacks a scope (RFC 6750 section 3.1). It names the scope and nothing else:
// the resource metadata of the resource is added by the discovery wrapper that
// sits outside authentication.
func InsufficientScopeChallenge(scope string) string {
	return `Bearer error="insufficient_scope", scope="` + scope + `"`
}

// RefuseInsufficientScope answers 403 for a valid session of a person that
// does not hold the scope this request needs, names the scope in
// WWW-Authenticate, and raises the signal of the refusal. user is the
// validated principal. scope is a registered scope name, never text the client
// sent.
func RefuseInsufficientScope(w http.ResponseWriter, r *http.Request, source string, user auth.User, scope string) {
	userID, _ := positiveSessionUserID(user.UserID)
	logCredentialRefusalAs(r, source, reasonResourceScopeMissing, authnRefusal{userID: userID, authenticated: userID.Valid()})
	w.Header().Set("WWW-Authenticate", InsufficientScopeChallenge(scope))
	writeJSONError(w, http.StatusForbidden, errTypePermission, string(faults.NativeAuthInsufficientScope),
		faults.NativeAuthInsufficientScope.Sentence())
}
