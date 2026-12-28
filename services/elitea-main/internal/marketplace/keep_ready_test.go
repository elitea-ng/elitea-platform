package marketplace

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// execRecorder is a DB that records the toolkit links an install writes.
type execRecorder struct {
	keepReady []bool
}

func (r *execRecorder) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "entity_tool_mapping") {
		on, _ := args[len(args)-1].(bool)
		r.keepReady = append(r.keepReady, on)
	}
	return pgconn.CommandTag{}, nil
}

func (*execRecorder) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, pgx.ErrNoRows
}
func (*execRecorder) QueryRow(context.Context, string, ...any) pgx.Row { return nil }

// ADR-0073, story 4812: an install of a listing gives the new version the same
// "Keep ready" the listing's snapshot holds, toolkit by toolkit; a snapshot made
// before the setting (no key) installs as off.
func TestAnInstallKeepsReadyWhatTheSnapshotKeepsReady(t *testing.T) {
	definition, err := ParseDefinition(json.RawMessage(`{"name":"A","tools":[
		{"key":"github","selected_tools":["get_issue"],"keep_ready":true},
		{"key":"jira","selected_tools":["search"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	bindings := map[string]Binding{
		"github": {RequirementKey: "github", ToolkitID: objectids.ObjectIDFromTestNumber(11)},
		"jira":   {RequirementKey: "jira", ToolkitID: objectids.ObjectIDFromTestNumber(12)},
	}
	recorder := &execRecorder{}
	if err := AttachTools(context.Background(), recorder, "t1", objectids.ApplicationIDFromTestNumber(1), objectids.ApplicationVersionIDFromTestNumber(2), definition, bindings); err != nil {
		t.Fatal(err)
	}
	if len(recorder.keepReady) != 2 || !recorder.keepReady[0] || recorder.keepReady[1] {
		t.Fatalf("links written with keep_ready %v, want [true false]", recorder.keepReady)
	}
}

func TestASnapshotWritesKeepReadyOnlyWhenItIsOn(t *testing.T) {
	on, _ := json.Marshal(ToolRef{Key: "github", SelectedTools: []string{"a"}, KeepReady: true})
	off, _ := json.Marshal(ToolRef{Key: "github", SelectedTools: []string{"a"}})
	if !strings.Contains(string(on), `"keep_ready":true`) {
		t.Fatalf("an on link lost the switch: %s", on)
	}
	if strings.Contains(string(off), "keep_ready") {
		t.Fatalf("an off link names the switch, so the bytes of an old snapshot changed: %s", off)
	}
}
