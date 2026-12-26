// Package toolkittargetreport is the report to read before `toolkit_target_scope`
// is turned on (ADR-0044 amendment 2, A2.3): the toolkits of a family that can
// write which have no list of allowed targets, and what they reached in the
// last 30 days.
//
// It reads only what is recorded. A tool call is a step record of the run
// (kind tool_call); the record holds the toolkit and the time, and its content
// (the arguments, so the target) is in the object store, may be cut or
// filtered, and expires. So the report counts the calls of each toolkit and
// says that their targets are not recorded in the step row. The target of an
// index run is stored with the index (migration 0441), so the report lists
// those. When the resolved target of a call is recorded in the ledger (story
// 6 of the epic), that is one more Source and the "not recorded" count falls.
//
// Turning the setting on never stops a toolkit that is already stored: only a
// later save is refused.
package toolkittargetreport

import (
	"context"
	"sort"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkittargets"
)

// WindowDays is how far back the report looks.
const WindowDays = 30

// Toolkit is one stored toolkit row of a family with targets.
type Toolkit struct {
	ProjectID string
	ID        string
	Name      string
	Type      string
	Settings  map[string]any
}

// Key names a toolkit across projects.
type Key struct{ ProjectID, ToolkitID string }

// Calls is what the step records say about the tool calls of one toolkit.
type Calls struct {
	Count    int64
	LastCall time.Time
}

// Target is a target that a record of the window holds.
type Target struct {
	Value    string    `json:"value"`
	Branch   string    `json:"branch,omitempty"`
	Source   string    `json:"source"`
	LastSeen time.Time `json:"last_seen"`
}

// SourceIndexRegistry is the Target.Source of the target stored with an index.
const SourceIndexRegistry = "index_registry"

// Source reads the recorded data.
type Source interface {
	// Toolkits lists the stored toolkits of the families with targets, in
	// every project.
	Toolkits(ctx context.Context) ([]Toolkit, error)
	// Calls counts the tool_call step records of each toolkit since a time.
	Calls(ctx context.Context, since time.Time) (map[Key]Calls, error)
	// IndexTargets lists the targets stored with the indexes of each toolkit,
	// for indexes that changed since a time.
	IndexTargets(ctx context.Context, since time.Time) (map[Key][]Target, error)
}

// Row is one toolkit of the report.
type Row struct {
	ProjectID string `json:"project_id"`
	ToolkitID string `json:"toolkit_id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	// Calls is the tool calls of the toolkit in the window.
	Calls    int64      `json:"calls"`
	LastCall *time.Time `json:"last_call,omitempty"`
	// Targets are the targets a record holds.
	Targets []Target `json:"targets"`
	// CallsWithoutRecordedTarget is the calls whose target no record holds.
	// Today it is every call: the step row does not carry the target.
	CallsWithoutRecordedTarget int64 `json:"calls_without_recorded_target"`
}

// Report is the whole answer.
type Report struct {
	GeneratedAt time.Time `json:"generated_at"`
	Since       time.Time `json:"since"`
	WindowDays  int       `json:"window_days"`
	// Toolkits are the toolkits that the setting would refuse to save again:
	// a family that can write, and no list.
	Toolkits []Row    `json:"toolkits"`
	Notes    []string `json:"notes"`
}

// Notes say what the report does not know.
var notes = []string{
	"Only the toolkits of a family that can write and that have no list are listed. A toolkit with a list is not.",
	"The step record of a tool call holds the toolkit and the time. It does not hold the target: the arguments are in the object store, can be cut or filtered, and expire. So the target of a call is reported as not recorded.",
	"The target of an index run is stored with the index. Those targets are listed for the indexes that changed in the window.",
	"A step record written before the switch to GUIDs names its toolkit by the old number. It is not matched to a toolkit here.",
	"A toolkit that is already stored keeps running when the setting is turned on. Only a later save without a list is refused.",
}

// Build makes the report at a time.
func Build(ctx context.Context, src Source, now time.Time) (Report, error) {
	since := now.AddDate(0, 0, -WindowDays)
	toolkits, err := src.Toolkits(ctx)
	if err != nil {
		return Report{}, err
	}
	var missing []Toolkit
	for _, toolkit := range toolkits {
		if toolkittargets.MissingRequired(toolkit.Type, toolkit.Settings) {
			missing = append(missing, toolkit)
		}
	}
	calls := map[Key]Calls{}
	indexes := map[Key][]Target{}
	if len(missing) > 0 {
		if calls, err = src.Calls(ctx, since); err != nil {
			return Report{}, err
		}
		if indexes, err = src.IndexTargets(ctx, since); err != nil {
			return Report{}, err
		}
	}
	report := Report{GeneratedAt: now.UTC(), Since: since.UTC(), WindowDays: WindowDays,
		Toolkits: []Row{}, Notes: append([]string(nil), notes...)}
	for _, toolkit := range missing {
		key := Key{ProjectID: toolkit.ProjectID, ToolkitID: toolkit.ID}
		row := Row{ProjectID: toolkit.ProjectID, ToolkitID: toolkit.ID, Name: toolkit.Name, Type: toolkit.Type,
			Targets: append([]Target{}, indexes[key]...)}
		if c, ok := calls[key]; ok {
			row.Calls, row.CallsWithoutRecordedTarget = c.Count, c.Count
			last := c.LastCall.UTC()
			row.LastCall = &last
		}
		sort.Slice(row.Targets, func(i, j int) bool {
			if row.Targets[i].Value != row.Targets[j].Value {
				return row.Targets[i].Value < row.Targets[j].Value
			}
			return row.Targets[i].Branch < row.Targets[j].Branch
		})
		report.Toolkits = append(report.Toolkits, row)
	}
	sort.Slice(report.Toolkits, func(i, j int) bool {
		a, b := report.Toolkits[i], report.Toolkits[j]
		if a.ProjectID != b.ProjectID {
			return a.ProjectID < b.ProjectID
		}
		return a.ToolkitID < b.ToolkitID
	})
	return report, nil
}
