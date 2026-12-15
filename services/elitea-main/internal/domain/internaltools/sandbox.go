// Package internaltools holds the rules about which built-in tools an agent
// version may name in meta.internal_tools.
package internaltools

import (
	"strings"
	"sync/atomic"
)

// SandboxTool is the stored name of the Code sandbox switch (its old name,
// from before the sandbox served more than Python).
const SandboxTool = "pyodide"

// metaKey is the version meta key that lists the enabled built-in tools.
const metaKey = "internal_tools"

// sandboxUnavailable is set once at boot from the deployment's capabilities.
// The zero value is "available": a process that never stated its sandbox
// (a test, a tool) keeps every name, the same permissive default the
// runtime_capabilities endpoint applies to an unnamed worker.
var sandboxUnavailable atomic.Bool

// SandboxLanguages keeps the languages the Code node supports, lower-cased,
// without blanks or duplicates, in the order given. Anything else is a typo
// that must not switch the sandbox on.
func SandboxLanguages(languages []string) []string {
	seen := make(map[string]bool, len(languages))
	kept := make([]string, 0, len(languages))
	for _, language := range languages {
		language = strings.ToLower(strings.TrimSpace(language))
		switch language {
		case "python", "javascript", "typescript", "rust":
		default:
			continue
		}
		if seen[language] {
			continue
		}
		seen[language] = true
		kept = append(kept, language)
	}
	return kept
}

// SandboxAvailable reports whether the deployment serves the Code sandbox:
// only the Rust worker serves it, and only when the sandbox names a language.
// An unstated worker is permissive, as in the capabilities endpoint.
func SandboxAvailable(workerImplementation string, languages []string) bool {
	if workerImplementation != "rust" {
		return true
	}
	return len(SandboxLanguages(languages)) > 0
}

// SetSandboxAvailable records, at boot, whether the deployment serves the
// Code sandbox.
func SetSandboxAvailable(available bool) { sandboxUnavailable.Store(!available) }

// SandboxServed reports whether the deployment serves the Code sandbox, as
// SetSandboxAvailable recorded it at boot. A process that never stated it
// reports true.
func SandboxServed() bool { return !sandboxUnavailable.Load() }

// DropUnavailable removes the Code sandbox name from meta.internal_tools when
// the deployment has no sandbox, and reports whether it changed anything. The
// editor already refuses to turn the switch on; this is the server's own
// answer, for a save, a Builder write or an import that did not come from it.
// A meta without the key, or with a list of another shape, is left alone.
func DropUnavailable(meta map[string]any) bool {
	if !sandboxUnavailable.Load() {
		return false
	}
	switch tools := meta[metaKey].(type) {
	case []any:
		kept := make([]any, 0, len(tools))
		for _, tool := range tools {
			if name, ok := tool.(string); ok && name == SandboxTool {
				continue
			}
			kept = append(kept, tool)
		}
		if len(kept) == len(tools) {
			return false
		}
		meta[metaKey] = kept
		return true
	case []string:
		kept := make([]string, 0, len(tools))
		for _, name := range tools {
			if name != SandboxTool {
				kept = append(kept, name)
			}
		}
		if len(kept) == len(tools) {
			return false
		}
		meta[metaKey] = kept
		return true
	}
	return false
}

// StripSQL wraps a jsonb meta SQL expression so the Code sandbox name is
// removed from its internal_tools list when the deployment has no sandbox, for
// the writes that copy or merge a stored meta in SQL (a save's meta merge, a
// publish, an embedded clone, a Marketplace install or update). With a
// sandbox it returns the expression as it is. The expression is repeated, so
// it must be side-effect free.
func StripSQL(metaExpr string) string {
	if !sandboxUnavailable.Load() {
		return metaExpr
	}
	return "(CASE WHEN jsonb_typeof((" + metaExpr + ") -> '" + metaKey + "') = 'array' THEN jsonb_set((" + metaExpr +
		"), '{" + metaKey + "}', COALESCE((SELECT jsonb_agg(tool) FROM jsonb_array_elements((" + metaExpr + ") -> '" + metaKey +
		"') AS tool WHERE tool <> to_jsonb('" + SandboxTool + "'::text)), '[]'::jsonb)) ELSE (" + metaExpr + ") END)"
}
