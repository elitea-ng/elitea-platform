package adminmcp

import (
	"encoding/json"
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	v2mcp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/mcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// The two discovery documents of the endpoint. They are public (a client reads
// them before it holds a token), they carry URLs and scope names only, and they
// exist only while the endpoint is on.
const (
	ProtectedResourceMetadataPath   = v2mcp.ProtectedResourceMetadataPrefix + nativeauth.AdminMCPPath
	AuthorizationServerMetadataPath = "/.well-known/oauth-authorization-server"
)

// authorizationServerMetadata is the RFC 8414 document. It names no
// registration endpoint: an administrator registers a client.
type authorizationServerMetadata struct {
	Issuer                                     string   `json:"issuer"`
	AuthorizationEndpoint                      string   `json:"authorization_endpoint"`
	TokenEndpoint                              string   `json:"token_endpoint"`
	RevocationEndpoint                         string   `json:"revocation_endpoint"`
	ScopesSupported                            []string `json:"scopes_supported"`
	ResponseTypesSupported                     []string `json:"response_types_supported"`
	GrantTypesSupported                        []string `json:"grant_types_supported"`
	CodeChallengeMethodsSupported              []string `json:"code_challenge_methods_supported"`
	TokenEndpointAuthMethodsSupported          []string `json:"token_endpoint_auth_methods_supported"`
	RevocationEndpointAuthMethodsSupported     []string `json:"revocation_endpoint_auth_methods_supported"`
	AuthorizationResponseIssParameterSupported bool     `json:"authorization_response_iss_parameter_supported"`
}

// ServeProtectedResourceMetadata serves the RFC 9728 document.
func (h *Handler) ServeProtectedResourceMetadata(w http.ResponseWriter, r *http.Request) {
	h.serveMetadata(w, r, v2mcp.ProtectedResourceMetadata{
		Resource:               h.cfg.PublicOrigin + nativeauth.AdminMCPPath,
		AuthorizationServers:   []string{h.cfg.PublicOrigin},
		ScopesSupported:        adminaccess.AgentScopes(),
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "Administration MCP",
	})
}

// ServeAuthorizationServerMetadata serves the RFC 8414 document of the native
// authorization server.
func (h *Handler) ServeAuthorizationServerMetadata(w http.ResponseWriter, r *http.Request) {
	origin := h.cfg.PublicOrigin
	h.serveMetadata(w, r, authorizationServerMetadata{
		Issuer:                                     origin,
		AuthorizationEndpoint:                      origin + h.cfg.AuthorizePath,
		TokenEndpoint:                              origin + h.cfg.TokenPath,
		RevocationEndpoint:                         origin + h.cfg.RevokePath,
		ScopesSupported:                            adminaccess.AgentScopes(),
		ResponseTypesSupported:                     []string{"code"},
		GrantTypesSupported:                        []string{"authorization_code", "refresh_token"},
		CodeChallengeMethodsSupported:              []string{"S256"},
		TokenEndpointAuthMethodsSupported:          []string{"none"},
		RevocationEndpointAuthMethodsSupported:     []string{"none"},
		AuthorizationResponseIssParameterSupported: true,
	})
}

func (h *Handler) serveMetadata(w http.ResponseWriter, r *http.Request, document any) {
	if !h.enabled(r.Context()) {
		h.refuse(w, r, http.StatusNotFound, faults.AdminMcpDisabled, nil)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(document)
}
