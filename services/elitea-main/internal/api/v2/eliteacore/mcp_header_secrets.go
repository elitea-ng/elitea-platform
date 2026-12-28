package eliteacore

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secrethosts"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
)

// MCPHeaderSecretReader reads one secret of a project vault by name, for the
// `{{secret.NAME}}` references in the headers Load Tools sends (#4088). It
// reads the project's own vault only, never the admin vault: Load Tools
// dials a URL the caller chose, and a global secret must not follow it
// (the rule the MCP OAuth proxy keeps for a token endpoint, #1286).
//
// found is false when the vault holds no such name, or the project has no
// vault yet; err is any other failure.
type MCPHeaderSecretReader interface {
	ReadMCPHeaderSecret(ctx context.Context, projectID objectids.ProjectID, name string) (value string, found bool, err error)
}

// WithMCPHeaderSecrets wires the project vault reader of Load Tools. Left
// unwired, a header that names a reference is refused with a sentence, never
// sent as the literal placeholder.
func WithMCPHeaderSecrets(reader MCPHeaderSecretReader) Option {
	return func(handler *Handler) { handler.mcpHeaderSecrets = reader }
}

// errMCPHeaderSecretMissing is a reference the project vault does not hold.
var errMCPHeaderSecretMissing = errors.New("the project holds no such secret")

// errMCPHeaderSecretUnbound is a sealed (hidden) secret that no MCP toolkit
// of the project sends to this server URL.
var errMCPHeaderSecretUnbound = errors.New("the secret is sealed for another server")

// hiddenSecretName is the shape a seal mints: 32 lowercase hex characters.
var hiddenSecretName = regexp.MustCompile(`^[0-9a-f]{32}$`)

// resolveMCPSyncHeaders replaces the `{{secret.NAME}}` references in the
// headers a Load Tools request sends with the project's secrets, as a run
// resolves the saved toolkit's (#4088). Before, the placeholder went to the
// server as typed and the server answered 401. On a failure it writes the
// answer and returns false. No value is logged or returned.
//
// The URL is the caller's, so a SEALED secret (a value a toolkit save moved
// into the vault, named by its 32-hex id) resolves only when an MCP toolkit
// of the project already sends that reference to this very URL: the value
// may go back to the server it was saved for, never to another one. A
// user-named project secret resolves as it does in any toolkit field.
func (h *Handler) resolveMCPSyncHeaders(w http.ResponseWriter, r *http.Request, projectParam, serverURL string, headers map[string]string) (map[string]string, bool) {
	if !mcpregistry.HeaderSecretReferences(headers) {
		return headers, true
	}
	projectID, validProject := objectids.Param[objectids.ProjectID](projectParam)
	if !validProject {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "error": "invalid project"})
		return nil, false
	}
	if h.mcpHeaderSecrets == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"success": false,
			"error":   "the project secrets the headers name cannot be read on this deployment",
		})
		return nil, false
	}
	// The server URL is the destination every header value goes to: a secret
	// with a list of allowed hosts resolves only when it is on the list.
	ctx := secrethosts.WithDestinations(r.Context(), serverURL)
	resolved, err := mcpregistry.ResolveHeaderSecrets(headers, func(name string) (string, error) {
		if hiddenSecretName.MatchString(name) {
			bound, err := h.mcpHeaderSecretBound(ctx, projectID, serverURL, name)
			if err != nil {
				return "", err
			}
			if !bound {
				return "", errMCPHeaderSecretUnbound
			}
		}
		value, found, err := h.mcpHeaderSecrets.ReadMCPHeaderSecret(ctx, projectID, name)
		if err != nil {
			return "", err
		}
		if !found {
			return "", errMCPHeaderSecretMissing
		}
		return value, nil
	})
	var named *mcpregistry.HeaderSecretError
	var refusal *secrethosts.Refusal
	switch {
	case errors.As(err, &refusal):
		// The refusal names the secret and the host, never a value.
		writeJSON(w, http.StatusOK, map[string]any{"success": false, "error": refusal.Error(), "code": string(refusal.Code())})
		return nil, false
	case err == nil:
		for header, value := range resolved {
			if strings.ContainsAny(value, "\r\n\x00") {
				writeJSON(w, http.StatusOK, map[string]any{
					"success": false,
					"error":   "The secret named in the header " + header + " holds a line break, which a header cannot carry.",
				})
				return nil, false
			}
		}
		return resolved, true
	case errors.As(err, &named) && errors.Is(err, errMCPHeaderSecretMissing):
		// The caller's own typing: the answer names the header and the
		// secret it asked for, as the form shows `error` as it is.
		writeJSON(w, http.StatusOK, map[string]any{
			"success": false,
			"error":   "The header " + named.Header + " names the secret " + named.Secret + ", which this project does not hold.",
		})
		return nil, false
	case errors.As(err, &named) && errors.Is(err, errMCPHeaderSecretUnbound):
		writeJSON(w, http.StatusOK, map[string]any{
			"success": false,
			"error": "The header " + named.Header + " holds a value saved for another server URL. " +
				"Type the value again to load the tools of this URL.",
		})
		return nil, false
	}
	slog.ErrorContext(ctx, "mcp_sync_tools: project secrets read failed", "project_id", projectID, "err", err)
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{
		"success": false,
		"error":   "the project secrets could not be read",
	})
	return nil, false
}

