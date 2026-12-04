package repos

import (
	"fmt"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// The override reasons of a section save stay within the audit list bound:
// past maxOverrideReasons the rest is counted in one reason.
func TestOverrideChangeReasonsAreBounded(t *testing.T) {
	var entries []any
	types := []string{"access.authz_denied", "access.authn_failed", "access.escalation_refused"}
	for _, typ := range types {
		entries = append(entries, typ+"=critical")
	}
	reasons := overrideChangeReasons(platformconfig.Values{}, platformconfig.Values{
		platformconfig.KeySecuritySignalsSeverityOverrides: entries,
	})
	if len(reasons) != len(types) || !strings.HasPrefix(reasons[0], "override:critical:") {
		t.Fatalf("reasons = %q", reasons)
	}
	// 30 distinct removed targets (hand-written rows the reader still
	// parses) give 24 reasons and one count of the other 6.
	var prior []any
	for i := range 30 {
		prior = append(prior, fmt.Sprintf("access.fixture_%02d=high", i))
	}
	reasons = overrideChangeReasons(platformconfig.Values{platformconfig.KeySecuritySignalsSeverityOverrides: prior},
		platformconfig.Values{platformconfig.KeySecuritySignalsSeverityOverrides: []any{}})
	if len(reasons) != maxOverrideReasons+1 || reasons[len(reasons)-1] != "override_changes_more:6" {
		t.Fatalf("reasons = %d %q", len(reasons), reasons[len(reasons)-1])
	}
}
