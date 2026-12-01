package adminaccess_test

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// The check covers every entry marked critical, and nothing else, except the
// entries whose elevation value is `sealed` when the caller is a sealed
// session: the sealed session is the elevation itself and cannot sign in
// again with an identity provider (ADR-0059 R4.1, issue 2547).
func TestRecentAuthenticationCoversEveryCriticalEntryExceptSealedOnesForASealedSession(t *testing.T) {
	critical, sealedExempt := 0, 0
	for _, entry := range adminaccess.ActionTable().Entries() {
		isCritical := entry.Danger == adminaccess.DangerCritical
		if got := adminaccess.RecentAuthenticationRequired(entry, false); got != isCritical {
			t.Errorf("%s (danger %q), browser session: required %v, want %v", entry.Key(), entry.Danger, got, isCritical)
		}
		wantSealed := isCritical && entry.Elevation != adminaccess.ElevationSealed
		if got := adminaccess.RecentAuthenticationRequired(entry, true); got != wantSealed {
			t.Errorf("%s (danger %q, elevation %q), sealed session: required %v, want %v",
				entry.Key(), entry.Danger, entry.Elevation, got, wantSealed)
		}
		if isCritical {
			critical++
			if entry.Elevation == adminaccess.ElevationSealed {
				sealedExempt++
			}
		}
	}
	if critical == 0 || sealedExempt == 0 {
		t.Fatalf("the table has %d critical entries, %d of them sealed: the test proves nothing", critical, sealedExempt)
	}
}

// A request that may be one of several entries asks when any of them does.
func TestAnyCriticalOutcomeAsksForARecentSignIn(t *testing.T) {
	shorten := adminaccess.Action{Danger: adminaccess.DangerCritical, Elevation: adminaccess.ElevationDeny}
	lengthen := adminaccess.Action{Elevation: adminaccess.ElevationAllow}
	trust := adminaccess.Action{Danger: adminaccess.DangerCritical, Elevation: adminaccess.ElevationSealed}
	if !adminaccess.AnyRecentAuthenticationRequired([]adminaccess.Action{lengthen, shorten}, false) {
		t.Error("a mixed route did not ask")
	}
	if adminaccess.AnyRecentAuthenticationRequired([]adminaccess.Action{lengthen}, false) {
		t.Error("a harmless entry asked")
	}
	if adminaccess.AnyRecentAuthenticationRequired([]adminaccess.Action{lengthen, trust}, true) {
		t.Error("a sealed session was asked on a sealed entry")
	}
	// The identity provider save: trust (sealed), disable (flag), settings.
	disable := adminaccess.Action{Danger: adminaccess.DangerCritical, Elevation: adminaccess.ElevationFlag}
	if adminaccess.AnyRecentAuthenticationRequired([]adminaccess.Action{disable, lengthen, trust}, true) {
		t.Error("a sealed session was asked on the repair route, which it can never satisfy")
	}
	if !adminaccess.AnyRecentAuthenticationRequired([]adminaccess.Action{disable, lengthen, trust}, false) {
		t.Error("a browser session was not asked on the repair route")
	}
	if !adminaccess.AnyRecentAuthenticationRequired([]adminaccess.Action{disable}, true) {
		t.Error("a sealed session was not asked on a critical entry that is not sealed")
	}
	if !adminaccess.AnyRecentAuthenticationRequired([]adminaccess.Action{trust}, false) {
		t.Error("a browser session was not asked on a sealed entry")
	}
}