// MCPConnectionResolver answers the stored address and headers behind the
// marks a toolkit form shows (toolkits.Handler.ResolveMCPConnection).
type MCPConnectionResolver interface {
	ResolveMCPConnection(ctx context.Context, projectID objectids.ProjectID, toolkitType, address string, headers map[string]string) (string, map[string]string, bool, error)
}

// resolveMCPSyncMarks replaces the marks that a toolkit read serves in the
// place of a value (toolkitexport.Withheld) with the values of the one saved
// toolkit they come from. The address and the headers are matched together,
// so a value is sent to the address it was saved for and to no other. With no
// match it writes the answer and returns false; a mark is never sent.
func (h *Handler) resolveMCPSyncMarks(w http.ResponseWriter, r *http.Request, toolkitType string, address *string, headers *map[string]string) bool {
	marked := toolkitexport.IsWithheld(*address)
	for _, value := range *headers {
		marked = marked || toolkitexport.IsWithheld(value)
	}
	if !marked {
		return true
	}
	projectID, validProject := objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
	if resolver, ok := h.toolkitSettings.(MCPConnectionResolver); ok && validProject {
		resolvedAddress, resolvedHeaders, found, err := resolver.ResolveMCPConnection(r.Context(), projectID, toolkitType, *address, *headers)
		if err == nil && found {
			*address, *headers = resolvedAddress, resolvedHeaders
			return true
		}
		if err != nil {
			slog.WarnContext(r.Context(), "mcp_sync_tools: the saved connection was not resolved", "project_id", projectID, "err", err)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": false,
		"error":   "The address changed, or the toolkit is not saved. Type the header values and the address again to load the tools.",
	})
	return false
}

// mcpHeaderSecretBound reports whether an MCP toolkit of the project sends
// the sealed secret name in one of its headers to serverURL. Without a pool
// nothing is bound.
func (h *Handler) mcpHeaderSecretBound(ctx context.Context, projectID objectids.ProjectID, serverURL, name string) (bool, error) {
	serverURL = strings.TrimSpace(serverURL)
	if h.pool == nil || serverURL == "" {
		return false, nil
	}
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return false, nil
	}
	var bound bool
	err = h.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT EXISTS (
			SELECT 1 FROM %s.elitea_tools t,
				jsonb_each_text(CASE WHEN jsonb_typeof(t.settings->'headers') = 'object'
					THEN t.settings->'headers' ELSE '{}'::jsonb END) h
			WHERE (t.type = 'mcp' OR t.type LIKE 'mcp\_%%')
				AND btrim(t.settings->>'url') = $1 AND h.value = $2)`, schema),
		serverURL, "{{secret."+name+"}}").Scan(&bound)
	return bound, err
}
