package repos

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// A computer call's step record keeps its allowed keys only: whatever a
// client sends, no typed text and no screenshot bytes reach run_steps
// (ADR-0047 decision 9).
func TestLocalTurnStepRecordsKeepNoTypedText(t *testing.T) {
	t.Parallel()
	calls, err := decodeOrderedCurrentAgentToolCalls(json.RawMessage(`{
		"run-1": {"tool_name": "shell", "tool_inputs": {"command": "ls"}},
		"run-2": {"tool_name": "computer_type", "timestamp_start": "2026-10-08T10:00:06Z",
			"timestamp_finish": "2026-10-08T10:00:07Z",
			"computer_step": {"v": 1, "tool": "computer_type", "outcome": "ok", "bundle_id": "com.apple.textedit",
				"text": {"chars": 6, "digest": "sha256:ab", "value": "hunter2"}, "typed": "hunter2",
				"screenshot": {"taken": true, "bytes": 10, "image_base64": "AAAA"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	scope := localTurnStepScope{executionID: strings.Repeat("a", 32), projectID: objectids.ProjectIDFromTestNumber(1), actorUserID: objectids.UserIDFromTestNumber(7)}
	records, dropped, _ := localTurnStepRecords(scope, calls, time.Now())
	if len(dropped) != 0 {
		t.Fatalf("dropped = %v", dropped)
	}
	if len(records) != 1 {
		t.Fatalf("records = %d, want only the computer call", len(records))
	}
	got := records[0]
	summary := string(got.Summary)
	if strings.Contains(summary, "hunter2") || strings.Contains(summary, "AAAA") || strings.Contains(summary, "typed") {
		t.Fatalf("summary keeps what it must not: %s", summary)
	}
	if !strings.Contains(summary, `"chars":6`) || !strings.Contains(summary, `"taken":true`) {
		t.Fatalf("summary = %s", summary)
	}
	if got.Name != "computer_type" || got.NodeID != "run-2" || got.Actor != "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007" ||
		!got.EndedAt.After(got.StartedAt) {
		t.Fatalf("record = %+v", got)
	}
	again, _, _ := localTurnStepRecords(scope, calls, time.Now())
	if again[0].StepID != got.StepID {
		t.Fatal("a retried commit names another step")
	}
}

// A step record the commit cannot keep is dropped, and only it: the other
// calls' records, and the turn, are kept.
func TestLocalTurnStepRecordsDropABadRecordNotTheTurn(t *testing.T) {
	t.Parallel()
	huge := map[string]any{"v": 1, "tool": "computer_type"}
	for _, key := range []string{"window_title", "action", "ref", "bundle_id", "outcome", "tool"} {
		huge[key] = strings.Repeat("w", 64*1024)
	}
	huge["text"] = map[string]any{"chars": 1, "digest": strings.Repeat("d", 1024)}
	huge["screenshot"] = map[string]any{"mime": strings.Repeat("m", 1024), "digest": strings.Repeat("d", 1024),
		"artifact": strings.Repeat("p", 1024)}
	calls := []currentAgentToolCall{
		{key: "bad", entry: map[string]any{"computer_step": "text"}},
		{key: "good", entry: map[string]any{"computer_step": map[string]any{"v": 1, "tool": "computer_apps"}}},
	}
	scope := localTurnStepScope{executionID: strings.Repeat("a", 32), projectID: objectids.ProjectIDFromTestNumber(1), actorUserID: objectids.UserIDFromTestNumber(7)}
	records, dropped, _ := localTurnStepRecords(scope, calls, time.Now())
	if len(records) != 1 || records[0].NodeID != "good" || len(dropped) != 1 || dropped[0] != "bad" {
		t.Fatalf("records = %+v, dropped = %v", records, dropped)
	}
	// Bounded strings keep even a record of long values within a summary.
	records, dropped, _ = localTurnStepRecords(scope, []currentAgentToolCall{{key: "huge", entry: map[string]any{"computer_step": huge}}}, time.Now())
	if len(dropped) != 0 || len(records) != 1 {
		t.Fatalf("a long record was dropped: %v", dropped)
	}
}

// A browser pane call's step record (ADR-0048 decision 9, contract 1.42)
// keeps the host, the URL path, the ref with its role and name and the
// outcome; typed text only as its length and digest, never a query.
func TestLocalTurnBrowserStepRecordsKeepNoTypedTextOrQuery(t *testing.T) {
	t.Parallel()
	calls, err := decodeOrderedCurrentAgentToolCalls(json.RawMessage(`{
		"run-1": {"tool_name": "browser_type", "tool_inputs": {"ref": "e1", "text_chars": 7},
			"browser_step": {"v": 1, "tool": "browser_type", "outcome": "user_active", "host": "shop.example.com",
				"path": "/cart", "url": "https://shop.example.com/cart?token=s3cret", "ref": "e1", "role": "textbox",
				"name": "Search", "text": {"chars": 7, "digest": "hmac-sha256:ab", "value": "hunter2"}}},
		"run-2": {"tool_name": "browser_open", "computer_step": {"v": 1, "tool": "computer_apps"},
			"browser_step": {"v": 1, "tool": "browser_open"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	scope := localTurnStepScope{executionID: strings.Repeat("b", 32), projectID: objectids.ProjectIDFromTestNumber(1), actorUserID: objectids.UserIDFromTestNumber(7)}
	records, dropped, _ := localTurnStepRecords(scope, calls, time.Now())
	if len(dropped) != 0 || len(records) != 2 {
		t.Fatalf("records = %d, dropped = %v", len(records), dropped)
	}
	summary := string(records[0].Summary)
	if strings.Contains(summary, "hunter2") || strings.Contains(summary, "s3cret") || strings.Contains(summary, `"url"`) {
		t.Fatalf("summary keeps what it must not: %s", summary)
	}
	for _, want := range []string{`"host":"shop.example.com"`, `"path":"/cart"`, `"role":"textbox"`, `"name":"Search"`, `"outcome":"user_active"`, `"chars":7`} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary %s lacks %s", summary, want)
		}
	}
	if records[0].ToolkitID != "browser" || records[0].Name != "browser_type" {
		t.Fatalf("record = %+v", records[0])
	}
	// One record per step: a computer record wins over a browser one.
	if records[1].ToolkitID != "computer" {
		t.Fatalf("second record toolkit = %q", records[1].ToolkitID)
	}
}

// TestLocalTurnStepRecordsKeepAKnownOutcomeKind (ADR-0058 E9.8a): a known
// outcome_kind stays in a computer, browser and local step record; an unknown
// one, or one of the wrong type, is removed and counted, and the record is
// still stored. A local step keeps its tool and kind only.
func TestLocalTurnStepRecordsKeepAKnownOutcomeKind(t *testing.T) {
	t.Parallel()
	calls, err := decodeOrderedCurrentAgentToolCalls(json.RawMessage(`{
		"run-1": {"tool_name": "computer_type",
			"computer_step": {"v": 1, "tool": "computer_type", "outcome": "secure_field", "outcome_kind": "refused_secure_field"}},
		"run-2": {"tool_name": "browser_type",
			"browser_step": {"v": 1, "tool": "browser_type", "outcome": "secure_field", "outcome_kind": "refused_secure_field"}},
		"run-3": {"tool_name": "write_file",
			"local_step": {"v": 1, "tool": "write_file", "outcome_kind": "rejected", "path": "/home/me/secret.txt", "content": "x"}},
		"run-4": {"tool_name": "computer_click",
			"computer_step": {"v": 1, "tool": "computer_click", "outcome": "ok", "outcome_kind": "exploded"}},
		"run-5": {"tool_name": "browser_click",
			"browser_step": {"v": 1, "tool": "browser_click", "outcome": "ok", "outcome_kind": {"nested": true}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	scope := localTurnStepScope{executionID: strings.Repeat("b", 32), projectID: objectids.ProjectIDFromTestNumber(1), actorUserID: objectids.UserIDFromTestNumber(7)}
	records, dropped, unknown := localTurnStepRecords(scope, calls, time.Now())
	if len(dropped) != 0 || len(records) != 5 {
		t.Fatalf("records = %d, dropped = %v; want five records kept", len(records), dropped)
	}
	if unknown != 2 {
		t.Fatalf("unknown outcome kinds = %d, want 2", unknown)
	}
	kinds := make([]any, len(records))
	toolkits := make([]string, len(records))
	for i, record := range records {
		var summary map[string]any
		if err := json.Unmarshal(record.Summary, &summary); err != nil {
			t.Fatal(err)
		}
		kinds[i] = summary["outcome_kind"]
		toolkits[i] = record.ToolkitID
		if i == 2 && (len(summary) != 3 || summary["tool"] != "write_file") {
			t.Fatalf("local step summary = %v, want v, tool and outcome_kind only", summary)
		}
	}
	want := []any{"refused_secure_field", "refused_secure_field", "rejected", nil, nil}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("outcome kinds = %v, want %v", kinds, want)
		}
	}
	if strings.Join(toolkits, ",") != "computer,browser,local,computer,browser" {
		t.Fatalf("toolkits = %v", toolkits)
	}
}

// TestLocalTurnOutcomeKindsAreTheContract pins the closed enumeration of
// client contract 1.79: removing a value is a breaking change.
func TestLocalTurnOutcomeKindsAreTheContract(t *testing.T) {
	t.Parallel()
	want := "ok,declined,refused_secure_field,refused_policy,refused_scheme,refused_egress,rejected,failed"
	if got := strings.Join(LocalTurnOutcomeKinds, ","); got != want {
		t.Fatalf("outcome kinds = %s, want %s", got, want)
	}
}

// An unknown outcome_kind on a record dropped whole (over the summary bound)
// is not counted: the counter counts kinds dropped from STORED records.
func TestLocalTurnStepRecordsCountUnknownKindsOfStoredRecordsOnly(t *testing.T) {
	t.Parallel()
	// json.Marshal escapes '<' as six bytes, so six 512-byte fields of it
	// exceed runevidence.MaxSummaryBytes after cleaning.
	big := strings.Repeat("<", 512)
	step := map[string]any{"v": 1, "tool": big, "outcome": big, "bundle_id": big, "window_title": big,
		"action": big, "ref": big, "outcome_kind": "exploded"}
	raw, err := json.Marshal(map[string]any{"run-1": map[string]any{"tool_name": "computer_type", "computer_step": step}})
	if err != nil {
		t.Fatal(err)
	}
	calls, err := decodeOrderedCurrentAgentToolCalls(raw)
	if err != nil {
		t.Fatal(err)
	}
	scope := localTurnStepScope{executionID: strings.Repeat("c", 32), projectID: objectids.ProjectIDFromTestNumber(1), actorUserID: objectids.UserIDFromTestNumber(7)}
	records, dropped, unknown := localTurnStepRecords(scope, calls, time.Now())
	if len(records) != 0 || len(dropped) != 1 || unknown != 0 {
		t.Fatalf("records = %d, dropped = %v, unknown = %d; want the record dropped and nothing counted",
			len(records), dropped, unknown)
	}
}
