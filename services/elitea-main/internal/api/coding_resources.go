package api

// The two coding resources an `mcp` sign-in can reach beside the
// administration endpoint (ADR-0064 Amendment 2, A2.1 and A2.3): the project
// MCP server of one project and the model endpoint.
//
// Three things are composed here and nowhere else, so they cannot disagree:
// which of the resources is open (CodingClients), whether a person may be
// issued a token for one (CodingAdmission, the composed ResourceAdmission), and
// which route reads which token (codingResourceTokens, the AuthConfig of the
// two route groups).

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/codingmeta"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// CodingClients is the boot state of the project MCP server and the model
// endpoint as resources of an `mcp` sign-in. The zero value is CLOSED: no
// token is issued for either and neither route reads one (the route refuses
// it as it always did). One switch opens both; the project MCP server also
// needs this deployment's own authorization server to be the issuer it names
// (codingmeta.IssuerNative), because a deployment that names the governed
// inbound issuer keeps that route for it.
type CodingClients struct {
	// Enabled is codingmeta.EnabledEnv.
	Enabled bool
	// Issuer is codingmeta.IssuerEnv, resolved. Empty is native.
	Issuer codingmeta.Issuer
}

// Open says whether the server of a coding resource accepts tokens of its
// own resource now. The administration endpoint is not decided here.
func (c CodingClients) Open(kind nativeauth.ResourceKind) bool {
	switch kind {
	case nativeauth.ResourceModel:
		return c.Enabled
	case nativeauth.ResourceProjectMCP:
		return c.Enabled && c.Issuer != codingmeta.IssuerGovernedInbound
	}
	return false
}

// CodingAdmission is the ResourceAdmission of the composition root: the
// administration endpoint's own rules (adminmcp.AdmitResource), and for the
// two coding resources the switch and the reserved break-glass account. The
// membership of the person in the project of a project MCP resource is checked
// by the store after this (nativeauth.Config.admitResource), at consent, at
// refresh and, as live roles, at every call.
//
// coding is read at each call, so the composition root fills in the issuer once
// it is resolved; a nil pointer is closed.
func CodingAdmission(coding *CodingClients) nativeauth.ResourceAdmission {
	return nativeauth.ResourceAdmissionFunc(func(
		ctx context.Context, q nativeauth.Querier, resource nativeauth.Resource, person nativeauth.ResourcePerson,
	) error {
		switch resource.Kind {
		case nativeauth.ResourceAdminMCP:
			return adminmcp.AdmitResource(ctx, q, resource, person)
		case nativeauth.ResourceProjectMCP, nativeauth.ResourceModel:
			if coding == nil || !coding.Open(resource.Kind) {
				return nativeauth.ErrResourceDisabled
			}
			if adminaccess.IsReservedBreakGlassEmail(person.Email) {
				return nativeauth.ErrReservedAccount
			}
			return nil
		}
		return nativeauth.ErrResourceDisabled
	})
}

