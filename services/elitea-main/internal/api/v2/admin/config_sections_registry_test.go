package admin

// Every Configuration section declares its console area and its narrow pair
// (ADR-0059 R0.5), and every name it declares is a row of the permission
// table of internal/adminaccess.

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// pointerReadHalves are sections whose read half is the permission of the
// page the section points at rather than a name that narrows the legacy
// path, each with the reason.
var pointerReadHalves = map[string]string{
	"service_descriptors": "a fieldless pointer to /admin/app/service-descriptors, whose listing is gated on " +
		"runtime.airun.serviceproviders; configuration.service_descriptors is granted by no migration, so " +
		"without this every administrator would lose the pointer from the filtered list",
	"llm_proxy": "a fieldless pointer to the gateway editor, whose routes open on llm.catalogue.view and the " +
		"other llm.* names; with platform.config.view an LLM manager would never see the editor (R0.16)",
}

// sectionAccessProblems answers what is wrong with one section's
// declaration, or nothing.
func sectionAccessProblems(section configSection) []string {
	var problems []string
	access := section.access
	if !slices.Contains(adminaccess.Areas(), access.Area) {
		problems = append(problems, fmt.Sprintf("declares no console area (got %q)", access.Area))
	}
	if access.Read == "" || access.Write == "" {
		return append(problems, fmt.Sprintf("declares no permission pair (read %q, write %q)", access.Read, access.Write))
	}
	for half, name := range map[string]string{"read": access.Read, "write": access.Write} {
		row, ok := adminaccess.Lookup(name)
		if !ok {
			problems = append(problems, fmt.Sprintf("names %s permission %q, which the registry does not have", half, name))
			continue
		}
		// The narrow name must narrow the section's own required_permission,
		// or be that single permission.
		pointer := half == "read" && pointerReadHalves[section.id] != "" && len(section.fields) == 0
		if name != section.legacyPermission && !pointer {
			if legacy := section.legacyPermission; legacy != "" && !slices.Contains(row.Narrows, legacy) {
				problems = append(problems, fmt.Sprintf("%s permission %q does not narrow %q", half, name, legacy))
			}
		}
	}
	if row, ok := adminaccess.Lookup(access.Write); ok && row.Class != adminaccess.ClassWrite {
		problems = append(problems, fmt.Sprintf("write permission %q is of class %q", access.Write, row.Class))
	}
	if row, ok := adminaccess.Lookup(access.Read); ok && access.Read != access.Write && row.Class != adminaccess.ClassRead {
		problems = append(problems, fmt.Sprintf("read permission %q is of class %q", access.Read, row.Class))
	}
	return problems
}

func TestEverySectionDeclaresAnAreaAndARegisteredPair(t *testing.T) {
	t.Parallel()

	t.Run("fixtures", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			section configSection
			want    string
		}{
			"no area": {
				configSection{access: sectionAccess{Read: adminaccess.PlatformConfigView, Write: adminaccess.PlatformConfigManage}},
				"declares no console area",
			},
			"no pair": {
				configSection{access: sectionAccess{Area: adminaccess.AreaPlatform}},
				"declares no permission pair",
			},
			"half a pair": {
				configSection{access: sectionAccess{Area: adminaccess.AreaPlatform, Read: adminaccess.PlatformConfigView}},
				"declares no permission pair",
			},
			"unregistered": {
				configSection{access: narrowAccess(adminaccess.AreaPlatform, adminaccess.PlatformConfigView, "fixture.not.registered")},
				`names write permission "fixture.not.registered", which the registry does not have`,
			},
			"does not narrow the required permission": {
				configSection{legacyPermission: adminaccess.ConfigurationBranding, access: platformConfigAccess(adminaccess.AreaPlatform)},
				`does not narrow "configuration.branding"`,
			},
			"read name as the write half": {
				configSection{access: narrowAccess(adminaccess.AreaPlatform, adminaccess.PlatformConfigView, adminaccess.PlatformConfigView)},
				"is of class",
			},
		} {
			problems := sectionAccessProblems(tc.section)
			if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.want) }) {
				t.Errorf("%s: got %q, want a problem containing %q", name, problems, tc.want)
			}
		}
	})

	t.Run("sections", func(t *testing.T) {
		t.Parallel()
		sections := configurationSections()
		if len(sections) < 40 {
			t.Fatalf("read %d sections; the list was not found", len(sections))
		}
		for _, section := range sections {
			for _, problem := range sectionAccessProblems(section) {
				t.Errorf("section %s %s", section.id, problem)
			}
			if adminaccess.IsLegacy(section.legacyPermission) {
				t.Errorf("section %s requires the retired name %q", section.id, section.legacyPermission)
			}
			if section.legacyPermission != "" {
				if _, ok := adminaccess.Lookup(section.legacyPermission); !ok {
					t.Errorf("section %s requires %q, which the registry does not have", section.id, section.legacyPermission)
				}
			}
		}
	})
}

