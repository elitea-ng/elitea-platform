package toolkits

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkittargets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// refuseMalformedAllowedTargets answers 400 for a toolkit of a family that has
// targets (ADR-0044 amendment 2) whose allowed-targets list is not in the form
// of the family, or whose own default repository or project is outside a
// non-empty list. It reports whether it wrote a response.
//
// Both refusals are on the save path for the same reason: the worker reads a
// list it cannot parse as invalid settings and refuses to build the toolkit,
// and a default outside the list would refuse every call that names no target.
// A toolkit with no list is not judged, so every toolkit saved before the list
// existed saves as before.
func (h *Handler) refuseMalformedAllowedTargets(
	w http.ResponseWriter,
	r *http.Request,
	save toolkitSave,
	toolkitType string,
	settings map[string]any,
) bool {
	if !toolkittargets.HasTargets(toolkitType) {
		return false
	}
	list, err := toolkittargets.Parse(toolkitType, settings)
	switch {
	case err != nil:
		slog.WarnContext(r.Context(), "toolkit save refused: the allowed-targets list is not valid",
			save.logAttrs(toolkitType, "invalid_setting", toolkittargets.SettingKey)...)
		writeAllowedTargetsRefusal(w, "the toolkit's allowed_targets setting is not valid",
			"Write each entry in the form this toolkit type asks for.", faults.ToolkitAllowedTargetsInvalid)
	case toolkittargets.DefaultOutside(toolkitType, settings, list):
		slog.WarnContext(r.Context(), "toolkit save refused: the default target is outside the allowed-targets list",
			save.logAttrs(toolkitType, "invalid_setting", toolkittargets.SettingKey)...)
		writeAllowedTargetsRefusal(w, "the toolkit's default target is not in its allowed_targets list",
			"Add the default to the list, or change the default.", faults.ToolkitDefaultTargetOutsideAllowedTargets)
	default:
		return false
	}
	return true
}

func writeAllowedTargetsRefusal(w http.ResponseWriter, message, field string, code faults.Code) {
	writeJSON(w, http.StatusBadRequest, map[string]any{
		"error": message,
		"valid": false,
		"settings_errors": []map[string]any{{
			"loc":  []string{"settings", toolkittargets.SettingKey},
			"msg":  field,
			"type": "value_error",
			"code": string(code),
		}},
	})
}

// RequiredTargetsRefusal judges a toolkit that is about to be saved under the
// toolkit target scope (ADR-0044 amendment 2, A2.3). It answers "" when the
// save may go on, or the sentence of the refusal. A toolkit of a family that
// cannot write, or one that holds a list, is never judged and the setting is
// not read. A setting that cannot be read refuses: nothing is saved on a guess.
// Only a save is judged; a toolkit already stored without a list keeps running.
func (h *Handler) RequiredTargetsRefusal(
	ctx context.Context,
	toolkitType string,
	settings map[string]any,
) (string, bool) {
	if h == nil || !toolkittargets.MissingRequired(toolkitType, settings) {
		return "", false
	}
	scope, err := h.connectors.TargetScope(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "toolkit target scope: read failed; refusing the save", "toolkit_type", toolkitType, "err", err)
		return "the platform setting for allowed targets could not be read, so the toolkit cannot be saved now; try again", true
	}
	if scope != platformconfig.ToolkitTargetScopeRequired {
		return "", false
	}
	return "the platform requires a list of allowed targets for this toolkit type", true
}

// refuseMissingAllowedTargets answers 400 for a save the target scope refuses
// (RequiredTargetsRefusal). It reports whether it wrote a response.
func (h *Handler) refuseMissingAllowedTargets(
	w http.ResponseWriter,
	r *http.Request,
	save toolkitSave,
	toolkitType string,
	settings map[string]any,
) bool {
	message, refused := h.RequiredTargetsRefusal(r.Context(), toolkitType, settings)
	if !refused {
		return false
	}
	slog.WarnContext(r.Context(), "toolkit save refused: the platform requires an allowed-targets list",
		save.logAttrs(toolkitType, "invalid_setting", toolkittargets.SettingKey)...)
	writeAllowedTargetsRefusal(w, message,
		"Add the repositories or projects this toolkit may reach.", faults.ToolkitAllowedTargetsRequired)
	return true
}
