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

func (h *Handler) serveMetadata(w http.ResponseWriter, r *http.Request, document any) {
	if !h.enabled(r.Context()) {
		h.refuse(w, r, http.StatusNotFound, faults.AdminMcpDisabled, nil)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(document)
}
