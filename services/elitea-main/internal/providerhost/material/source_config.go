package material

import (
	"encoding/json"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// MergeSourceConfig applies the invoking toolkit's per-source configuration.
//
// PRECEDENCE IS LEGACY'S, both halves of it: the patterns in `source_configs`
// WIN over the caller's (`source_config.get("file_patterns") or
// file_patterns`), and the caller's branch wins over the stored one
// (`if source_config.get("branch") and not branch`).
func MergeSourceConfig(
	source, ownerSettings map[string]any,
	tool map[string]json.RawMessage,
	sourceID objectids.ToolkitID,
) {
	stored := ObjectOf(
		ObjectOf(ownerSettings["source_configs"])[sourceID.String()])
	for _, key := range []string{"file_patterns", "exclude_patterns"} {
		if value := Text(stored[key]); value != "" {
			source[key] = value
		} else if value := String(tool, key); value != "" {
			source[key] = value
		}
	}
	branch := String(tool, "branch")
	if branch == "" {
		branch = Text(stored["branch"])
	}
	if branch != "" {
		source["branch"] = branch
		source["active_branch"] = branch
	}
}
