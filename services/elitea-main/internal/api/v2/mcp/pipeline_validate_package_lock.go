package mcp

import (
	"fmt"
	"strings"
)

// The Code node author lock bounds (#3493), the same as the worker's
// (services/elitea-worker-rust/src/sandbox/preparation.rs author_lock_shape).
const (
	maxCodePackageLockEntries  = 2048
	maxCodePackageLockKeyBytes = 512
	maxCodePackageLockValueLen = 256
)

// validateCodePackageLock checks the optional `package_lock` of a Code node:
// a mapping of a resolved package (`<name>@<version>`, or an `https://`
// module URL) to its expected integrity text. Preparation fails when a
// resolved package differs from it; this check only bounds the shape.
func validateCodePackageLock(nodeID string, node map[string]any, report *PipelineValidationReport) {
	raw, present := node["package_lock"]
	if !present {
		return
	}
	const suggestion = "Use a mapping of 1 to 2048 entries: `<name>@<version>` (or an https module URL) to its integrity value, e.g. `is-number@7.0.0: sha512-...`."
	lock, ok := raw.(map[string]any)
	if !ok || len(lock) == 0 || len(lock) > maxCodePackageLockEntries {
		report.addError("R_CODE_PACKAGE_LOCK", nodeID, "package_lock", fmt.Sprintf("code node %q: package_lock must be a mapping of 1 to %d entries", nodeID, maxCodePackageLockEntries), suggestion)
		return
	}
	for key, value := range lock {
		text, isString := value.(string)
		if !codePackageLockKey(key) || !isString || !codePackageLockText(text, maxCodePackageLockValueLen) {
			report.addError("R_CODE_PACKAGE_LOCK", nodeID, "package_lock", fmt.Sprintf("code node %q: package_lock has an invalid entry", nodeID), suggestion)
			return
		}
	}
}

func codePackageLockKey(key string) bool {
	if !codePackageLockText(key, maxCodePackageLockKeyBytes) {
		return false
	}
	return strings.HasPrefix(key, "https://") || strings.Contains(key[1:], "@")
}

// codePackageLockText is 1 to maximum printable ASCII bytes without spaces.
func codePackageLockText(text string, maximum int) bool {
	if text == "" || len(text) > maximum {
		return false
	}
	for i := 0; i < len(text); i++ {
		if text[i] <= ' ' || text[i] > '~' {
			return false
		}
	}
	return true
}
