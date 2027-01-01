package toolkits

import (
	"log/slog"
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkitaccess"
)

// refuseUnknownAccess answers 400 for a toolkit of a type with the Access
// setting whose value is neither read_only nor read_write. It reports whether
// it wrote a response. The worker reads such a value as read only, so a saved
// typo would take the change tools away without a word.
func (h *Handler) refuseUnknownAccess(
	w http.ResponseWriter,
	r *http.Request,
	save toolkitSave,
	toolkitType string,
	settings map[string]any,
) bool {
	if toolkitaccess.Valid(toolkitType, settings) {
		return false
	}
	slog.WarnContext(r.Context(), "toolkit save refused: the access setting is not valid",
		save.logAttrs(toolkitType, "invalid_setting", toolkitaccess.SettingKey)...)
	writeJSON(w, http.StatusBadRequest, map[string]any{
		"error": "the toolkit's access setting is not valid",
		"valid": false,
		"settings_errors": []map[string]any{{
			"loc":  []string{"settings", toolkitaccess.SettingKey},
			"msg":  "Select Read only or Read and write.",
			"type": "value_error",
			"code": string(faults.ToolkitAccessInvalid),
		}},
	})
	return true
}
