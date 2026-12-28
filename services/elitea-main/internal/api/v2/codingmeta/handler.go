// Package codingmeta serves the discovery documents of the resources an `mcp`
// sign-in covers (ADR-0064 Amendment 2, A2.2): the RFC 9728 protected resource
// metadata of the project MCP server and the model endpoint, the RFC 8414
// metadata of the native authorization server, and the `resource_metadata`
// challenge of a 401.
//
// A client reads these before it holds any credential, so they are public. They
// are built from the configured public origin and never from a header of the
// request, they depend on nothing about a project (its number is read as text,
// the database is not asked), and a resource that is not served answers 404.
//
// WHAT "SERVED" MEANS. A document promises a sign-in. Until a resource's
// server accepts the tokens, promising it would send a client through a browser
// consent that then fails, so Config.Served says which resources are open.
// Nothing here decides that: the composition root does, in one function.
package codingmeta

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	v2mcp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// The longest request path a document is looked up for. The longest real one,
// a project of ten digits, is 40 characters.
const maxPathLength = 128

// cacheControl bounds how long a client or a shared cache keeps a served
// document: a switched-off resource must disappear within a minute.
const cacheControl = "public, max-age=60"

// Config wires a Handler.
type Config struct {
	// PublicOrigin is this deployment's origin. Empty serves nothing: a
	// document must never name an origin taken from the request.
	PublicOrigin string
	// Served says whether the server of a kind of resource accepts its tokens.
	// Nil serves nothing.
	Served func(ctx context.Context, kind nativeauth.ResourceKind) bool
	// AdminScopes are the scopes of the administration endpoint.
	AdminScopes []string
	// Clients lists the registered native clients, for the metadata document
	// flag of the authorization server. Nil lists none.
	Clients func(ctx context.Context) ([]nativeauth.Client, error)
	// RegistrationEndpoint is the URL of dynamic client registration while it
	// is on, "" while it is off or does not exist. Nil is off.
	RegistrationEndpoint func(ctx context.Context) string
	// The paths of the native authorization server.
	AuthorizePath, TokenPath, RevokePath string
}

// Handler serves the documents.
type Handler struct {
	cfg       Config
	resources nativeauth.Resources
	origin    string
}

// New builds the handler.
func New(cfg Config) *Handler {
	resources := nativeauth.NewResources(cfg.PublicOrigin)
	origin := ""
	if resource, ok := resources.ByPath(nativeauth.ModelPath); ok {
		origin = strings.TrimSuffix(resource.URI, nativeauth.ModelPath)
	}
	return &Handler{cfg: cfg, resources: resources, origin: origin}
}

func (h *Handler) served(ctx context.Context, kind nativeauth.ResourceKind) bool {
	return h.origin != "" && h.cfg.Served != nil && h.cfg.Served(ctx, kind)
}

// notFound is the one answer of a document that is not served, whatever the
// reason: the resource is off, the path names no resource, or the project does
// not exist. Nothing separates them: the body carries no support reference
// either, which is new for every request, so one cause is one body (ADR-0068).
func notFound(w http.ResponseWriter, r *http.Request, code faults.Code) {
	w.Header().Set("Cache-Control", "no-store")
	httperr.Write(w, r.WithContext(faults.WithSupportRef(r.Context(), "")), slog.Default(), http.StatusNotFound, faults.New(code, nil))
}

func write(w http.ResponseWriter, document any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", cacheControl)
	_ = json.NewEncoder(w).Encode(document)
}

// resourceOfRequest is the resource a metadata request names: the path below
// the well-known prefix, in its canonical form.
func (h *Handler) resourceOfRequest(r *http.Request, kind nativeauth.ResourceKind) (nativeauth.Resource, bool) {
	path := r.URL.Path
	if len(path) > maxPathLength || r.URL.EscapedPath() != path {
		return nativeauth.Resource{}, false
	}
	rest, ok := strings.CutPrefix(path, v2mcp.ProtectedResourceMetadataPrefix)
	if !ok {
		return nativeauth.Resource{}, false
	}
	resource, ok := h.resources.ByPath(rest)
	return resource, ok && resource.Kind == kind
}

