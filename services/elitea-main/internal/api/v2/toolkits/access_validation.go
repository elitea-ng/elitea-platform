package toolkits

import (
	"log/slog"
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkitaccess"
)

// settleAccess writes the Access setting that a save leaves out, for a type
// whose toolkits are older than the setting: no value means read and write
// there. A new toolkit starts read only. An existing one keeps the access it
// has, so that a client that does not know the setting neither takes tools away
// nor gives them. stored is nil for a new toolkit.
func settleAccess(toolkitType string, stored, settings map[string]any) {
	if settings == nil || settings[toolkitaccess.SettingKey] != nil ||
		!toolkitaccess.OlderThanTheSetting(toolkitType) {
		return
	}
	settings[toolkitaccess.SettingKey] = toolkitaccess.ReadOnly
	if stored != nil {
		settings[toolkitaccess.SettingKey] = toolkitaccess.Of(toolkitType, stored)
	}
}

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
