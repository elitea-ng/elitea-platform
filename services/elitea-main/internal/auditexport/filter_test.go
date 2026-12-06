package auditexport_test

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/ocsf"
)

func signalEvent(typ, category, severity string, project *int64) auditexport.Event {
	return auditexport.Event{
		Source: auditexport.SourceSecuritySignal, EventType: "security_signal." + typ,
		Signal: &auditexport.Signal{Type: typ, Category: category, Severity: severity}, Tenant: auditexport.Tenant{ProjectID: project},
	}
}

func TestFilterAlwaysAdmitsFloorTypes(t *testing.T) {
	project := int64(4)
	floor := signalEvent(securitysignal.TypeControlDisabled, "platform", "high", nil)
	breakGlass := signalEvent(securitysignal.TypeBreakGlassActivated, "access", "critical", nil)
	ordinary := signalEvent("platform.sink_test", "platform", "info", nil)
	other := signalEvent("access.authz_denied", "access", "low", &project)
	for name, f := range map[string]auditexport.Filter{
		"excludes platform":       {Categories: []string{"content"}},
		"minimum above":           {MinSeverity: securitysignal.SeverityCritical},
		"other sources only":      {Sources: []auditexport.Source{auditexport.SourceSecurityAudit}},
		"another project only":    {Projects: []int64{9}},
		"every narrowing at once": {Sources: []auditexport.Source{auditexport.SourceRunStep}, MinSeverity: securitysignal.SeverityCritical, Categories: []string{"content"}, Projects: []int64{9}},
	} {
		if !f.Admits(floor) || !f.Admits(breakGlass) {
			t.Errorf("%s: a floor-type signal was filtered out", name)
		}
		if f.Admits(ordinary) {
			t.Errorf("%s: an ordinary signal passed", name)
		}
	}
	if !(auditexport.Filter{}).Admits(ordinary) || !(auditexport.Filter{}).Admits(other) {
		t.Error("the zero filter refused an event")
	}
	f := auditexport.Filter{Categories: []string{"access"}, MinSeverity: securitysignal.SeverityLow, Projects: []int64{4}}
	if !f.Admits(other) {
		t.Error("a matching signal was refused")
	}
	audit := auditexport.Event{Source: auditexport.SourceSecurityAudit, EventType: "config.changed"}
	if !(auditexport.Filter{MinSeverity: securitysignal.SeverityHigh, Categories: []string{"content"}}).Admits(audit) {
		t.Error("a severity or category filter narrowed an event that has neither")
	}
	if (auditexport.Filter{Sources: []auditexport.Source{auditexport.SourceSecuritySignal}}).Admits(audit) {
		t.Error("a source filter admitted another source")
	}
}

func TestFilterAlwaysAdmitsCheckpoints(t *testing.T) {
	if auditexport.EventTypeCheckpoint != ocsf.CheckpointType {
		t.Fatalf("auditexport.EventTypeCheckpoint %q, ocsf.CheckpointType %q", auditexport.EventTypeCheckpoint, ocsf.CheckpointType)
	}
	cp := auditexport.Event{Source: auditexport.SourceSecurityAudit, EventType: auditexport.EventTypeCheckpoint}
	if !(auditexport.Filter{Sources: []auditexport.Source{auditexport.SourceRunStep}, Projects: []int64{1}}).Admits(cp) {
		t.Fatal("a checkpoint was filtered out")
	}
}