func (h *Handler) serveProtectedResource(w http.ResponseWriter, r *http.Request, kind nativeauth.ResourceKind, name string) {
	resource, ok := h.resourceOfRequest(r, kind)
	if !ok || !h.served(r.Context(), kind) {
		notFound(w, r, faults.NativeAuthResourceDisabled)
		return
	}
	write(w, v2mcp.ProtectedResourceMetadata{
		Resource:               resource.URI,
		AuthorizationServers:   []string{h.origin},
		ScopesSupported:        nativeauth.CodingScopes(kind),
		BearerMethodsSupported: []string{"header"},
		ResourceName:           name,
	})
}

// ServeProjectMCP serves GET /.well-known/oauth-protected-resource/app/{project}/mcp.
// The project number is read as text: the answer for a project that does not
// exist is the answer for one that does.
func (h *Handler) ServeProjectMCP(w http.ResponseWriter, r *http.Request) {
	h.serveProtectedResource(w, r, nativeauth.ResourceProjectMCP, "Elitea project MCP")
}

// ServeModel serves GET /.well-known/oauth-protected-resource/llm.
func (h *Handler) ServeModel(w http.ResponseWriter, r *http.Request) {
	h.serveProtectedResource(w, r, nativeauth.ResourceModel, "Elitea model endpoint")
}

// authorizationServerMetadata is the RFC 8414 document.
type authorizationServerMetadata struct {
	Issuer                                     string   `json:"issuer"`
	AuthorizationEndpoint                      string   `json:"authorization_endpoint"`
	TokenEndpoint                              string   `json:"token_endpoint"`
	RevocationEndpoint                         string   `json:"revocation_endpoint"`
	RegistrationEndpoint                       string   `json:"registration_endpoint,omitempty"`
	ScopesSupported                            []string `json:"scopes_supported"`
	ResponseTypesSupported                     []string `json:"response_types_supported"`
	GrantTypesSupported                        []string `json:"grant_types_supported"`
	CodeChallengeMethodsSupported              []string `json:"code_challenge_methods_supported"`
	TokenEndpointAuthMethodsSupported          []string `json:"token_endpoint_auth_methods_supported"`
	RevocationEndpointAuthMethodsSupported     []string `json:"revocation_endpoint_auth_methods_supported"`
	AuthorizationResponseIssParameterSupported bool     `json:"authorization_response_iss_parameter_supported"`
	ClientIDMetadataDocumentSupported          bool     `json:"client_id_metadata_document_supported,omitempty"`
}

// scopes is the union of the scopes of every resource that is served, without
// repeats, in the order admin, project MCP, model.
func (h *Handler) scopes(ctx context.Context) []string {
	var scopes []string
	if h.served(ctx, nativeauth.ResourceAdminMCP) {
		scopes = append(scopes, h.cfg.AdminScopes...)
	}
	for _, kind := range []nativeauth.ResourceKind{nativeauth.ResourceProjectMCP, nativeauth.ResourceModel} {
		if h.served(ctx, kind) {
			for _, scope := range nativeauth.CodingScopes(kind) {
				if !slices.Contains(scopes, scope) {
					scopes = append(scopes, scope)
				}
			}
		}
	}
	return scopes
}

// metadataDocumentRegistered says whether an enabled `mcp` client has a client
// ID metadata document.
func (h *Handler) metadataDocumentRegistered(ctx context.Context) bool {
	if h.cfg.Clients == nil {
		return false
	}
	clients, err := h.cfg.Clients(ctx)
	if err != nil {
		slog.Default().WarnContext(ctx, "coding metadata: the client registry could not be read; the document omits the metadata document flag", "error", err)
		return false
	}
	return slices.ContainsFunc(clients, func(c nativeauth.Client) bool {
		return c.Enabled && c.EffectiveKind() == nativeauth.KindMCP && c.MetadataDocumentURL != ""
	})
}

