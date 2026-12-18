package eliteacore

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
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
	ReadMCPHeaderSecret(ctx context.Context, projectID int64, name string) (value string, found bool, err error)
}

// WithMCPHeaderSecrets wires the project vault reader of Load Tools. Left
// unwired, a header that names a reference is refused with a sentence, never
// sent as the literal placeholder.
func WithMCPHeaderSecrets(reader MCPHeaderSecretReader) Option {
	return func(handler *Handler) { handler.mcpHeaderSecrets = reader }
}

// errMCPHeaderSecretMissing is a reference the project vault does not hold.
var errMCPHeaderSecretMissing = errors.New("the project holds no such secret")

// resolveMCPSyncHeaders replaces the `{{secret.NAME}}` references in the
// headers a Load Tools request sends with the project's secrets, as a run
// resolves the saved toolkit's (#4088). Before, the placeholder went to the
// server as typed and the server answered 401. On a failure it writes the
// answer and returns false. No value is logged or returned.
func (h *Handler) resolveMCPSyncHeaders(w http.ResponseWriter, r *http.Request, projectParam string, headers map[string]string) (map[string]string, bool) {
	if !mcpregistry.HeaderSecretReferences(headers) {
		return headers, true
	}
	projectID, validProject := parsePositiveID(projectParam)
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
	ctx := r.Context()
	resolved, err := mcpregistry.ResolveHeaderSecrets(headers, func(name string) (string, error) {
		value, found, err := h.mcpHeaderSecrets.ReadMCPHeaderSecret(ctx, projectID, name)
		if err != nil {
			return "", err
		}
		if !found {
			return "", errMCPHeaderSecretMissing
		}
		return value, nil
	})
	if err == nil {
		return resolved, true
	}
	var named *mcpregistry.HeaderSecretError
	if errors.As(err, &named) && errors.Is(err, errMCPHeaderSecretMissing) {
		// The caller's own typing: the answer names the header and the
		// secret it asked for, as the form shows `error` as it is.
		writeJSON(w, http.StatusOK, map[string]any{
			"success": false,
			"error":   "The header " + named.Header + " names the secret " + named.Secret + ", which this project does not hold.",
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
