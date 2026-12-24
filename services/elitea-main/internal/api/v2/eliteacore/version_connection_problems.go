package eliteacore

// version_connection_problems.go answers the connection check of an inbound
// webhook (ADR-0069 decision 13, issue 4552): can this version run for this
// owner with nobody there to sign in?
//
// It reuses the two things the version validator reads (version_toolkit_errors.go):
// the toolkits attached to the version and the credential check of the toolkit
// page, with the OWNER as the person a private credential resolves for. It adds
// one more, which the validator does not say: an MCP toolkit that needs a person
// to sign in. A webhook run has no browser, so such a toolkit could never get
// past its sign-in, and the webhook is refused before it exists.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// The reasons a connection is not ready for a run without a person.
const (
	ConnectionNotResolved  = "not_resolved"
	ConnectionRejected     = "rejected"
	ConnectionSignInNeeded = "sign_in_needed"
)

// ConnectionProblem is one connection of a version that a run without a person
// cannot use. It holds no value of any credential.
type ConnectionProblem struct {
	ToolID      objectids.ToolkitID
	ToolkitType string
	Reason      string
	Message     string
}

const signInNeededMessage = "This toolkit needs a person to sign in, and a webhook run has nobody to do it."

// VersionConnectionProblems checks every connection of a version for its owner.
// An empty answer means all work. The check is bounded as the validator's is
// (version_toolkit_errors.go): a credential past the cap, a check that times
// out and a check this deployment cannot run report nothing, because absence
// of a verdict is not a failure.
func (h *Handler) VersionConnectionProblems(
	ctx context.Context, projectID objectids.ProjectID, versionID objectids.ApplicationVersionID, ownerID int64,
) ([]ConnectionProblem, error) {
	if h == nil || h.pool == nil {
		return nil, errors.New("eliteacore: no database to check the connections with")
	}
	schema, err := tenantschema.QuoteInt(projectID.Int64())
	if err != nil {
		return nil, err
	}
	toolkits, err := h.loadVersionToolkits(ctx, schema, versionID.String())
	if err != nil {
		return nil, fmt.Errorf("read the toolkits of the version: %w", err)
	}
	types := make(map[objectids.ToolkitID]string, len(toolkits))
	problems := make([]ConnectionProblem, 0)
	for _, toolkit := range toolkits {
		types[objectids.ToolkitIDFromInt64(int64(toolkit.id))] = toolkit.toolType
		if isMCPToolkit(toolkit) && mcpNeedsSignIn(toolkit) {
			problems = append(problems, ConnectionProblem{
				ToolID: objectids.ToolkitIDFromInt64(int64(toolkit.id)), ToolkitType: toolkit.toolType,
				Reason: ConnectionSignInNeeded, Message: signInNeededMessage,
			})
		}
	}
	if h.toolkitCredentials == nil || !projectID.Valid() || projectID.Int64() > math.MaxInt32 ||
		ownerID <= 0 || ownerID > math.MaxInt32 {
		return problems, nil
	}
	owner := int32(ownerID)
	for _, entry := range toolkitCredentialErrors(ctx, h.toolkitCredentials, projectID, &owner, toolkits) {
		toolID, ok := toolIDOfError(entry)
		if !ok || alreadyReported(problems, toolID) {
			continue
		}
		reason := ConnectionNotResolved
		if entry["type"] == "connection_error" {
			reason = ConnectionRejected
		}
		message, _ := entry["msg"].(string)
		problems = append(problems, ConnectionProblem{
			ToolID: toolID, ToolkitType: types[toolID], Reason: reason, Message: message,
		})
	}
	return problems, nil
}

// toolIDOfError reads the tool id out of the `loc` of a toolkit error.
func toolIDOfError(entry map[string]any) (objectids.ToolkitID, bool) {
	loc, _ := entry["loc"].([]any)
	if len(loc) < 2 {
		return 0, false
	}
	id, ok := loc[1].(int)
	return objectids.ToolkitIDFromInt64(int64(id)), ok
}

func alreadyReported(problems []ConnectionProblem, toolID objectids.ToolkitID) bool {
	for _, problem := range problems {
		if problem.ToolID == toolID {
			return true
		}
	}
	return false
}

// mcpNeedsSignIn reports whether an MCP toolkit is set up to sign a person in
// with a browser (OAuth). The saved settings name this in the key `oauth` (or a
// key that has it in its name) or in an authorization type; a toolkit that
// holds a static header or token names neither and is not refused.
func mcpNeedsSignIn(toolkit versionToolkit) bool {
	for key, value := range toolkit.settings {
		name := strings.ToLower(key)
		switch {
		case strings.Contains(name, "oauth"):
			if truthySetting(value) {
				return true
			}
		case name == "auth_type" || name == "authorization_type" || name == "auth_method":
			text, _ := value.(string)
			text = strings.ToLower(text)
			if strings.Contains(text, "oauth") || strings.Contains(text, "browser") || strings.Contains(text, "interactive") {
				return true
			}
		}
	}
	return false
}

// truthySetting is a setting that says "on": not absent, not false, not empty.
func truthySetting(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return strings.TrimSpace(typed) != "" && !strings.EqualFold(typed, "false")
	case map[string]any:
		return len(typed) > 0
	case []any:
		return len(typed) > 0
	default:
		return true
	}
}
