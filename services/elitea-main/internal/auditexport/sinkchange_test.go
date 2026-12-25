package auditexport

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// captureAppender keeps the events RaiseSinkChange appends.
type captureAppender struct{ events []securityaudit.SecurityEvent }

func (c *captureAppender) AppendRecord(_ context.Context, _ pgx.Tx, e securityaudit.SecurityEvent) (securityaudit.Record, error) {
	c.events = append(c.events, e)
	return securityaudit.Record{}, nil
}

func baseSink() SinkState {
	on := true
	return SinkState{
		ID: "11111111-1111-1111-1111-111111111111", Name: "siem", Origin: SinkOriginAdministrator, Enabled: true,
		Type: SinkTypeWebhook, Target: "https://siem.example.test/in",
		Filter:         StoredFilter{MinSeverity: "medium", Categories: []string{"access", "content"}, Projects: []objectids.ProjectID{objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.V4FromTestNumber[objectids.ProjectID](2)}, ContentLevel: ContentLevelMetadata},
		SignalsEnabled: &on,
	}
}

// Each edit of the change table raises exactly its kind: one
// platform.sink_changed for a widening, one platform.control_disabled for a
// narrowing, with the label change:<kind>, derived from the one
// config.changed event RaiseSinkChange appends.
func TestRaiseSinkChangeRaisesOneSignalPerKind(t *testing.T) {
	off := false
	edit := func(f func(s *SinkState)) *SinkState {
		s := baseSink()
		f(&s)
		return &s
	}
	base := baseSink()
	cases := []struct {
		name          string
		before, after *SinkState
		want          []string
		signal        string
	}{
		{"create", nil, &base, []string{SinkChangeCreated}, securitysignal.TypeSinkChanged},
		{"enable", edit(func(s *SinkState) { s.Enabled = false }), &base, []string{SinkChangeEnabled}, securitysignal.TypeSinkChanged},
		{"target", &base, edit(func(s *SinkState) { s.Target = "https://other.example.test/in" }), []string{SinkChangeTargetChanged}, securitysignal.TypeSinkChanged},
		{"egress names", &base, edit(func(s *SinkState) { s.Options = map[string]any{OptionEgressAllowlist: []any{"10.0.0.0/8"}} }), []string{SinkChangeTargetChanged}, securitysignal.TypeSinkChanged},
		{"lower severity", &base, edit(func(s *SinkState) { s.Filter.MinSeverity = "low" }), []string{SinkChangeFilterWidened}, securitysignal.TypeSinkChanged},
		{"added category", &base, edit(func(s *SinkState) { s.Filter.Categories = []string{"access", "content", "egress"} }), []string{SinkChangeFilterWidened}, securitysignal.TypeSinkChanged},
		{"all projects", &base, edit(func(s *SinkState) { s.Filter.Projects = nil }), []string{SinkChangeFilterWidened}, securitysignal.TypeSinkChanged},
		{"added source", edit(func(s *SinkState) { s.Filter.Sources = []string{"admin_audit"} }), edit(func(s *SinkState) { s.Filter.Sources = []string{"admin_audit", "run_step"} }), []string{SinkChangeFilterWidened}, securitysignal.TypeSinkChanged},
		{"explicit type", &base, edit(func(s *SinkState) { s.Filter.Types = []string{"resource.rate_limited"} }), []string{SinkChangeFilterWidened}, securitysignal.TypeSinkChanged},
		{"content level", &base, edit(func(s *SinkState) { s.Filter.ContentLevel = ContentLevelReference }), []string{SinkChangeContentLevelRaised}, securitysignal.TypeSinkChanged},
		{"signals on", edit(func(s *SinkState) { s.SignalsEnabled = &off }), &base, []string{SinkChangeSignalsOn}, securitysignal.TypeSinkChanged},
		{"disable", &base, edit(func(s *SinkState) { s.Enabled = false }), []string{securitysignal.ChangeSinkDisabled}, securitysignal.TypeControlDisabled},
		{"delete", &base, nil, []string{securitysignal.ChangeSinkDisabled}, securitysignal.TypeControlDisabled},
		{"higher severity", &base, edit(func(s *SinkState) { s.Filter.MinSeverity = "high" }), []string{securitysignal.ChangeSinkFilterNarrowed}, securitysignal.TypeControlDisabled},
		{"removed category", &base, edit(func(s *SinkState) { s.Filter.Categories = []string{"access"} }), []string{securitysignal.ChangeSinkFilterNarrowed}, securitysignal.TypeControlDisabled},
		{"a project list from all", edit(func(s *SinkState) { s.Filter.Projects = nil }), &base, []string{securitysignal.ChangeSinkFilterNarrowed}, securitysignal.TypeControlDisabled},
		{"removed type", edit(func(s *SinkState) { s.Filter.Types = []string{"resource.rate_limited"} }), &base, []string{securitysignal.ChangeSinkFilterNarrowed}, securitysignal.TypeControlDisabled},
		{"signals off", &base, edit(func(s *SinkState) { s.SignalsEnabled = &off }), []string{securitysignal.ChangeSinkSignalsOff}, securitysignal.TypeControlDisabled},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for _, ch := range ClassifyChange(c.before, c.after) {
				got = append(got, ch.Kind)
			}
			if !slices.Equal(got, c.want) {
				t.Fatalf("ClassifyChange = %v, want %v", got, c.want)
			}
			app := &captureAppender{}
			if _, err := RaiseSinkChange(context.Background(), nil, app, SinkActor{UserID: objectids.UserIDFromTestNumber(7)}, c.before, c.after, true); err != nil {
				t.Fatal(err)
			}
			if len(app.events) != 1 {
				t.Fatalf("%d audit events, want 1", len(app.events))
			}
			signals := securitysignal.DeriveSignals(app.events[0])
			if len(signals) != 1 || signals[0].Type != c.signal || !slices.Contains(signals[0].Labels, securitysignal.LabelChange+c.want[0]) {
				t.Fatalf("signals %+v, want one %s with change %s", signals, c.signal, c.want[0])
			}
			for _, r := range app.events[0].Reasons {
				if strings.Contains(r, "example.test") {
					t.Fatalf("the audit event names the target: %v", app.events[0].Reasons)
				}
			}
		})
	}
}

