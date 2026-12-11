package securitysignal

import (
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// The excerpt switch turned on (E7.2a) names its project by id as a label;
// another widening kind does not, and an event with no widening kind
// raises nothing.
func TestSinkChangedSignalsNameTheExcerptProject(t *testing.T) {
	e := securityaudit.SecurityEvent{
		ID: "11111111-2222-4333-8444-555555555555", Type: securityaudit.TypeConfigChanged,
		TenantProjectID: 7, PrincipalRef: "user:41",
		ResourceType: "security_signal_project_content", ResourceID: "7",
	}
	if got := DeriveSinkChangedSignals(e); len(got) != 0 {
		t.Fatalf("an unmarked event raised %d signals", len(got))
	}
	securityaudit.MarkSinkWidened(&e, SinkChangeExcerptEnabled)
	got := DeriveSinkChangedSignals(e)
	if len(got) != 1 || got[0].Type != TypeSinkChanged || got[0].ProjectID != 7 || got[0].Actor.UserID != 41 {
		t.Fatalf("signals = %+v", got)
	}
	for _, want := range []string{LabelChange + SinkChangeExcerptEnabled, LabelProject + "7", LabelResource + "security_signal_project_content:7"} {
		if !slices.Contains(got[0].Labels, want) {
			t.Errorf("labels %v lack %s", got[0].Labels, want)
		}
	}
	address := e
	address.Reasons = nil
	securityaudit.MarkSinkWidened(&address, SinkChangeAddressFull)
	for _, l := range DeriveSinkChangedSignals(address)[0].Labels {
		if strings.HasPrefix(l, LabelProject) {
			t.Fatalf("an address_full signal names a project: %v", l)
		}
	}
}
