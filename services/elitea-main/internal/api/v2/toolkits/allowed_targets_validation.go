package toolkits

import (
	"log/slog"
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkittargets"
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