// The route gate admits every narrow name a section declares, and nothing
// else: the retired runtime.plugins and configuration.governance are refused
// at the route.
func TestTheRouteGateIsComputedFromTheSections(t *testing.T) {
	t.Parallel()
	admitted := configurationRoutePermissions()
	var want []string
	for _, section := range configurationSections() {
		want = append(want, section.access.Read, section.access.Write)
	}
	for _, name := range want {
		if !slices.Contains(admitted, name) {
			t.Errorf("the route gate does not admit %q", name)
		}
	}
	for _, name := range admitted {
		if !slices.Contains(want, name) {
			t.Errorf("the route gate admits %q, which no section declares", name)
		}
	}
	if slices.Contains(admitted, "") {
		t.Error("the route gate admits the empty name")
	}
	// A section that forgot its `access`, or declared half of it, has no
	// narrow path: it admits nobody.
	for _, incomplete := range []sectionAccess{
		{},
		{Read: adminaccess.PlatformConfigView, Write: adminaccess.PlatformConfigManage},
		{Area: adminaccess.AreaPlatform, Read: adminaccess.PlatformConfigView},
	} {
		if got := incomplete.narrowPermissions(false); got != nil {
			t.Errorf("%+v admits %q on the narrow path, want nothing", incomplete, got)
		}
	}
	// entitlements.export is admitted since #3026: it is the read half of the
	// entitlement_export section, whose save takes entitlements.export.manage.
	for _, refused := range []string{"runtime.plugins", "configuration.governance"} {
		if slices.Contains(admitted, refused) {
			t.Errorf("the route gate admits the retired name %q", refused)
		}
	}
}

// ownPairAgentSections are the sections of the agent governance area that
// declare a narrower pair than agents.governance.view/manage.
var ownPairAgentSections = map[string]struct{}{
	"mcp_configuration": {}, "agent_publishing": {}, "skill_publishing": {}, "mcp_servers": {}, "web_search": {},
}