// A change that both widens and narrows raises both; an unchanged write
// raises nothing and writes nothing.
func TestRaiseSinkChangeMixedAndNone(t *testing.T) {
	before := baseSink()
	after := baseSink()
	after.Filter.MinSeverity = "low"             // widens
	after.Filter.Categories = []string{"access"} // narrows
	app := &captureAppender{}
	changes, err := RaiseSinkChange(context.Background(), nil, app, SinkActor{UserID: objectids.UserIDFromTestNumber(7)}, &before, &after, false)
	if err != nil || len(changes) != 2 {
		t.Fatalf("changes %v, err %v", changes, err)
	}
	var types []string
	for _, in := range securitysignal.DeriveSignals(app.events[0]) {
		types = append(types, in.Type)
	}
	slices.Sort(types)
	if !slices.Equal(types, []string{securitysignal.TypeControlDisabled, securitysignal.TypeSinkChanged}) {
		t.Fatalf("signals %v", types)
	}
	same := baseSink()
	app = &captureAppender{}
	if changes, err := RaiseSinkChange(context.Background(), nil, app, SinkActor{UserID: objectids.UserIDFromTestNumber(7)}, &before, &same, false); err != nil || len(changes) != 0 || len(app.events) != 0 {
		t.Fatalf("an unchanged write: %v %v %d events", changes, err, len(app.events))
	}
}

// Every narrowing kind of the table is a catalogued weakening kind, and
// every widening kind is not.
func TestSinkChangeTableAgreesWithTheWeakeningCatalog(t *testing.T) {
	for _, k := range SinkChangeKinds() {
		if k.Widening() == securitysignal.IsWeakeningKind(k.Kind) {
			t.Errorf("%s: widening %v, weakening kind %v", k.Kind, k.Widening(), securitysignal.IsWeakeningKind(k.Kind))
		}
	}
}
