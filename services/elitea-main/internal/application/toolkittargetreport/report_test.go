package toolkittargetreport

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeSource struct {
	toolkits []Toolkit
	calls    map[Key]Calls
	indexes  map[Key][]Target
	err      error
	reads    int
}

func (f *fakeSource) Toolkits(context.Context) ([]Toolkit, error) { return f.toolkits, f.err }
func (f *fakeSource) Calls(context.Context, time.Time) (map[Key]Calls, error) {
	f.reads++
	return f.calls, nil
}
func (f *fakeSource) IndexTargets(context.Context, time.Time) (map[Key][]Target, error) {
	f.reads++
	return f.indexes, nil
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
