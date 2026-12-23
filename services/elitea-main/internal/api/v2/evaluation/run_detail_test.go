package evaluation

import (
	"strings"
	"testing"
)

func depth(value int) *int { return &value }

func rootStep(seq int, kind, call string) AgentStep {
	return AgentStep{Seq: seq, Kind: kind, Name: "step", CallID: call, AgentDepth: depth(0), DurationMs: int64(seq * 10)}
}

func childStep(seq int, kind, agent, parent string, level int) AgentStep {
	return AgentStep{
		Seq: seq, Kind: kind, Name: "step", AgentDepth: depth(level), AgentName: agent, ParentCallID: parent, DurationMs: 9999,
	}
}

func itemsOf(t *testing.T, steps []AgentStep) []map[string]any {
	t.Helper()
	return BuildTrajectory(steps, true)["items"].([]map[string]any)
}

func TestBuildTrajectoryNestsSubAgentStepsUnderTheirCall(t *testing.T) {
	t.Parallel()

	inner := childStep(3, StepKindDelegation, "Researcher", "c1", 1)
	inner.CallID = "c1"
	items := itemsOf(t, []AgentStep{
		rootStep(1, StepKindModelCall, ""),
		childStep(2, StepKindModelCall, "Reader", "c1", 2),
		inner,
		rootStep(4, StepKindDelegation, "c1"),
		// The provider reuses the call id in a later turn.
		childStep(5, StepKindModelCall, "Researcher", "c1", 1),
		rootStep(6, StepKindDelegation, "c1"),
		// The run ended before this call did.
		childStep(7, StepKindModelCall, "Writer", "c9", 1),
	})

	want := []any{nil, 3, 4, nil, 6, nil, nil}
	for index, item := range items {
		if item["parent_seq"] != want[index] {
			t.Errorf("seq %v: parent_seq = %v, want %v", item["seq"], item["parent_seq"], want[index])
		}
	}
	if items[1]["agent"] != "Reader" || items[1]["agent_depth"] != 2 || items[6]["agent"] != "Writer" {
		t.Errorf("agents: %v / %v", items[1], items[6])
	}
	if _, named := items[0]["agent"]; named {
		t.Errorf("the run's own step names an agent: %v", items[0])
	}
}

func TestBuildTrajectoryOfAnOlderWorkerInventsNothing(t *testing.T) {
	t.Parallel()

	items := itemsOf(t, []AgentStep{
		{Seq: 1, Kind: StepKindModelCall}, {Seq: 2, Kind: StepKindDelegation, Name: "Researcher"},
	})
	for _, item := range items {
		for _, key := range []string{"agent", "agent_depth", "parent_seq", "input"} {
			if value, present := item[key]; present {
				t.Errorf("seq %v has %s = %v", item["seq"], key, value)
			}
		}
	}
	if _, found := finalAnswerMs([]AgentStep{{Kind: StepKindModelCall, DurationMs: 5}}); found {
		t.Error("a final-answer time was read from a step that names no agent")
	}
}

func TestToolArgumentsAreCutWithAMarkerDroppedAndStripped(t *testing.T) {
	t.Parallel()

	step := rootStep(1, StepKindToolCall, "c1")
	step.Input = strings.Repeat("a", maxToolOutputRunes+5)
	kept := itemsOf(t, []AgentStep{step})
	if text, _ := kept[0]["input"].(string); !strings.HasSuffix(text, "[...truncated]") {
		t.Errorf("a cut argument has no marker: %q", text)
	}
	dropped := BuildTrajectory([]AgentStep{step}, false)["items"].([]map[string]any)
	if _, present := dropped[0]["input"]; present {
		t.Error("arguments were kept although the suite keeps no tool content")
	}
	for name, items := range map[string]any{
		"built": kept, "read back": []any{map[string]any{"seq": 1, "input": "x", "output": "y"}},
	} {
		result := RunResult{Evidence: map[string]any{"trajectory": map[string]any{"items": items}}}
		stripToolOutputs(&result)
		var first map[string]any
		switch typed := items.(type) {
		case []any:
			first = typed[0].(map[string]any)
		case []map[string]any:
			first = typed[0]
		}
		if _, present := first["input"]; present {
			t.Errorf("%s: a reader without the permission got the arguments", name)
		}
	}
}

func TestFinalAnswerIsTheLastTopLevelModelStep(t *testing.T) {
	t.Parallel()

	asked := rootStep(8, StepKindModelCall, "")
	asked.RequestedCalls = 1
	for name, test := range map[string]struct {
		steps []AgentStep
		want  int64
		found bool
	}{
		"not the tool or sub-agent step after it": {[]AgentStep{
			rootStep(1, StepKindModelCall, ""), rootStep(2, StepKindModelCall, ""),
			childStep(3, StepKindModelCall, "Researcher", "c1", 1), rootStep(4, StepKindToolCall, "c1"),
		}, 20, true},
		"only sub-agent steps":                 {[]AgentStep{childStep(1, StepKindModelCall, "R", "c", 1)}, 0, false},
		"the last model step asked for a tool": {[]AgentStep{rootStep(1, StepKindModelCall, ""), asked}, 0, false},
		"no step":                              {nil, 0, false},
	} {
		if got, found := finalAnswerMs(test.steps); got != test.want || found != test.found {
			t.Errorf("%s: %d, %t", name, got, found)
		}
	}
}
