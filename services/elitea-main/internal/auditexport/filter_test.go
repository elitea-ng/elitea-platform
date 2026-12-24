package auditexport_test

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/ocsf"
)

func signalEvent(typ, category, severity string, project *objectids.ProjectID) auditexport.Event {
	return auditexport.Event{
		Source: auditexport.SourceSecuritySignal, EventType: "security_signal." + typ,
		Signal: &auditexport.Signal{Type: typ, Category: category, Severity: severity}, Tenant: auditexport.Tenant{ProjectID: project},
	}
}

func TestFilterAlwaysAdmitsFloorTypes(t *testing.T) {
	project := objectids.ProjectIDFromTestNumber(4)
	floor := signalEvent(securitysignal.TypeControlDisabled, "platform", "high", nil)
	breakGlass := signalEvent(securitysignal.TypeBreakGlassActivated, "access", "critical", nil)
	ordinary := signalEvent("platform.sink_test", "platform", "info", nil)
	other := signalEvent("access.authz_denied", "access", "low", &project)
	for name, f := range map[string]auditexport.Filter{
		"excludes platform":       {Categories: []string{"content"}},
		"minimum above":           {MinSeverity: securitysignal.SeverityCritical},
		"other sources only":      {Sources: []auditexport.Source{auditexport.SourceSecurityAudit}},
		"another project only":    {Projects: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(9)}},
		"every narrowing at once": {Sources: []auditexport.Source{auditexport.SourceRunStep}, MinSeverity: securitysignal.SeverityCritical, Categories: []string{"content"}, Projects: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(9)}},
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
	f := auditexport.Filter{Categories: []string{"access"}, MinSeverity: securitysignal.SeverityLow, Projects: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(4)}}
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
	if !(auditexport.Filter{Sources: []auditexport.Source{auditexport.SourceRunStep}, Projects: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(1)}}).Admits(cp) {
		t.Fatal("a checkpoint was filtered out")
	}
}

// A default sink (the persisted defaults, E4.1b) receives no info signal,
// and resource.rate_limited and sandbox.resource_kill only when named in
// its explicit types.
func TestPersistedDefaultFilter(t *testing.T) {
	stored := auditexport.DefaultStoredFilter()
	if err := auditexport.CheckFilter(&stored); err != nil {
		t.Fatal(err)
	}
	def := auditexport.FilterOf(stored)
	project := objectids.ProjectIDFromTestNumber(3)
	cases := []struct {
		name  string
		event auditexport.Event
		want  bool
	}{
		{"an info signal", signalEvent("access.authz_denied", "access", "info", &project), false},
		{"a low signal", signalEvent("access.authz_denied", "access", "low", &project), true},
		{"a high signal", signalEvent("content.prompt_injection", "content", "high", nil), true},
		{"rate limited, even high", signalEvent("resource.rate_limited", "resource", "high", &project), false},
		{"resource kill", signalEvent("sandbox.resource_kill", "sandbox", "medium", &project), false},
		{"a floor type at info", signalEvent(securitysignal.TypeSinkChanged, "platform", "info", nil), true},
		{"the sink test, not a floor type", signalEvent("platform.sink_test", "platform", "info", nil), false},
		{"an admin audit event", auditexport.Event{Source: auditexport.SourceAdminAudit, EventType: "api"}, true},
	}
	for _, c := range cases {
		if got := def.Admits(c.event); got != c.want {
			t.Errorf("%s: Admits = %v, want %v", c.name, got, c.want)
		}
	}
	optIn := stored
	optIn.Types = []string{"resource.rate_limited", "sandbox.resource_kill"}
	f := auditexport.FilterOf(optIn)
	for _, typ := range auditexport.OptInSignalTypes {
		if !f.Admits(signalEvent(typ, "resource", "info", &project)) {
			t.Errorf("%s named in types was refused (types admit whatever the minimum severity says)", typ)
		}
	}
	if (auditexport.Filter{}).Admits(signalEvent("resource.rate_limited", "resource", "info", nil)) != true {
		t.Error("the zero filter (no persisted filter) refused an opt-in type")
	}
}

// Every filter column, alone and together, against every floor type of the
// registry: a floor type always passes, its severity and category
// whatever.
func TestFloorTypesPassEveryPersistedFilter(t *testing.T) {
	narrow := []auditexport.StoredFilter{
		{Sources: []string{"admin_audit"}},
		{MinSeverity: "critical"},
		{Categories: []string{"content"}},
		{Projects: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(99)}},
		{Types: []string{"content.prompt_injection"}},
	}
	// Every combination of the columns above.
	var filters []auditexport.StoredFilter
	for mask := 1; mask < 1<<len(narrow); mask++ {
		var f auditexport.StoredFilter
		for i, n := range narrow {
			if mask&(1<<i) == 0 {
				continue
			}
			if n.Sources != nil {
				f.Sources = n.Sources
			}
			if n.MinSeverity != "" {
				f.MinSeverity = n.MinSeverity
			}
			if n.Categories != nil {
				f.Categories = n.Categories
			}
			if n.Projects != nil {
				f.Projects = n.Projects
			}
			if n.Types != nil {
				f.Types = n.Types
			}
		}
		if err := auditexport.CheckFilter(&f); err != nil {
			t.Fatal(err)
		}
		filters = append(filters, f)
	}
	floors := securitysignal.FloorTypes(securitysignal.Builtin())
	if len(floors) == 0 {
		t.Fatal("the registry holds no floor type")
	}
	project := objectids.ProjectIDFromTestNumber(4)
	for _, typ := range floors {
		for _, p := range []*objectids.ProjectID{nil, &project} {
			e := signalEvent(typ, "platform", "info", p)
			for _, f := range filters {
				if !auditexport.FilterOf(f).Admits(e) {
					t.Fatalf("floor type %s was filtered out by %+v", typ, f)
				}
			}
		}
	}
}

func TestCheckFilterRefusesBadValues(t *testing.T) {
	for name, f := range map[string]auditexport.StoredFilter{
		"severity":      {MinSeverity: "urgent"},
		"source":        {Sources: []string{"approval"}},
		"category":      {Categories: []string{"Content!"}},
		"type":          {Types: []string{"content prompt"}},
		"project":       {Projects: []objectids.ProjectID{objectids.ProjectID{}}},
		"content level": {ContentLevel: "verbatim"},
	} {
		if err := auditexport.CheckFilter(&f); err == nil {
			t.Errorf("%s: a bad value was accepted", name)
		}
	}
	for _, level := range []string{"metadata", "reference", "excerpt"} {
		if err := auditexport.CheckFilter(&auditexport.StoredFilter{ContentLevel: level}); err != nil {
			t.Errorf("content level %s refused: %v", level, err)
		}
	}
	f := auditexport.StoredFilter{Types: []string{"b.x", "a.y", "b.x"}}
	if err := auditexport.CheckFilter(&f); err != nil || f.MinSeverity != "low" || f.ContentLevel != "metadata" || len(f.Types) != 2 || f.Types[0] != "a.y" {
		t.Fatalf("defaults and normalisation: %+v %v", f, err)
	}
}
