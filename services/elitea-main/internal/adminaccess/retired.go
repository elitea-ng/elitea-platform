package adminaccess

import (
	"slices"
	"sort"
)

// The retired legacy names (ADR-0059 decision 2, stories R4.5 and R4.7;
// issues 2551 and 2553). `runtime.plugins` and `configuration.governance`
// each gated more than ten unrelated subjects. The removal release (the
// sunset, brought forward by the amendment of 2026-12-20) removed both from
// every gate and from the permission table; shared migration 0397 replaced
// every remaining grant with the narrow set listed below.
//
// The names survive here, as strings in a table and nowhere else, for four
// readers:
//
//   - CheckDeprecated refuses a role write that names one (400
//     permission_deprecated) once a restored backup makes the name known; on
//     a clean database a write that names one is refused as an unknown
//     permission;
//   - the report of roles that still hold one (admin/legacy_permissions.go),
//     which is empty after the migration and lists a role a restored backup
//     brought back;
//   - the posture check of the same finding;
//   - the tests that hold the SQL of the migration to this table.
//
// The table is the whole narrowing relation as it stood at the removal: the
// registry rows no longer name a retired name in Narrows. A name is retired
// only by adding it here; nothing may gate on one. The ratchet test of
// internal/api counts every other source site that names one and holds the
// count at zero. The detection of the sunset check
// (scripts/ci/check-sunset.mjs) looks for the removed constants, which no
// longer exist.
var retiredNames = map[string][]string{
	"configuration.governance": {
		AgentsGovernanceManage, AgentsGovernanceView,
		LLMAlertsManage, LLMCatalogueManage, LLMCatalogueView,
		LLMGuardrailsManage, LLMPolicyManage, LLMPolicyView, LLMUsageView,
	},
	"runtime.plugins": {
		AgentsGovernanceManage, AgentsGovernanceView, EntitlementsExportManage,
		IdentitySSOSettingsManage, IdentitySSOView, LLMGuardrailsManage,
		LLMPolicyManage, LLMPolicyView, MCPCatalogueManage,
		PlatformConfigManage, PlatformConfigView, PlatformEmailManage,
		PlatformMaintenanceManage, PlatformOperationsManage, PlatformOperationsView,
	},
}

// LegacyNames returns the retired legacy permission names, sorted.
func LegacyNames() []string {
	names := make([]string, 0, len(retiredNames))
	for name := range retiredNames {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// IsLegacy reports whether name is a retired legacy permission name.
func IsLegacy(name string) bool {
	_, ok := retiredNames[name]
	return ok
}

// LegacyReplacement is the full narrow set that replaced the retired name
// legacy: every permission that narrowed it when it was removed. The answer
// is sorted and is the set shared migration 0397 writes; nil for a name that
// is not a retired name. A caller must not modify it.
func LegacyReplacement(legacy string) []string {
	set, ok := retiredNames[legacy]
	if !ok {
		return nil
	}
	return slices.Clone(set)
}