// ServeAuthorizationServer serves GET /.well-known/oauth-authorization-server.
// It answers while any resource is served and lists the scopes of those.
func (h *Handler) ServeAuthorizationServer(w http.ResponseWriter, r *http.Request) {
	scopes := h.scopes(r.Context())
	if len(scopes) == 0 {
		// The answer of the document while only the administration endpoint
		// could have served it, unchanged.
		notFound(w, r, faults.AdminMcpDisabled)
		return
	}
	registration := ""
	if h.cfg.RegistrationEndpoint != nil {
		registration = h.cfg.RegistrationEndpoint(r.Context())
	}
	write(w, authorizationServerMetadata{
		Issuer:                                     h.origin,
		AuthorizationEndpoint:                      h.origin + h.cfg.AuthorizePath,
		TokenEndpoint:                              h.origin + h.cfg.TokenPath,
		RevocationEndpoint:                         h.origin + h.cfg.RevokePath,
		RegistrationEndpoint:                       registration,
		ScopesSupported:                            scopes,
		ResponseTypesSupported:                     []string{"code"},
		GrantTypesSupported:                        []string{"authorization_code", "refresh_token"},
		CodeChallengeMethodsSupported:              []string{"S256"},
		TokenEndpointAuthMethodsSupported:          []string{"none"},
		RevocationEndpointAuthMethodsSupported:     []string{"none"},
		AuthorizationResponseIssParameterSupported: true,
		ClientIDMetadataDocumentSupported:          h.metadataDocumentRegistered(r.Context()),
	})
}

// metadataURL is the URL of the protected resource metadata of the resource of
// a request, built from the canonical path of the resource and not from the
// request.
func (h *Handler) metadataURL(kind nativeauth.ResourceKind, requestPath string) (string, bool) {
	path := nativeauth.ModelPath
	if kind == nativeauth.ResourceProjectMCP {
		const marker = "/mcp"
		head, tail, ok := strings.Cut(requestPath, marker)
		if !ok || len(requestPath) > maxPathLength || (tail != "" && tail[0] != '/') {
			return "", false
		}
		path = head + marker
	}
	resource, ok := h.resources.ByPath(path)
	if !ok || resource.Kind != kind {
		return "", false
	}
	return h.origin + v2mcp.ProtectedResourceMetadataPrefix + resource.Path, true
}

// challenge is the WWW-Authenticate value of a 401 at a resource.
func (h *Handler) challenge(kind nativeauth.ResourceKind, metadata string) string {
	return `Bearer resource_metadata="` + metadata + `", scope="` + strings.Join(nativeauth.CodingScopes(kind), " ") + `"`
}

// Challenge puts the resource_metadata challenge on a 401 of a resource that is
// served and has not set a challenge of its own. Everything else, and every
// request while the resource is not served, passes untouched.
func (h *Handler) Challenge(kind nativeauth.ResourceKind) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !h.served(r.Context(), kind) {
				next.ServeHTTP(w, r)
				return
			}
			metadata, ok := h.metadataURL(kind, r.URL.Path)
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(&challengeWriter{ResponseWriter: w, metadata: metadata, value: h.challenge(kind, metadata)}, r)
		})
	}
}

// challengeWriter adds the challenge to a 401, and the metadata URL to the
// challenge of a 403 for a missing scope (RFC 6750 section 3.1; the MCP
// authorization specification asks for the metadata there too). Streaming
// passes through.
type challengeWriter struct {
	http.ResponseWriter
	metadata, value string
}

func (c *challengeWriter) WriteHeader(status int) {
	header := c.Header()
	switch current := header.Get("WWW-Authenticate"); {
	case status == http.StatusUnauthorized && current == "":
		header.Set("WWW-Authenticate", c.value)
	case status == http.StatusForbidden && strings.HasPrefix(current, `Bearer error="insufficient_scope"`) &&
		!strings.Contains(current, "resource_metadata="):
		header.Set("WWW-Authenticate", current+`, resource_metadata="`+c.metadata+`"`)
	}
	c.ResponseWriter.WriteHeader(status)
}

// Flush keeps an SSE response streaming through the wrapper.
func (c *challengeWriter) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (c *challengeWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// ProjectMCPDocument chooses what GET /.well-known/oauth-protected-resource/app/{project}/mcp[/...]
// answers. governed is the existing governed inbound handler, nil when it is
// not configured.
//
// While the issuer is governed_inbound, or while this deployment's own tokens
// are not yet accepted at the route, the answer is the governed handler's,
// unchanged. Otherwise it is the document of this package, which answers 404
// when the project MCP server is not served.
func (h *Handler) ProjectMCPDocument(governed http.Handler, issuer func(context.Context) Issuer) http.Handler {
	native := http.HandlerFunc(h.ServeProjectMCP)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if governed != nil && (issuer(r.Context()) == IssuerGovernedInbound || !h.served(r.Context(), nativeauth.ResourceProjectMCP)) {
			governed.ServeHTTP(w, r)
			return
		}
		native.ServeHTTP(w, r)
	})
}
