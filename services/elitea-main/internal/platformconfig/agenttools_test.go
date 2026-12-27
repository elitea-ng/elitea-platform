package platformconfig

import (
	"math"
	"reflect"
	"testing"
)

func TestAgentToolSettingsFromValues(t *testing.T) {
	if got := AgentToolSettingsFromValues(Values{}); !got.Empty() {
		t.Fatalf("no row = %+v, want the defaults", got)
	}
	got := AgentToolSettingsFromValues(Values{
		KeyAgentsMaxToolLimit:             float64(25),
		KeyAgentsUnattendedToolsAllowlist: []any{"github/create_comment", "bad", "github/create_comment", float64(3), "jira/*"},
	})
	want := AgentToolSettings{MaxToolLimit: 25, UnattendedToolsAllowlist: []string{"github/create_comment", "jira/*"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("= %+v, want %+v", got, want)
	}
}

func TestAgentToolSettingsNeverLoosen(t *testing.T) {
	for raw, want := range map[any]uint32{"lots": 1, float64(-3): 1, float64(MaxAgentsMaxToolLimit + 9): MaxAgentsMaxToolLimit, 7.9: 7} {
		if got := AgentToolSettingsFromValues(Values{KeyAgentsMaxToolLimit: raw}).MaxToolLimit; got != want {
			t.Errorf("max_tool_limit %v = %d, want %d", raw, got, want)
		}
	}
}

// Issue 1824: the depth is a whole number from 1 to 6; anything else is the
// default, never more, and SubagentsDepth clamps safely into 1..=6.
func TestSubagentsMaxDepth(t *testing.T) {
	if got := AgentToolSettingsFromValues(Values{}).SubagentsDepth(); got != DefaultSubagentsMaxDepth {
		t.Fatalf("no row = %d, want %d", got, DefaultSubagentsMaxDepth)
	}
	for raw, want := range map[any]uint32{
		float64(1): 1, float64(2): 2, float64(3): 3, float64(4): 4, float64(5): 5, float64(6): 6,
		float64(7): 1, float64(0): 1, float64(-1): 1, "2": 1, 1.5: 1, math.NaN(): 1,
	} {
		settings := AgentToolSettingsFromValues(Values{KeyAgentsSubagentsMaxDepth: raw})
		if got := settings.SubagentsDepth(); got != want {
			t.Errorf("subagents_max_depth %v = %d, want %d", raw, got, want)
		}
	}
	for raw, want := range map[uint32]uint32{0: 1, 1: 1, 2: 2, 5: 5, 6: 6, 7: 6, 99: 6} {
		if got := (AgentToolSettings{SubagentsMaxDepth: raw}).SubagentsDepth(); got != want {
			t.Errorf("SubagentsDepth(%d) = %d, want %d", raw, got, want)
		}
	}
	// The depth is no tool ceiling: it never makes a run carry an envelope.
	for _, depth := range []float64{1, 2, 4, 6} {
		if !AgentToolSettingsFromValues(Values{KeyAgentsSubagentsMaxDepth: depth}).Empty() {
			t.Errorf("depth %v alone sets no tool ceiling", depth)
		}
	}
	for raw, want := range map[any]bool{
		float64(1): true, float64(2): true, float64(6): true,
		float64(0): false, float64(7): false, float64(-1): false, 2.5: false, math.NaN(): false, "1": false,
	} {
		if got := ValidSubagentsMaxDepth(raw); got != want {
			t.Errorf("ValidSubagentsMaxDepth(%v) = %v", raw, got)
		}
	}
}

func TestValidAgentsMaxToolLimit(t *testing.T) {
	for raw, want := range map[any]bool{float64(0): true, float64(10): true, 1.5: false, float64(-1): false, "3": false, float64(MaxAgentsMaxToolLimit + 1): false} {
		if got := ValidAgentsMaxToolLimit(raw); got != want {
			t.Errorf("ValidAgentsMaxToolLimit(%v) = %v", raw, got)
		}
	}
}
