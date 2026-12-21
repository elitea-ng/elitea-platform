package entitlements_test

import (
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/entitlements"
)

// retiredCapabilities are what the retired legacy names reported to an access
// review while they existed (ADR-0059 decision 2; removed by story R4.7).
var retiredCapabilities = map[string][]entitlements.Capability{
	"configuration.governance": {entitlements.OverrideCaps},
	"runtime.plugins":          {entitlements.AdministerPlatform},
}

// TestNarrowWritesCarryTheirLegacyCapabilities pins that a narrow write or
// approve permission that replaced a retired legacy name (ADR-0059 decision 2)
// is reported by the entitlement export with at least every capability the
// retired name carried. A role that moved from the broad name to the narrow
// set through the removal migration then shows no less in an access review.
// Reads are exempt: a read of a mapped legacy name was not governance-relevant
// by itself.
func TestNarrowWritesCarryTheirLegacyCapabilities(t *testing.T) {
	t.Parallel()
	checked := 0
	for _, legacy := range adminaccess.LegacyNames() {
		for _, name := range adminaccess.LegacyReplacement(legacy) {
			row, ok := adminaccess.Lookup(name)
			if !ok {
				t.Errorf("%s is in the replacement of %s but is not registered", name, legacy)
				continue
			}
			if row.Class == adminaccess.ClassRead {
				continue
			}
			checked++
			have := entitlements.Capabilities[name]
			for _, capability := range retiredCapabilities[legacy] {
				if !slices.Contains(have, capability) {
					t.Errorf("%s replaces %s, which carried %s, but maps to %v", name, legacy, capability, have)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no narrow write row replaces a retired name; this test checks nothing")
	}
}
