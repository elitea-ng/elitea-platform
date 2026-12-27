package api

// The token rule of the action table, enforced (ADR-0059 decision 7, "Tokens
// and critical actions", story R1.2b, issue 2592). The rule itself is
// adminaccess.TokenRefusal; this file finds the entry a request reaches and
// applies it, before the route's own gate.
//
// It acts on personal access tokens (auth.CredentialKindToken) and on admin MCP
// sessions (auth.CredentialKindMCP, ADR-0064). For any other credential it is a
// pass-through with no lookup. For a token, it finds
// the route pattern with the finished router's own lookup (as the
// maintenance gate does, maintenance_routes.go), picks the entry of the
// action table, and, when the entry may refuse the token, reads the token's
// admin_access once through the administration-mode resolution.
//
// Picking the entry is apimw.SelectAdminActions (middleware/admin_actions.go),
// shared with the elevation restrictions and the reason check. Classifier
// outcomes the request alone cannot tell apart: when every outcome gives the
// same answer, that answer; otherwise, when the classifier's handler applies
// the rule itself (adminaccess.TokenRuleInHandler), the token caller is put on
// the context for it; otherwise the token is refused: the closed failure.

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type tokenCriticalActions struct {
	routes   chi.Routes
	resolver auth.PermissionResolver
}

// mark records the finished router; nothing writes it afterwards.
func (g *tokenCriticalActions) mark(r chi.Routes) { g.routes = r }

func (g *tokenCriticalActions) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := auth.UserFromContext(r.Context())
		if !ok || g.routes == nil ||
			(principal.CredentialKind != auth.CredentialKindToken && principal.CredentialKind != auth.CredentialKindMCP) {
			next.ServeHTTP(w, r)
			return
		}
		if principal.CredentialKind == auth.CredentialKindMCP {
			// An admin MCP session reaches no route of this router: the
			// endpoint of its own admits it and runs the gates through
			// adminaccess.Admit, with the scope, elevation and console-only
			// rules the router's gates do not know (ADR-0064 decision 4).
			// The one way in is a grouped read the step runner of that
			// endpoint made itself, in this process: it has been through
			// Admit with this token rule, and the route's own gates run next.
			if _, inProcess := auth.InProcessPrincipal(r.Context()); inProcess {
				g.serveInProcessMCP(w, r, next)
				return
			}
			refuseMCPSession(w, r)
			return
		}
		candidates, rctx := g.candidates(r)
		if len(candidates) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		candidates, r = apimw.SelectAdminActions(candidates, r, rctx)
		if !adminaccess.AnyTokenMayRefuse(candidates) {
			next.ServeHTTP(w, r)
			return
		}
		caller, resolved := g.tokenCaller(r, principal)
		if !resolved {
			refuseToken(w, r, candidates, &adminaccess.Refusal{
				Code:    adminaccess.CodeTokenCriticalAction,
				Message: "the access of this personal access token could not be read, so the action was refused",
			})
			return
		}
		verdict := adminaccess.TokenGate(candidates, caller)
		switch {
		case verdict.InHandler:
			next.ServeHTTP(w, r.WithContext(adminaccess.ContextWithTokenCaller(r.Context(), caller)))
		case verdict.Refusal != nil:
			refuseToken(w, r, candidates, verdict.Refusal)
		default:
			next.ServeHTTP(w, r)
		}
	})
}