// codingResourceTokens makes a route group read the tokens of the resource
// kind names, and no other. pool and clients are what the validators read; a
// group composed without either reads none.
func codingResourceTokens(
	kind nativeauth.ResourceKind, coding CodingClients, pool *pgxpool.Pool, clients *nativeauth.Registry,
	publicOrigin string,
) *apimw.ResourceTokens {
	if pool == nil || clients == nil || !coding.Open(kind) {
		return nil
	}
	resources := nativeauth.NewResources(publicOrigin)
	source := apimw.SourceModelToken
	if kind == nativeauth.ResourceProjectMCP {
		source = apimw.SourceProjectMCPToken
	}
	return &apimw.ResourceTokens{
		Prefix: nativeauth.PrefixAccessToken,
		Route: func(r *http.Request) (apimw.ResourceRoute, bool) {
			var path string
			switch kind {
			case nativeauth.ResourceModel:
				path = nativeauth.ModelPath
			case nativeauth.ResourceProjectMCP:
				// The project of the route, in the one form a resource has.
				path = "/app/" + chi.URLParam(r, "projectID") + "/mcp"
			}
			resource, ok := resources.ByPath(path)
			if !ok || resource.Kind != kind {
				return apimw.ResourceRoute{}, false
			}
			validator := nativeauth.NewResourceValidator(pool, clients, resource)
			route := apimw.ResourceRoute{
				Source: source,
				Authenticate: func(r *http.Request, token string) (auth.User, bool, error) {
					user, err := validator.Authenticate(r.Context(), token)
					switch {
					case err == nil:
						return user, false, nil
					case errors.Is(err, nativeauth.ErrNoAudience):
						return auth.User{}, true, nil
					case errors.Is(err, nativeauth.ErrWrongAudience):
						return auth.User{}, false, auth.ErrMCPTokenNotAccepted
					}
					return auth.User{}, false, err
				},
			}
			switch kind {
			case nativeauth.ResourceModel:
				if llmproxy.ServesModelInvoke(r.Method, r.URL.Path) {
					route.Scopes = []string{nativeauth.ScopeModelInvoke}
				}
			case nativeauth.ResourceProjectMCP:
				// One of the two opens the route; the scope of each tool is
				// decided where the tool is known (v2mcp.Handler).
				route.Scopes = nativeauth.CodingScopes(kind)
			}
			return route, true
		},
	}
}

// codingConsent adds the two coding resources to what a person can grant on
// the consent page: the scopes of A2.3, `project.mcp.tools` and `llm.invoke`
// preselected and `project.mcp.agents` not, because running an agent can spend
// money and call external systems. The text and the project chooser of the
// page are the consent story's (#4274); this offers the scopes and nothing
// more. Every other resource is the administration endpoint's.
type codingConsent struct{ admin nativeauth.ResourceConsent }

func codingScopeOffer(kind nativeauth.ResourceKind) nativeauth.ResourceOffer {
	switch kind {
	case nativeauth.ResourceProjectMCP:
		return nativeauth.ResourceOffer{Title: "this project's tools and agents", Scopes: []nativeauth.ScopeOffer{
			{Name: nativeauth.ScopeProjectMCPTools, Group: "Project", Label: "List and call the tools your role allows", Preselected: true},
			{Name: nativeauth.ScopeProjectMCPAgents, Group: "Project", Label: "Run agents and pipelines tagged for MCP"},
		}}
	case nativeauth.ResourceModel:
		return nativeauth.ResourceOffer{Title: "the model endpoint", Scopes: []nativeauth.ScopeOffer{
			{Name: nativeauth.ScopeModelInvoke, Group: "Models", Label: "Use the models your project may use, within its budget", Preselected: true},
		}}
	}
	return nativeauth.ResourceOffer{}
}

func isCodingScope(scope string) bool {
	return scope == nativeauth.ScopeProjectMCPTools || scope == nativeauth.ScopeProjectMCPAgents ||
		scope == nativeauth.ScopeModelInvoke
}

// KnownScope implements nativeauth.ResourceConsent.
func (c codingConsent) KnownScope(scope string) bool {
	return isCodingScope(scope) || c.admin.KnownScope(scope)
}

// Class implements nativeauth.ResourceConsent. A coding scope acts for the
// person and spends, so it is the wider class.
func (c codingConsent) Class(scopes []string) string {
	if slices.ContainsFunc(scopes, isCodingScope) {
		return adminmcp.ScopeClassWrite
	}
	return c.admin.Class(scopes)
}

// Offer implements nativeauth.ResourceConsent.
func (c codingConsent) Offer(ctx context.Context, resource nativeauth.Resource, person auth.User) (nativeauth.ResourceOffer, error) {
	switch resource.Kind {
	case nativeauth.ResourceProjectMCP, nativeauth.ResourceModel:
		return codingScopeOffer(resource.Kind), nil
	}
	return c.admin.Offer(ctx, resource, person)
}
