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
			"run, and the pipeline shows why. For JavaScript, TypeScript and Rust the packages they depend on must " +
			"be listed too. Mirror resolves packages only from your mirror registries below (an ecosystem without " +
			"one admits no package); a non-empty package list narrows it further. Runs under the governed " +
			"credential profile always use the allowlist, or the mirror when that is the saved mode. Python " +
			"needs both the Pyodide and the PyPI mirror in mirror mode (one host serves the PyPI index and its " +
			"files); without them no Python Code node runs. " +
			"A save reaches new runs within a few seconds.",
		"order":          7,
		"icon":           "inventory_2",
		"always_visible": true,
		"fields": []map[string]any{
			{"key": platformconfig.KeyCodePackagesMode, "type": "string", "title": "Mode",
				"description": "open (the default), allowlist or mirror.", "section": section,
				"default": string(defaults.Mode),
				"enum": []string{string(platformconfig.CodePackagesOpen), string(platformconfig.CodePackagesAllowlist),
					string(platformconfig.CodePackagesMirror)}},
			{"key": platformconfig.KeyCodePackagesAllow, "type": "array", "items": map[string]any{"type": "string"},
				"title": "Allowed Packages",
				"description": fmt.Sprintf("Packages Code nodes may declare in allowlist mode: npm:lodash, "+
					"npm:@types/node, jsr:@std/path, crates:serde or pypi:numpy. Add @ and a version "+
					"(crates:itoa@=1.0.18) to admit only a declaration with exactly that version text; no version "+
					"range is evaluated. Without a version, any declared version is admitted. At most %d.",
					platformconfig.MaxCodePackageEntries),
				"section": section, "default": []any{}, "maxItems": platformconfig.MaxCodePackageEntries},
			codePackageRegistryField(platformconfig.KeyCodePackagesNpmRegistry, "npm Mirror",
				"https://npm.mirror.example/repository/npm/", "registry.npmjs.org"),
			codePackageRegistryField(platformconfig.KeyCodePackagesJsrRegistry, "JSR Mirror",
				"https://jsr.mirror.example/", "jsr.io"),
			codePackageRegistryField(platformconfig.KeyCodePackagesCratesRegistry, "crates Mirror",
				"sparse+https://crates.mirror.example/index/", "crates.io"),
			codePackageRegistryField(platformconfig.KeyCodePackagesPyodideRegistry, "Pyodide Mirror",
				"https://pyodide.mirror.example/pyodide/v0.29.0/full/",
				"the Pyodide package distribution (cdn.jsdelivr.net), set with the PyPI mirror"),
			codePackageRegistryField(platformconfig.KeyCodePackagesPypiRegistry, "PyPI Mirror",
				"https://pypi.mirror.example/simple/",
				"the PyPI simple index (pypi.org), whose wheel files it serves from its own host, set with "+
					"the Pyodide mirror"),
		},
	}
}

// codePackageRegistryField is one mirror registry of mirror mode (#3490,
// #3491).
func codePackageRegistryField(key, title, example, replaces string) map[string]any {
	return map[string]any{
		"key": key, "type": "string", "title": title, "section": platformconfig.SectionCodePackages,
		"default": "",
		"description": fmt.Sprintf("Mirror mode only: the registry that replaces %s during preparation, for "+
			"example %s. A DNS host on port 443, no user name, ending with /, at most %d characters. The "+
			"preparation network policy must admit its addresses (sandboxKubernetes.preparation.registryMode "+
			"mirror, mirrorCidrs).", replaces, example, platformconfig.MaxCodePackageRegistryBytes),
	}
}
