package admin

import (
	"fmt"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// codePackagesSection is the Code package allowlist (#2969). It is LIVE: Main
// puts it on every agent execution command once saved, and the worker refuses
// a Code node that declares a package the list does not name, before any
// preparation job starts. It sits beside Worker Egress, under the agent
// governance pair only: it names no legacy permission (ADR-0059 decision 2).
func codePackagesSection() map[string]any {
	const section = platformconfig.SectionCodePackages
	defaults := platformconfig.DefaultCodePackageSettings()
	return map[string]any{
		"id":     section,
		"access": agentGovernanceAccess(),
		"title":  "Code Packages",
		"description": "Which third-party packages a Code node may declare. Open admits any package from the public " +
			"registries. Allowlist admits only the packages below; a Code node that declares another one does not " +
			"run, and the pipeline shows why. For JavaScript and TypeScript the packages they depend on must be " +
			"listed too; for Rust only the declared crates are checked. Runs under the governed credential profile " +
			"always use the allowlist. Python Code nodes that import modules do not run under the allowlist yet. " +
			"A save reaches new runs within a few seconds.",
		"order":          7,
		"icon":           "inventory_2",
		"always_visible": true,
		"fields": []map[string]any{
			{"key": platformconfig.KeyCodePackagesMode, "type": "string", "title": "Mode",
				"description": "open (the default) or allowlist.", "section": section,
				"default": string(defaults.Mode),
				"enum":    []string{string(platformconfig.CodePackagesOpen), string(platformconfig.CodePackagesAllowlist)}},
			{"key": platformconfig.KeyCodePackagesAllow, "type": "array", "items": map[string]any{"type": "string"},
				"title": "Allowed Packages",
				"description": fmt.Sprintf("Packages Code nodes may declare in allowlist mode: npm:lodash, "+
					"npm:@types/node, jsr:@std/path, crates:serde or pypi:numpy. Add @ and a version "+
					"(crates:itoa@=1.0.18) to admit only a declaration with exactly that version text; no version "+
					"range is evaluated. Without a version, any declared version is admitted. At most %d.",
					platformconfig.MaxCodePackageEntries),
				"section": section, "default": []any{}, "maxItems": platformconfig.MaxCodePackageEntries},
		},
	}
}
