package applications

import (
	"context"
	"fmt"
	"net/http"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agenttype"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// checkAgentType refuses a version write whose body names an agent_type the
// runtime cannot run (#3742), with a 400 that names the allowed values. An
// absent or empty value is left to the existing defaults, and a value equal to
// stored (the type the row already has) is allowed so an agent saved with an
// older type stays editable. It answers false when it wrote the refusal.
func checkAgentType(w http.ResponseWriter, body map[string]any, stored string) bool {
	value, ok := body["agent_type"].(string)
	if !ok || value == "" {
		return true
	}
	if normalized, accepted := agenttype.Normalize(value); accepted {
		body["agent_type"] = normalized // `agent` is stored as `openai`
		return true
	}
	if value == stored {
		return true
	}
	apierr.Write(w, apierr.BadRequest(agenttype.Message(value)))
	return false
}

// storedBaseAgentType is the agent_type of an application's base version (else
// its newest), or "" when it cannot be read.
func (h *Handler) storedBaseAgentType(ctx context.Context, projectID, applicationID string) string {
	if h.pool == nil {
		return ""
	}
	schema, ok := tenantSchema(projectID)
	if !ok {
		return ""
	}
	var agentType string
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT agent_type FROM %s.application_versions WHERE application_id = $1
		 ORDER BY (name = 'base') DESC, id DESC LIMIT 1`, schema), applicationID).Scan(&agentType); err != nil {
		return ""
	}
	return agentType
}
