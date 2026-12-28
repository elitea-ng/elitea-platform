package agentexecution

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

// FrozenToolkitUnavailableReasonKey marks a frozen toolkit entry that the
// turn leaves out (#4028). The Rust worker reads it on its frozen tool
// snapshot (agent-runtime toolkits/snapshot.rs): a marked entry is never
// materialized, and the run's notice names the toolkit with the reason.
// Keep the key and its values aligned with that parser.
const FrozenToolkitUnavailableReasonKey = "unavailable_reason"

// FrozenToolkitCredentialUnavailable is the reason for a toolkit whose saved
// credential was deleted or is not shared with the person running the turn:
// the registered fault code, which the worker also reports as the left-out
// toolkit's reason_code.
const FrozenToolkitCredentialUnavailable = string(faults.ToolkitCredentialUnavailable)

// toolkitCredentialUnavailable reports whether a settings-resolution failure
// means only that the credential the toolkit names cannot be used: every
// violation is a configuration that is not found or not usable by the actor.
//
// That is a state the person fixes on the toolkit (select another
// credential), so the turn runs without the toolkit and names it, as v1
// does, instead of refusing every turn of the chat (#4028). Any other
// violation (a malformed reference, a recursion, a sealed secret) still
// refuses the start, and so does a governed run, whose credential admission
// has its own named refusals (ADR-0039).
func toolkitCredentialUnavailable(ctx context.Context, err error) bool {
	if configurationapp.IsGovernedRun(ctx) {
		return false
	}
	var validation *configurationapp.CurrentToolkitSettingsValidationError
	if !errors.As(err, &validation) || len(validation.Violations) == 0 {
		return false
	}
	for _, violation := range validation.Violations {
		switch violation.Code {
		case configurationapp.CurrentToolkitConfigurationNotFoundCode,
			configurationapp.CurrentToolkitConfigurationForbiddenCode:
		default:
			return false
		}
	}
	return true
}

// unavailableToolkitEntry is the frozen entry of a toolkit the turn leaves
// out: its identity and display name only. The settings are emptied, so no
// configuration value, reference or selection reaches the worker or the
// claim-time materializer for it.
func (service *CurrentApplicationToolSnapshotService) unavailableToolkitEntry(
	ctx context.Context,
	request CurrentApplicationVersionFreezeRequest,
	tool map[string]any,
	toolType string,
	toolID objectids.ToolkitID,
	settings map[string]any,
) (map[string]any, error) {
	var storedName *string
	if text, ok := tool["name"].(string); ok {
		storedName = &text
	}
	name, err := service.names.ResolveCurrentAgentToolkitName(
		ctx,
		CurrentAgentToolkitNameRequest{
			ProjectID: request.ProjectID, UserID: request.ActorUserID,
			ToolkitType: toolType, StoredName: storedName, Settings: settings,
		},
	)
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		name = ""
	}
	if strings.TrimSpace(name) == "" && storedName != nil {
		name = strings.TrimSpace(*storedName)
	}
	if name == "" {
		// The id keeps two unnamed toolkits of one type apart on the notice,
		// so the person can tell which one to repair.
		name = toolType + "_" + toolID.String()
	}
	slog.WarnContext(ctx, "agent toolkit credential is unavailable; the toolkit was left out of the turn and is named on its notice",
		"event", "agent_toolkit_skipped",
		"reason_code", FrozenToolkitCredentialUnavailable,
		"toolkit_type", toolType,
		"toolkit_id", toolID.String(),
		"project_id", request.ProjectID)
	entry := map[string]any{
		"id":                              toolID.String(),
		"type":                            toolType,
		"toolkit_name":                    name,
		"settings":                        map[string]any{},
		FrozenToolkitUnavailableReasonKey: FrozenToolkitCredentialUnavailable,
	}
	if storedName != nil {
		entry["name"] = *storedName
	}
	return entry, nil
}
