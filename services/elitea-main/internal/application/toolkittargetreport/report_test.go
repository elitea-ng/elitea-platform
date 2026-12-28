package toolkittargetreport

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type fakeSource struct {
	toolkits []Toolkit
	skipped  []string
	capped   bool
	calls    map[Key]Calls
	indexes  map[Key][]Target
	err      error
	callsErr error
	indexErr error
	reads    int
	asked    []Key
}

func (f *fakeSource) Toolkits(context.Context) (ToolkitList, error) {
	return ToolkitList{Toolkits: f.toolkits, SkippedProjects: f.skipped, Capped: f.capped}, f.err
}
func (f *fakeSource) Calls(_ context.Context, _ time.Time, keys []Key) (map[Key]Calls, error) {
	f.reads++
	f.asked = keys
	return f.calls, f.callsErr
}
func (f *fakeSource) IndexTargets(context.Context, time.Time, []Key) (map[Key][]Target, error) {
	f.reads++
	return f.indexes, f.indexErr
}

var now = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

func TestTheReportListsOnlyWriteCapableToolkitsWithNoList(t *testing.T) {
	src := &fakeSource{
		toolkits: []Toolkit{
			{ProjectID: "p1", ID: "t1", Name: "no list", Type: "github", Settings: map[string]any{"repository": "acme/a"}},
			{ProjectID: "p1", ID: "t2", Name: "has list", Type: "github", Settings: map[string]any{"allowed_targets": []any{"acme/a"}}},
			{ProjectID: "p2", ID: "t3", Name: "empty list", Type: "qtest", Settings: map[string]any{"allowed_targets": []any{}}},
			{ProjectID: "p2", ID: "t4", Name: "not a family", Type: "jira", Settings: map[string]any{}},
			{ProjectID: "p2", ID: "t5", Name: "no settings", Type: "ado_repos"},
		},
		calls: map[Key]Calls{
			{"p1", "t1"}: {Count: 7, LastCall: now.Add(-time.Hour)},
			{"p1", "t2"}: {Count: 99, LastCall: now},
		},
		indexes: map[Key][]Target{
			{"p1", "t1"}: {{Value: "acme/b", Branch: "main", Source: SourceIndexRegistry, LastSeen: now}, {Value: "acme/a", Source: SourceIndexRegistry, LastSeen: now}},
		},
	}
	report, err := Build(context.Background(), src, now)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, row := range report.Toolkits {
		ids = append(ids, row.ToolkitID)
	}
	if len(ids) != 3 || ids[0] != "t1" || ids[1] != "t3" || ids[2] != "t5" {
		t.Fatalf("toolkits = %v, want t1 t3 t5", ids)
	}
	first := report.Toolkits[0]
	if first.Calls != 7 || first.CallsWithoutRecordedTarget != 7 || first.LastCall == nil {
		t.Fatalf("calls of t1: %+v", first)
	}
	if len(first.Targets) != 2 || first.Targets[0].Value != "acme/a" || first.Targets[1].Branch != "main" {
		t.Fatalf("targets of t1 not sorted or not kept: %+v", first.Targets)
	}
	if report.Toolkits[1].Calls != 0 || report.Toolkits[1].LastCall != nil || report.Toolkits[1].Targets == nil {
		t.Fatalf("a toolkit with no record: %+v", report.Toolkits[1])
	}
	if report.WindowDays != 30 || !report.Since.Equal(now.AddDate(0, 0, -30)) || len(report.Notes) == 0 {
		t.Fatalf("window: %+v", report)
	}
}

func TestAnEmptyReportReadsNoRecords(t *testing.T) {
	src := &fakeSource{toolkits: []Toolkit{{ProjectID: "p", ID: "t", Type: "github",
		Settings: map[string]any{"allowed_targets": []any{"acme/a"}}}}}
	report, err := Build(context.Background(), src, now)
	if err != nil || len(report.Toolkits) != 0 || report.Toolkits == nil || src.reads != 0 {
		t.Fatalf("report %+v, err %v, reads %d", report, err, src.reads)
	}
}

func TestASourceErrorStopsTheReport(t *testing.T) {
	if _, err := Build(context.Background(), &fakeSource{err: errors.New("down")}, now); err == nil {
		t.Fatal("no error")
	}
}

func notesText(report Report) string {
	var text string
	for _, note := range report.Notes {
		text += note + "\n"
	}
	return text
}

// Only the toolkits that lack a list are asked about: the calls and the
// indexes of the others are never read.
func TestOnlyTheToolkitsWithNoListAreAskedAbout(t *testing.T) {
	src := &fakeSource{toolkits: []Toolkit{
		{ProjectID: "p1", ID: "t1", Type: "github"},
		{ProjectID: "p1", ID: "t2", Type: "github", Settings: map[string]any{"allowed_targets": []any{"acme/a"}}},
	}}
	if _, err := Build(context.Background(), src, now); err != nil {
		t.Fatal(err)
	}
	if len(src.asked) != 1 || src.asked[0] != (Key{"p1", "t1"}) {
		t.Fatalf("asked %v, want only p1/t1", src.asked)
	}
}

// A count that runs into its time limit does not stop the report: the toolkits
// are listed and a note says that the calls were not counted.
func TestAFailedCountStillListsTheToolkitsAndSaysSo(t *testing.T) {
	src := &fakeSource{
		toolkits: []Toolkit{{ProjectID: "p1", ID: "t1", Type: "github"}},
		callsErr: context.DeadlineExceeded,
		indexErr: errors.New("canceling statement due to statement timeout"),
	}
	report, err := Build(context.Background(), src, now)
	if err != nil || len(report.Toolkits) != 1 {
		t.Fatalf("report %+v, err %v", report, err)
	}
	text := notesText(report)
	if !strings.Contains(text, "were not counted") || !strings.Contains(text, "were not read") {
		t.Fatalf("notes do not say what was not read:\n%s", text)
	}
}

// A broken project and the cap are named, and the rest is listed.
func TestSkippedProjectsAndTheCapAreNamedInTheNotes(t *testing.T) {
	src := &fakeSource{
		toolkits: []Toolkit{{ProjectID: "p1", ID: "t1", Type: "github"}},
		skipped:  []string{"broken-project"},
		capped:   true,
	}
	report, err := Build(context.Background(), src, now)
	if err != nil || len(report.Toolkits) != 1 {
		t.Fatalf("report %+v, err %v", report, err)
	}
	text := notesText(report)
	if !strings.Contains(text, "broken-project") || !strings.Contains(text, "stops at") {
		t.Fatalf("notes:\n%s", text)
	}
}