// serveInProcessMCP is the route's own gate for a step of the endpoint: the rule
// of an admin MCP session (adminaccess.MCPRefusal) runs here too, so the route does
// not rest on the step runner alone. A critical entry is opened only by the
// approval that the step's apply consumed (auth.ContextWithInProcessApproval),
// and only for the method and the pattern it was admitted for; an entry marked
// console only is never opened. Where the entry depends on what the request
// changes and the handler applies the rule itself (adminaccess.TokenRuleInHandler),
// the handler decides with the same rule, on the entry it classified from the
// stored row: a change of a provider's name is served, a change of trust is
// refused. A route that is in no entry of the table is served as before: the
// route caller reaches only declared routes.
func (g *tokenCriticalActions) serveInProcessMCP(w http.ResponseWriter, r *http.Request, next http.Handler) {
	candidates, rctx := g.candidates(r)
	if len(candidates) == 0 {
		next.ServeHTTP(w, r)
		return
	}
	candidates, r = apimw.SelectAdminActions(candidates, r, rctx)
	caller := adminaccess.TokenCaller{MCP: true, ApprovalConsumed: approvalOpens(r, candidates)}
	verdict := adminaccess.TokenGate(candidates, caller)
	switch {
	case verdict.InHandler:
		next.ServeHTTP(w, r.WithContext(adminaccess.ContextWithTokenCaller(r.Context(), caller)))
	case verdict.Refusal != nil:
		refuseToken(w, r, candidates, verdict.Refusal)
	default:
		next.ServeHTTP(w, r)
	}
}

// approvalOpens reports whether the approval on the request is for every entry
// the request may be: the same method and pattern, no other. The approval must
// also be for one of those entries by name (auth.InProcessApproval.Actions): a
// route that carries many entries, as the Configuration sections do, is never
// opened for another section by the approval of one, whether the selector told
// the request is one entry or it may still be several (the handler then
// classifies and applies the rule on the entry it found).
func approvalOpens(r *http.Request, entries []adminaccess.Action) bool {
	approval, ok := auth.InProcessApprovalOf(r.Context())
	if !ok {
		return false
	}
	for _, entry := range entries {
		if entry.Method != approval.Method || entry.Pattern != approval.Pattern {
			return false
		}
	}
	// The approval is of the entries its step was admitted for: a request whose
	// candidates (one, or the several of a route that has more) share none of those
	// names is not the step's.
	if !slices.ContainsFunc(entries, func(entry adminaccess.Action) bool { return slices.Contains(approval.Actions, entry.Name) }) {
		return false
	}
	return len(entries) > 0
}

// refuseMCPSession answers 403 to an admin MCP session on a route of this
// router.
func refuseMCPSession(w http.ResponseWriter, r *http.Request) {
	refusal := &adminaccess.Refusal{
		Code:    adminaccess.CodeTokenCriticalAction,
		Message: "an admin MCP session cannot call this route: it opens the admin MCP endpoint only",
	}
	slog.WarnContext(r.Context(), "an admin MCP session was refused on a route of the REST router",
		"code", refusal.Code, "method", r.Method, "path", r.URL.Path)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(refusal.Body())
}

// candidates answers the entries of the (method, pattern) the request routes
// to, with the route context of the lookup (its path parameters).
func (g *tokenCriticalActions) candidates(r *http.Request) ([]adminaccess.Action, *chi.Context) {
	return apimw.AdminActionCandidates(g.routes, r)
}

// tokenCaller reads the token's admin_access through the administration-mode resolution
// the route gate makes too.
func (g *tokenCriticalActions) tokenCaller(r *http.Request, principal auth.User) (adminaccess.TokenCaller, bool) {
	if g.resolver == nil {
		return adminaccess.TokenCaller{}, false
	}
	resolution, err := g.resolver.ResolvePermissions(r.Context(), principal,
		auth.PermissionModeAdministration, "")
	if err != nil {
		return adminaccess.TokenCaller{}, false
	}
	return adminaccess.TokenCaller{Access: resolution.TokenAdminAccess}, true
}

// refuseToken answers 403 with the stable code and annotates the admin audit
// row of the request with the entry, or the route when no single entry was
// picked.
func refuseToken(w http.ResponseWriter, r *http.Request, entries []adminaccess.Action, refusal *adminaccess.Refusal) {
	name := entries[0].Key()
	if len(entries) > 1 {
		name = entries[0].Method + " " + entries[0].Pattern
	}
	audit.Annotate(r.Context(), audit.Annotation{
		Action:     adminaccess.TokenRefusedAuditAction,
		EntityType: "admin_action",
		EntityName: name,
	})
	slog.WarnContext(r.Context(), "a personal access token was refused on an administration action",
		"code", refusal.Code, "action", name)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": refusal.Message, "code": refusal.Code})
}