// The mapping of ADR-0059 decision 2, section by section where the decision
// names one.
func TestSectionPairsFollowDecisionTwo(t *testing.T) {
	t.Parallel()
	agentGovernance := 0
	want := map[string][2]string{
		"guardrails":      {adminaccess.LLMPolicyView, adminaccess.LLMGuardrailsManage},
		"circuit_breaker": {adminaccess.LLMPolicyView, adminaccess.LLMPolicyManage},
		"email":           {adminaccess.PlatformEmailManage, adminaccess.PlatformEmailManage},
		"maintenance":     {adminaccess.PlatformMaintenanceManage, adminaccess.PlatformMaintenanceManage},
		"auth":            {adminaccess.IdentitySSOView, adminaccess.IdentitySSOSettingsManage},
		// A write permission saves it, not the export read (#3026).
		"entitlement_export": {adminaccess.EntitlementsExport, adminaccess.EntitlementsExportManage},
		"analytics":          {adminaccess.PlatformConfigView, adminaccess.PlatformConfigManage},
		// The read half is the pointer's page (pointerReadHalves).
		"llm_proxy":      {adminaccess.LLMCatalogueView, adminaccess.PlatformConfigManage},
		"branding":       {adminaccess.ConfigurationBranding, adminaccess.ConfigurationBranding},
		"native_clients": {adminaccess.ConfigurationNativeClients, adminaccess.ConfigurationNativeClients},
		"microsoft_apps": {adminaccess.ConfigurationMicrosoftApps, adminaccess.ConfigurationMicrosoftApps},
		// The read half is the pointer's page (pointerReadHalves).
		"service_descriptors": {adminaccess.RuntimeAirunServiceProviders, adminaccess.ConfigurationServiceDescriptors},
	}
	for _, section := range configurationSections() {
		if pair, ok := want[section.id]; ok {
			if got := [2]string{section.access.Read, section.access.Write}; got != pair {
				t.Errorf("section %s declares %v, want %v", section.id, got, pair)
			}
			delete(want, section.id)
		}
		// The agent governance sections declare the pair of R0.15, except the
		// five of the area that keep a narrower pair of their own.
		if section.access.Area == adminaccess.AreaAgentsGovernance {
			if _, own := ownPairAgentSections[section.id]; own {
				continue
			}
			got := [2]string{section.access.Read, section.access.Write}
			if want := [2]string{adminaccess.AgentsGovernanceView, adminaccess.AgentsGovernanceManage}; got != want {
				t.Errorf("agent governance section %s declares %v, want %v (R0.15)", section.id, got, want)
			}
			agentGovernance++
		}
	}
	for id := range want {
		t.Errorf("section %s is not in the list", id)
	}
	// The 15 of R0.15 and code_packages (#2969), which never named a legacy
	// permission and takes the pair alone, and agent_monitoring (ADR-0040
	// Amendment 1).
	if agentGovernance != 17 {
		t.Errorf("%d agent governance sections declare the pair, want 17", agentGovernance)
	}
}

// The schema list serves the declaration as `access`, beside the
// `required_permission` the web still reads (none of them a retired name).
func TestTheSchemaListServesTheAccessDeclaration(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(configSections())
	if err != nil {
		t.Fatal(err)
	}
	var sections []struct {
		ID                 string         `json:"id"`
		RequiredPermission string         `json:"required_permission"`
		Access             map[string]any `json:"access"`
	}
	if err := json.Unmarshal(encoded, &sections); err != nil {
		t.Fatal(err)
	}
	for _, section := range sections {
		if adminaccess.IsLegacy(section.RequiredPermission) {
			t.Errorf("section %s serves the retired required_permission %q", section.ID, section.RequiredPermission)
		}
		if section.ID != "guardrails" && section.ID != "maintenance" {
			continue
		}
		if section.Access["area"] == nil || section.Access["write_permission"] == nil {
			t.Errorf("section %s serves access %v", section.ID, section.Access)
		}
		if section.ID == "maintenance" && section.RequiredPermission != "" {
			t.Errorf("maintenance serves required_permission %q, want none: its pair is the whole gate", section.RequiredPermission)
		}
	}
}

// TestEverySectionIsOnExactlyOnePage: a section is on Configuration (no `page`)
// or on the Agent policies page, never both and never a page the client does
// not know, and an Agent policies section names a group the page has a heading
// for (#4201). Placement never changes who may read a section: that stays the
// section's own `access`, which the test above holds to the registry.
func TestEverySectionIsOnExactlyOnePage(t *testing.T) {
	t.Parallel()
	groups := []string{policyGroupLimits, policyGroupApprovals, policyGroupContent, policyGroupRuntime}
	seen := map[string]bool{}
	for _, raw := range configSections() {
		id, _ := raw["id"].(string)
		if seen[id] {
			t.Errorf("section %q is declared twice", id)
		}
		seen[id] = true
		page, hasPage := raw["page"].(string)
		group, hasGroup := raw["group"].(string)
		switch {
		case !hasPage && hasGroup:
			t.Errorf("section %q declares group %q but no page", id, group)
		case !hasPage:
			// Configuration, by omission.
		case page != configPageAgentPolicies:
			t.Errorf("section %q declares unknown page %q", id, page)
		case !slices.Contains(groups, group):
			t.Errorf("agent policy section %q declares unknown group %q", id, group)
		}
	}
	for id := range agentPolicyGroups {
		if !seen[id] {
			t.Errorf("agentPolicyGroups places %q, which is not a section", id)
		}
	}
}
