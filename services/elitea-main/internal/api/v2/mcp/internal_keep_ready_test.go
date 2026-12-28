package mcp

import (
	"encoding/json"
	"fmt"
	"testing"
)

// keepReadyState is a version whose stored meta keeps the planner ready.
func keepReadyState() internalVersionState {
	return internalVersionState{
		name: "base", agentType: "react",
		meta: map[string]any{"keep_ready_modules": []any{"planner"}, "notes": "n"},
	}
}

// metaWritten reads the meta JSON that an update will store.
func metaWritten(t *testing.T, arguments map[string]any) map[string]any {
	t.Helper()
	update, problem := parseInternalVersionUpdate(arguments, keepReadyState())
	if problem != nil {
		t.Fatalf("problem = %#v", problem)
	}
	for index, clause := range update.setClauses {
		if clause == fmt.Sprintf("meta = $%d::jsonb", index+1) {
			var meta map[string]any
			if err := json.Unmarshal(update.values[index].([]byte), &meta); err != nil {
				t.Fatal(err)
			}
			return meta
		}
	}
	t.Fatalf("no meta in %v", update.values)
	return nil
}

// ADR-0073: an older builder or client that sends a meta without the key does
// not clear what the author kept ready.
func TestInternalVersionUpdateKeepsTheModulesKeptReadyWhenMetaDoesNotSayThem(t *testing.T) {
	meta := metaWritten(t, map[string]any{"meta": map[string]any{"notes": "new", "other": true}})
	if got, _ := json.Marshal(meta["keep_ready_modules"]); string(got) != `["planner"]` {
		t.Fatalf("keep_ready_modules = %s, want [\"planner\"]", got)
	}
}

func TestInternalVersionUpdateClearsTheModulesKeptReadyOnAnExplicitEmptyList(t *testing.T) {
	meta := metaWritten(t, map[string]any{"meta": map[string]any{"notes": "x", "keep_ready_modules": []any{}}})
	if got, _ := json.Marshal(meta["keep_ready_modules"]); string(got) != `[]` {
		t.Fatalf("keep_ready_modules = %s, want []", got)
	}
}

func TestInternalVersionUpdateRefusesAMalformedListOfModulesKeptReady(t *testing.T) {
	for name, value := range map[string]any{"text": "planner", "number in list": []any{1}, "empty name": []any{""}} {
		_, problem := parseInternalVersionUpdate(map[string]any{"meta": map[string]any{"keep_ready_modules": value}}, keepReadyState())
		if problem == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
