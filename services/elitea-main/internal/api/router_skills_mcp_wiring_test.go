package api

import (
	"regexp"
	"testing"
)

// Internal MCP must reuse RouterConfig.SkillsRepo (wired with the shared
// object store, including STORAGE_GUID_COPIES) so REST and MCP skill file
// authoring cannot diverge or lose object-store backing.
func TestInternalMCPSkillsReuseTheComposedRESTRepo(t *testing.T) {
	t.Parallel()

	source := readRouterSource(t)
	for description, pattern := range map[string]string{
		"MCP mount receives cfg.SkillsRepo": `mountMCPServerRoutes\([\s\S]*cfg\.SkillsRepo,`,
		"MCP handler option":                `v2mcp\.WithInternalSkillsRepo\(skillsRepo\)`,
	} {
		if !regexp.MustCompile(pattern).MatchString(source) {
			t.Errorf("router.go is missing %s; Internal MCP and REST skill storage can diverge", description)
		}
	}
}
