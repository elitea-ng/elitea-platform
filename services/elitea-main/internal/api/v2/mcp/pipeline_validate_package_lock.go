package mcp

import (
	"fmt"
	"sort"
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
	if language, _ := node["language"].(string); language == "rust" {
		if _, declared := node["dependencies"]; !declared {
			report.addError("R_CODE_PACKAGE_LOCK", nodeID, "package_lock", fmt.Sprintf("code node %q: a Rust package_lock requires Cargo dependencies", nodeID), "Add the [dependencies] the lock pins, or remove package_lock.")
			return
		}
	}
	keys := make([]string, 0, len(lock))
	for key := range lock {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !codePackageLockKey(key) {
			report.addError("R_CODE_PACKAGE_LOCK", nodeID, "package_lock", fmt.Sprintf("code node %q: package_lock key %q is not `<name>@<version>` or an https module URL", nodeID, codePackageLockShown(key)), suggestion)
			return
		}
		text, isString := lock[key].(string)
		if !isString {
			report.addError("R_CODE_PACKAGE_LOCK", nodeID, "package_lock", fmt.Sprintf("code node %q: package_lock value of %q is not text", nodeID, key), "Quote the integrity value: a value that looks like a number (all digits, or digits with an e) is read as a number.")
			return
		}
		if !codePackageLockText(text, maxCodePackageLockValueLen) {
			report.addError("R_CODE_PACKAGE_LOCK", nodeID, "package_lock", fmt.Sprintf("code node %q: package_lock value of %q must be 1 to %d characters without spaces", nodeID, key, maxCodePackageLockValueLen), suggestion)
			return
		}
	}
}

// codePackageLockShown bounds a refused key in the report.
func codePackageLockShown(key string) string {
	if len(key) > 80 {
		return key[:80] + "..."
	}
	return key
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
