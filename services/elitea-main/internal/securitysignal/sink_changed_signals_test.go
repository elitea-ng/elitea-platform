package securitysignal

import (
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// The excerpt switch turned on (E7.2a) names its project by id as a label;
// another widening kind does not, and an event with no widening kind
// raises nothing.
func TestSinkChangedSignalsNameTheExcerptProject(t *testing.T) {
	e := securityaudit.SecurityEvent{
		ID: "11111111-2222-4333-8444-555555555555", Type: securityaudit.TypeConfigChanged,
		GUIDChain: true, ProjectGUID: testProjectGUID(7), PrincipalRef: "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000041",
		ResourceType: "security_signal_project_content", ResourceID: testProjectGUID(7).String(),
	}
	if got := DeriveSinkChangedSignals(e); len(got) != 0 {
		t.Fatalf("an unmarked event raised %d signals", len(got))
	}
	securityaudit.MarkSinkWidened(&e, SinkChangeExcerptEnabled)
	got := DeriveSinkChangedSignals(e)
	if len(got) != 1 || got[0].Type != TypeSinkChanged || got[0].ProjectID != objectids.ProjectIDFromTestNumber(uint64(7)) || got[0].Actor.UserID != objectids.UserIDFromTestNumber(41) {
		t.Fatalf("signals = %+v", got)
	}
	for _, want := range []string{LabelChange + SinkChangeExcerptEnabled, LabelProject + testProjectGUID(7).String(), LabelResource + "security_signal_project_content:" + testProjectGUID(7).String()} {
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

// A project export sink's change (E4.13a) names its project on both the
// widening and the narrowing signal, both in the platform partition.
func TestProjectSinkChangeSignalsNameTheProject(t *testing.T) {
	e := securityaudit.SecurityEvent{
		ID: "11111111-2222-4333-8444-666666666666", Type: securityaudit.TypeConfigChanged,
		GUIDChain: true, ProjectGUID: testProjectGUID(9), PrincipalRef: "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000041",
		ResourceType: ResourceTypeExportSink, ResourceID: "0b9c7d2e-4f1a-4c55-9d1e-2f6a8e3b7c11",
	}
	securityaudit.MarkSinkWidened(&e, "sink_created")
	securityaudit.MarkControlDisabled(&e, ChangeSinkDisabled)
	widened := DeriveSinkChangedSignals(e)
	narrowed := DeriveControlDisabledSignals(e)
	if len(widened) != 1 || len(narrowed) != 1 {
		t.Fatalf("%d sink_changed, %d control_disabled", len(widened), len(narrowed))
	}
	for _, in := range []Input{widened[0], narrowed[0]} {
		if !slices.Contains(in.Labels, LabelProject+testProjectGUID(9).String()) {
			t.Errorf("%s labels %v lack the project", in.Type, in.Labels)
		}
	}
	// An administrator sink's (no tenant) names none.
	e = e.OnPlatform()
	for _, in := range append(DeriveSinkChangedSignals(e), DeriveControlDisabledSignals(e)...) {
		for _, l := range in.Labels {
			if strings.HasPrefix(l, LabelProject) {
				t.Fatalf("an administrator sink's %s names a project: %v", in.Type, l)
			}
		}
	}
}
