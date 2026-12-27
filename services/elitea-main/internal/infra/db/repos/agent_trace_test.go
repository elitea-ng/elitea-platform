package repos

import (
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/nodeevent"
)

func TestDecodeCurrentAgentTraceDeltaPreservesCurrentPartialMessageContract(t *testing.T) {
	raw := json.RawMessage(`{
  "type":"partial_message",
  "stream_id":"10000000-0000-4000-8000-000000000001",
  "message_id":"20000000-0000-4000-8000-000000000001",
  "execution_generation":"30000000-0000-4000-8000-000000000001",
  "sio_event":"chat_predict",
  "response_metadata":{
    "tool_calls":{
      "run-a":{"tool_name":"first","tool_run_id":"run-a"},
      "run-b":{"tool_name":"second","tool_run_id":"run-b"}
    },
    "thinking_steps":[{"tool_run_id":"think-1","text":"reasoning"}],
    "invoked_skills":[{"skill_id":"00000000-0000-0000-0000-000000000007","name":"Release notes","icon_meta":{"name":"book"},"instructions":"worker only"}]
  }
}`)

	delta, recognized, err := decodeCurrentAgentTraceDelta(raw)
	if err != nil || !recognized {
		t.Fatalf("decode trace delta: recognized=%t err=%v", recognized, err)
	}
	if delta.streamID != "10000000-0000-4000-8000-000000000001" ||
		delta.messageID != "20000000-0000-4000-8000-000000000001" ||
		delta.executionGeneration != "30000000-0000-4000-8000-000000000001" ||
		delta.sioEvent != "chat_predict" {
		t.Fatalf("current correlation changed: %#v", delta)
	}
	if len(delta.toolCalls) != 2 || delta.toolCalls[0].key != "run-a" ||
		delta.toolCalls[1].key != "run-b" || len(delta.thinkingSteps) != 1 {
		t.Fatalf("current ordered deltas changed: %#v", delta)
	}
	if string(delta.invokedSkills) != `[{"skill_id":"00000000-0000-0000-0000-000000000007","name":"Release notes","icon_meta":{"name":"book"}}]` {
		t.Fatalf("compact invoked skills changed: %s", delta.invokedSkills)
	}
}

func TestDecodeCurrentAgentTraceDeltaRejectsMissingRegenerationFence(t *testing.T) {
	_, recognized, err := decodeCurrentAgentTraceDelta(json.RawMessage(`{
  "type":"partial_message",
  "stream_id":"stream",
  "message_id":"message",
  "sio_event":"chat_predict",
  "response_metadata":{"tool_calls":{},"thinking_steps":[]}
}`))
	if err == nil || recognized {
		t.Fatalf("missing execution generation accepted: recognized=%t err=%v", recognized, err)
	}
}

func TestDecodeCurrentAgentTraceDeltaIgnoresUnrelatedNodeEvents(t *testing.T) {
	_, recognized, err := decodeCurrentAgentTraceDelta(
		json.RawMessage(`{"type":"agent_llm_chunk","content":"hello"}`),
	)
	if err != nil || recognized {
		t.Fatalf("unrelated event entered trace accumulator: recognized=%t err=%v", recognized, err)
	}
}

func TestCurrentAgentTraceMergeUpdatesRowsByRunAndPreservesLineage(t *testing.T) {
	started := time.Date(2026, 8, 2, 12, 0, 0, 0, time.UTC)
	oldOutput := ""
	existing := []currentAgentTraceRow{{
		id: objectids.ObjectIDFromTestNumber(71), messageGroupID: objectids.MessageIDFromTestNumber(9), kind: "tool_call", runID: "tool-run",
		startedAt: &started, hasVisibleContent: true, toolName: "child-agent",
		toolOutput: &oldOutput,
		attrs: map[string]any{
			"metadata": map[string]any{
				"parent_agent_name": "orchestrator",
				"parent_agent_path": []any{
					map[string]any{"name": "orchestrator", "call_id": "outer-call"},
				},
			},
		},
	}}
	delta := currentAgentTraceDelta{toolCalls: []currentAgentToolCall{{
		key: "tool-run",
		entry: map[string]any{
			"tool_name":        "child-agent",
			"tool_run_id":      "tool-run",
			"run_id":           "tool-run",
			"tool_inputs":      map[string]any{"task": "inspect"},
			"tool_output":      "done",
			"finish_reason":    "stop",
			"timestamp_start":  started.Format(time.RFC3339Nano),
			"timestamp_finish": started.Add(time.Second).Format(time.RFC3339Nano),
			"metadata": map[string]any{
				"parent_agent_name":    "orchestrator",
				"parent_agent_call_id": "outer-call",
				"parent_agent_path": []any{
					map[string]any{"name": "orchestrator", "call_id": "outer-call"},
				},
			},
		},
	}}}

	desired, err := mergeCurrentAgentTraceRows(objectids.MessageIDFromTestNumber(9), existing, delta)
	if err != nil {
		t.Fatal(err)
	}
	if len(desired) != 1 {
		t.Fatalf("tool start/end became %d rows", len(desired))
	}
	row := desired[0]
	if row.runID != "tool-run" || row.parentAgentName != "orchestrator" ||
		row.parentAgentCallID != "outer-call" || row.toolOutput == nil ||
		*row.toolOutput != "done" || row.finishedAt == nil ||
		row.finishReason != "stop" {
		t.Fatalf("tool completion mapping changed: %#v", row)
	}
	metadata := currentAgentMap(row.attrs, "metadata")
	if metadata["parent_agent_name"] != "orchestrator" ||
		metadata["parent_agent_call_id"] != "outer-call" {
		t.Fatalf("nested agent lineage was lost: %#v", row.attrs)
	}
}

func TestCurrentAgentHITLReplayDedupUsesCompletionEpochs(t *testing.T) {
	base := func(runID string, output any) currentAgentToolCall {
		return currentAgentToolCall{key: runID, entry: map[string]any{
			"tool_name":   "child-agent",
			"tool_run_id": runID,
			"tool_inputs": map[string]any{
				"task":           "review",
				"hitl_decisions": []any{map[string]any{"action": runID}},
			},
			"metadata": map[string]any{
				"parent_agent_name": "orchestrator",
				"checkpoint_ns":     "child-agent:" + runID,
			},
			"tool_output": output,
		}}
	}
	values := []currentAgentToolCall{
		base("replay-1", nil),
		base("replay-2", ""),
		base("completed-1", "first result"),
		base("completed-2", "second result"),
	}

	deduped := dedupeCurrentAgentToolCalls(values)
	if len(deduped) != 2 {
		t.Fatalf("two genuine invocations became %d rows: %#v", len(deduped), deduped)
	}
	if deduped[0].key != "completed-1" || deduped[1].key != "completed-2" {
		t.Fatalf("HITL replay survivor changed: %#v", deduped)
	}
}

func TestCurrentAgentHITLDedupKeepsParallelRootInstancesSeparate(t *testing.T) {
	call := func(runID, childThread string) currentAgentToolCall {
		return currentAgentToolCall{key: runID, entry: map[string]any{
			"tool_name":   "child-agent",
			"tool_run_id": runID,
			"tool_inputs": map[string]any{"task": "same"},
			"metadata": map[string]any{
				"parent_agent_name": "orchestrator",
				"child_thread_id":   childThread,
			},
		}}
	}
	deduped := dedupeCurrentAgentToolCalls([]currentAgentToolCall{
		call("parallel-a", "thread-a"),
		call("parallel-b", "thread-b"),
	})
	if len(deduped) != 2 {
		t.Fatalf("parallel root instances collapsed: %#v", deduped)
	}
}

func TestCurrentAgentThinkingDeltaReplacesRunAndPreservesSeparateRuns(t *testing.T) {
	old := []map[string]any{
		{"tool_run_id": "thinking-a", "text": "old"},
		{"tool_run_id": "thinking-b", "text": "other"},
	}
	merged, mergeErr := mergeCurrentAgentThinkingSteps(old, []map[string]any{
		{"tool_run_id": "thinking-a", "text": "new", "thinking": "private"},
	})
	if mergeErr != nil {
		t.Fatal(mergeErr)
	}
	if len(merged) != 2 || merged[0]["text"] != "new" || merged[1]["text"] != "other" {
		t.Fatalf("thinking delta accumulation changed: %#v", merged)
	}
	rows, err := mergeCurrentAgentTraceRows(objectids.MessageIDFromTestNumber(7), nil, currentAgentTraceDelta{
		thinkingSteps: merged,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].kind != "thinking_step" ||
		rows[0].thinking == nil || *rows[0].thinking != "private" {
		t.Fatalf("thinking row mapping changed: %#v", rows)
	}
}

// chunkedToolOutputEvent renders one chunk exactly as a worker emits it: an
// ordinary node event, bound to the same turn as the partial messages around
// it, whose content is a slice of one tool call's output.
func chunkedToolOutputEvent(t *testing.T, chunk nodeevent.ToolOutputChunk) json.RawMessage {
	t.Helper()
	metadata, err := nodeevent.EncodeToolOutputChunkMetadata(chunk)
	if err != nil {
		t.Fatalf("encode chunk metadata: %v", err)
	}
	raw, err := json.Marshal(map[string]any{
		"type":                 nodeevent.ToolOutputChunkEventType,
		"stream_id":            "10000000-0000-4000-8000-000000000001",
		"message_id":           "20000000-0000-4000-8000-000000000001",
		"execution_generation": "30000000-0000-4000-8000-000000000001",
		"sio_event":            "chat_predict",
		"content":              chunk.Text,
		"response_metadata":    json.RawMessage(metadata),
	})
	if err != nil {
		t.Fatalf("encode chunk event: %v", err)
	}
	return raw
}

// A tool result too large for one output frame arrives as chunks and is
// REASSEMBLED onto the row (#956) — and the completed tool call, which carries
// the count and the digest instead of the text, must not wipe it out.
func TestCurrentAgentTraceReassemblesChunkedToolOutput(t *testing.T) {
	output := ""
	for range 4_000 {
		output += "AUTOTESTMED the quick brown fox jumps over the lazy dog 0123456789\n"
	}
	chunks, err := nodeevent.SplitToolOutput("tool-run", output)
	if err != nil {
		t.Fatalf("split tool output: %v", err)
	}
	if len(chunks) < 3 {
		t.Fatalf("this case needs a multi-chunk output; got %d", len(chunks))
	}

	started := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	empty := ""
	rows := []currentAgentTraceRow{{
		id: objectids.ObjectIDFromTestNumber(71), messageGroupID: objectids.MessageIDFromTestNumber(9), kind: "tool_call", runID: "tool-run",
		startedAt: &started, hasVisibleContent: true, toolName: "read_file",
		toolOutput: &empty,
	}}

	for _, chunk := range chunks {
		delta, recognized, err := decodeCurrentAgentTraceDelta(chunkedToolOutputEvent(t, chunk))
		if err != nil || !recognized {
			t.Fatalf("chunk %d: recognized=%t err=%v", chunk.Index, recognized, err)
		}
		if delta.outputChunk == nil || delta.outputChunk.Index != chunk.Index {
			t.Fatalf("chunk %d did not decode as a chunk delta: %#v", chunk.Index, delta)
		}
		desired, err := mergeCurrentAgentTraceRows(objectids.MessageIDFromTestNumber(9), rows, delta)
		if err != nil {
			t.Fatalf("merge chunk %d: %v", chunk.Index, err)
		}
		if len(desired) != 1 {
			t.Fatalf("a chunk created %d rows", len(desired))
		}
		rows = []currentAgentTraceRow{desired[0]}
		rows[0].id = objectids.ObjectIDFromTestNumber(71)
	}
	if rows[0].toolOutput == nil || *rows[0].toolOutput != output {
		t.Fatalf("the reassembled output is %d bytes, want %d",
			len(stringOrEmpty(rows[0].toolOutput)), len(output))
	}

	// RE-PROJECTING an already-applied chunk must be a no-op: node events are
	// replayable, and a blind append would duplicate the text.
	replay, _, err := decodeCurrentAgentTraceDelta(chunkedToolOutputEvent(t, chunks[0]))
	if err != nil {
		t.Fatal(err)
	}
	afterReplay, err := mergeCurrentAgentTraceRows(objectids.MessageIDFromTestNumber(9), rows, replay)
	if err != nil {
		t.Fatal(err)
	}
	if afterReplay[0].toolOutput == nil || *afterReplay[0].toolOutput != output {
		t.Fatalf("replaying a chunk changed the output (%d bytes, want %d)",
			len(stringOrEmpty(afterReplay[0].toolOutput)), len(output))
	}

	// The COMPLETED call names the chunk count and digest and carries no text.
	// The row must keep what the chunks delivered and record that it is whole.
	completion := currentAgentTraceDelta{
		streamID:            "10000000-0000-4000-8000-000000000001",
		messageID:           "20000000-0000-4000-8000-000000000001",
		executionGeneration: "30000000-0000-4000-8000-000000000001",
		sioEvent:            "chat_predict",
		toolCalls: []currentAgentToolCall{{
			key: "tool-run",
			entry: map[string]any{
				"tool_name": "read_file", "tool_run_id": "tool-run", "run_id": "tool-run",
				"tool_output":      "",
				"finish_reason":    "stop",
				"timestamp_start":  started.Format(time.RFC3339Nano),
				"timestamp_finish": started.Add(time.Second).Format(time.RFC3339Nano),
				"tool_output_chunks": map[string]any{
					"total":              int64(len(chunks)),
					"tool_output_sha256": nodeevent.ToolOutputDigest(output),
				},
			},
		}},
	}
	desired, err := mergeCurrentAgentTraceRows(objectids.MessageIDFromTestNumber(9), rows, completion)
	if err != nil {
		t.Fatal(err)
	}
	if desired[0].toolOutput == nil || *desired[0].toolOutput != output {
		t.Fatalf("the completed call dropped the reassembled output (%d bytes, want %d)",
			len(stringOrEmpty(desired[0].toolOutput)), len(output))
	}
	if desired[0].finishReason != "stop" || desired[0].finishedAt == nil {
		t.Fatalf("the completion did not land: %#v", desired[0])
	}
	progress := currentAgentMap(desired[0].attrs, "tool_output_chunks")
	if complete, _ := progress["complete"].(bool); !complete {
		t.Fatalf("a whole reassembled output was not recorded as complete: %#v", progress)
	}
}

// A chunk that never arrives leaves a row that SAYS the output is partial,
// rather than one that looks like a complete short result.
func TestCurrentAgentTraceMarksAnIncompleteChunkedOutput(t *testing.T) {
	output := ""
	for range 4_000 {
		output += "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"
	}
	chunks, err := nodeevent.SplitToolOutput("tool-run", output)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	empty := ""
	rows := []currentAgentTraceRow{{
		id: objectids.ObjectIDFromTestNumber(71), messageGroupID: objectids.MessageIDFromTestNumber(9), kind: "tool_call", runID: "tool-run",
		startedAt: &started, hasVisibleContent: true, toolName: "read_file",
		toolOutput: &empty,
	}}
	// Everything but the last chunk.
	for _, chunk := range chunks[:len(chunks)-1] {
		delta, _, err := decodeCurrentAgentTraceDelta(chunkedToolOutputEvent(t, chunk))
		if err != nil {
			t.Fatal(err)
		}
		desired, err := mergeCurrentAgentTraceRows(objectids.MessageIDFromTestNumber(9), rows, delta)
		if err != nil {
			t.Fatal(err)
		}
		rows = []currentAgentTraceRow{desired[0]}
		rows[0].id = objectids.ObjectIDFromTestNumber(71)
	}
	completion := currentAgentTraceDelta{
		toolCalls: []currentAgentToolCall{{
			key: "tool-run",
			entry: map[string]any{
				"tool_name": "read_file", "tool_run_id": "tool-run", "run_id": "tool-run",
				"tool_output": "",
				"tool_output_chunks": map[string]any{
					"total":              int64(len(chunks)),
					"tool_output_sha256": nodeevent.ToolOutputDigest(output),
				},
			},
		}},
	}
	desired, err := mergeCurrentAgentTraceRows(objectids.MessageIDFromTestNumber(9), rows, completion)
	if err != nil {
		t.Fatal(err)
	}
	progress := currentAgentMap(desired[0].attrs, "tool_output_chunks")
	if complete, _ := progress["complete"].(bool); complete {
		t.Fatalf("a short output was recorded as complete: %#v", progress)
	}
	if desired[0].toolOutput == nil || len(*desired[0].toolOutput) >= len(output) {
		t.Fatalf("the partial output was not kept as what it is: %#v", progress)
	}
}

func stringOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// #984: A NUL IN A CHUNK MUST NOT POISON THE ROW.
//
// Every inline tool output goes through `sanitizeCurrentAgentJSON` on its way
// in. A CHUNK does not: `DecodeToolOutputChunk` checks only that the text is
// valid UTF-8, and `\x00` is. A python tool that returned a large result
// containing one therefore reached the `UPDATE ... SET tool_output` as-is,
// Postgres answered `invalid byte sequence for encoding "UTF8": 0x00`, and the
// node event was rejected NON-RETRYABLY — so every replay was rejected the
// same way and the turn could not be recovered, over one invisible byte.
//
// The text is stripped instead, and the row SAYS so: the producer hashed the
// bytes it sent, NUL included, so the digest can no longer be the completeness
// test and the chunk arithmetic takes over.
func TestCurrentAgentTraceStripsANULFromAChunkedToolOutput(t *testing.T) {
	const withNUL = "before\x00after"
	chunk := nodeevent.ToolOutputChunk{
		ToolCallID: "tool-run",
		Index:      0,
		Total:      1,
		Digest:     nodeevent.ToolOutputDigest(withNUL),
		Text:       withNUL,
	}
	delta, recognized, err := decodeCurrentAgentTraceDelta(chunkedToolOutputEvent(t, chunk))
	if err != nil || !recognized {
		t.Fatalf("recognized=%t err=%v", recognized, err)
	}

	started := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	empty := ""
	rows := []currentAgentTraceRow{{
		id: objectids.ObjectIDFromTestNumber(71), messageGroupID: objectids.MessageIDFromTestNumber(9), kind: "tool_call", runID: "tool-run",
		startedAt: &started, hasVisibleContent: true, toolName: "read_file",
		toolOutput: &empty,
	}}
	desired, err := mergeCurrentAgentTraceRows(objectids.MessageIDFromTestNumber(9), rows, delta)
	if err != nil {
		t.Fatalf("merge chunk: %v", err)
	}
	got := stringOrEmpty(desired[0].toolOutput)
	if strings.Contains(got, "\x00") {
		t.Fatalf("the NUL reached the row: %q", got)
	}
	if got != "beforeafter" {
		t.Fatalf("tool_output = %q, want the text with the NUL removed", got)
	}
	progress := currentAgentMap(desired[0].attrs, "tool_output_chunks")
	if sanitized, _ := progress["sanitized"].(bool); !sanitized {
		t.Fatalf("the row must record that the text was sanitized: %#v", progress)
	}
	// Every chunk arrived, so the output is whole — the digest cannot say so
	// any more, and reporting it INCOMPLETE would be a second defect standing
	// in for the first.
	if complete, _ := progress["complete"].(bool); !complete {
		t.Fatalf("a fully delivered sanitized output must still be complete: %#v", progress)
	}

	// THE CARRY HALF. The completed call carries no text of its own, so the
	// row's accumulated value is moved onto it — and must arrive there clean.
	completion := currentAgentTraceDelta{
		streamID:            "10000000-0000-4000-8000-000000000001",
		messageID:           "20000000-0000-4000-8000-000000000001",
		executionGeneration: "30000000-0000-4000-8000-000000000001",
		sioEvent:            "chat_predict",
		toolCalls: []currentAgentToolCall{{
			key: "tool-run",
			entry: map[string]any{
				"tool_name": "read_file", "tool_run_id": "tool-run", "run_id": "tool-run",
				"tool_output":      "",
				"finish_reason":    "stop",
				"timestamp_start":  started.Format(time.RFC3339Nano),
				"timestamp_finish": started.Add(time.Second).Format(time.RFC3339Nano),
				"tool_output_chunks": map[string]any{
					"total":              int64(1),
					"tool_output_sha256": chunk.Digest,
				},
			},
		}},
	}
	carried := []currentAgentTraceRow{desired[0]}
	carried[0].id = objectids.ObjectIDFromTestNumber(71)
	after, err := mergeCurrentAgentTraceRows(objectids.MessageIDFromTestNumber(9), carried, completion)
	if err != nil {
		t.Fatal(err)
	}
	if out := stringOrEmpty(after[0].toolOutput); strings.Contains(out, "\x00") || out != "beforeafter" {
		t.Fatalf("the completed call's output = %q, want the sanitized text", out)
	}
}

// Demo issue 6: the native worker now names the frozen toolkit row id beside
// the toolkit name on a tool frame. The id passes the metadata allowlist and
// reaches the tool-call record; a value that is not a positive whole number is
// dropped rather than stored.
func TestCurrentAgentToolCallAttrsCarryTheWorkersToolkitID(t *testing.T) {
	decode := func(raw string) map[string]any {
		t.Helper()
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.UseNumber()
		var entry map[string]any
		if err := decoder.Decode(&entry); err != nil {
			t.Fatal(err)
		}
		return entry
	}
	for name, testCase := range map[string]struct {
		entry  string
		wantID objectids.ToolkitID
	}{
		"top-level metadata": {
			entry:  `{"metadata":{"toolkit_name":"my_github","toolkit_type":"github","toolkit_id":"00000000-0000-0000-0000-000000000017"}}`,
			wantID: objectids.ToolkitIDFromTestNumber(17),
		},
		"tool_meta metadata only": {
			entry:  `{"tool_meta":{"name":"get_commits","metadata":{"toolkit_name":"my_github","toolkit_type":"github","toolkit_id":"00000000-0000-0000-0000-000000000017"}}}`,
			wantID: objectids.ToolkitIDFromTestNumber(17),
		},
		"no id from an older worker": {
			entry:  `{"metadata":{"toolkit_name":"my_github","toolkit_type":"github"}}`,
			wantID: objectids.ToolkitID{},
		},
		"a number is not an id": {
			entry:  `{"metadata":{"toolkit_name":"my_github","toolkit_type":"github","toolkit_id":3}}`,
			wantID: objectids.ToolkitID{},
		},
		"fractional id": {
			entry:  `{"metadata":{"toolkit_name":"my_github","toolkit_type":"github","toolkit_id":1.5}}`,
			wantID: objectids.ToolkitID{},
		},
		"canonical text only": {
			entry:  `{"metadata":{"toolkit_name":"my_github","toolkit_type":"github","toolkit_id":"17"}}`,
			wantID: objectids.ToolkitID{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			attrs := currentAgentToolCallAttrs(decode(testCase.entry))
			if got := currentAgentToolkitAttr(attrs, "toolkit_name"); got != "my_github" {
				t.Fatalf("toolkit_name = %q, want my_github", got)
			}
			if got := currentAgentToolkitIDAttr(attrs); got != testCase.wantID {
				t.Fatalf("toolkit id = %s, want %s", got, testCase.wantID)
			}
			// The attrs survive a jsonb round trip as float64; the id must too.
			encoded, err := json.Marshal(attrs)
			if err != nil {
				t.Fatal(err)
			}
			var roundTripped map[string]any
			if err := json.Unmarshal(encoded, &roundTripped); err != nil {
				t.Fatal(err)
			}
			if got := currentAgentToolkitIDAttr(roundTripped); got != testCase.wantID {
				t.Fatalf("toolkit id after a round trip = %s, want %s", got, testCase.wantID)
			}
		})
	}
}

// TestToolCallAttrsCarryTheClientContractKeys pins the writer to what client
// contract 1.1 types on MessageTraceStep.attrs: a reloaded transcript draws a
// tool chip from `metadata.toolkit_name`, `metadata.parent_agent_name` and
// `tool_meta.name`/`display_name` without a detail fetch, so the writer must
// keep producing exactly those keys.
func TestToolCallAttrsCarryTheClientContractKeys(t *testing.T) {
	attrs := currentAgentToolCallAttrs(map[string]any{
		"metadata": map[string]any{
			"toolkit_name":      "github",
			"toolkit_type":      "github",
			"display_name":      "List issues",
			"original_name":     "list_issues",
			"parent_agent_name": "Researcher",
			"unlisted_key":      "dropped",
		},
		"tool_meta": map[string]any{"name": "github___list_issues", "display_name": "List issues"},
	})
	metadata, _ := attrs["metadata"].(map[string]any)
	for key, want := range map[string]string{
		"toolkit_name": "github", "toolkit_type": "github", "display_name": "List issues",
		"original_name": "list_issues", "parent_agent_name": "Researcher",
	} {
		if metadata[key] != want {
			t.Errorf("attrs.metadata.%s = %#v, want %q", key, metadata[key], want)
		}
	}
	if _, present := metadata["unlisted_key"]; present {
		t.Errorf("attrs.metadata kept a key outside the allowlist: %#v", metadata)
	}
	toolMeta, _ := attrs["tool_meta"].(map[string]any)
	if toolMeta["name"] != "github___list_issues" || toolMeta["display_name"] != "List issues" {
		t.Errorf("attrs.tool_meta = %#v, want name and display_name", toolMeta)
	}
}

// Issue 1066: a tool call that paused for the user is stored as a pause, not
// as a failure. The current worker sends `finish_reason: awaiting_approval`
// with no error; a worker built before the fix sent the LangGraph interrupt's
// repr as the error with `finish_reason: error`, and that shape is recognised
// too so a mixed-version rollout stores the same row.
func TestCurrentAgentPausedToolCallIsNotStoredAsAnError(t *testing.T) {
	started := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		entry      map[string]any
		wantReason string
	}{
		"current worker": {
			entry: map[string]any{
				"finish_reason": "awaiting_approval",
				"error":         nil,
				"pause":         map[string]any{"interrupt_id": "hitl_abc", "guardrail_type": "sensitive_tool", "tool_args": map[string]any{"x": 1}},
			},
			wantReason: "awaiting_approval",
		},
		"clarifying question": {
			entry:      map[string]any{"finish_reason": "awaiting_input", "error": nil},
			wantReason: "awaiting_input",
		},
		// The pre-fix worker's error is _trace_text(GraphInterrupt(...)):
		// json.dumps(str(exc)), so the text keeps its JSON quotes. These
		// fixtures are that function's real output (worker on main before
		// issue 1066), not a hand-written repr.
		"pre-fix worker": {
			entry: map[string]any{
				"finish_reason": "error",
				"error":         "\"(Interrupt(value={'type': 'hitl', 'interrupt_id': 'hitl_abc', 'guardrail_type': 'sensitive_tool', 'tool_args': {'secret': 1}}, id='x'),)\"",
			},
			wantReason: "awaiting_approval",
		},
		"pre-fix worker clarifying question": {
			entry: map[string]any{
				"finish_reason": "error",
				"error":         "\"(Interrupt(value={'type': 'hitl', 'interrupt_id': 'hitl_q', 'guardrail_type': 'clarifying_question', 'question': 'Which?'}, id='x'),)\"",
			},
			wantReason: "awaiting_input",
		},
	} {
		t.Run(name, func(t *testing.T) {
			entry := map[string]any{
				"tool_name": "mock_tool_status", "tool_run_id": "run-p", "run_id": "run-p",
				"timestamp_start":  started.Format(time.RFC3339Nano),
				"timestamp_finish": started.Add(time.Second).Format(time.RFC3339Nano),
				"tool_output":      nil,
			}
			for key, value := range tc.entry {
				entry[key] = value
			}
			row, err := currentAgentToolCallToRow(objectids.MessageIDFromTestNumber(9), currentAgentToolCall{key: "run-p", entry: entry})
			if err != nil {
				t.Fatal(err)
			}
			if row.isError {
				t.Fatalf("a paused call was stored as an error: %#v", row)
			}
			if row.finishReason != tc.wantReason {
				t.Fatalf("finish_reason = %q, want %q", row.finishReason, tc.wantReason)
			}
			if pause, ok := tc.entry["pause"].(map[string]any); ok {
				stored := currentAgentMap(row.attrs, "pause")
				if stored["interrupt_id"] != pause["interrupt_id"] || stored["guardrail_type"] != pause["guardrail_type"] {
					t.Fatalf("attrs.pause = %#v", stored)
				}
				if _, leaked := stored["tool_args"]; leaked {
					t.Fatalf("attrs.pause kept a key outside its allowlist: %#v", stored)
				}
			}
		})
	}

	// A real failure is still one.
	row, err := currentAgentToolCallToRow(objectids.MessageIDFromTestNumber(9), currentAgentToolCall{key: "run-e", entry: map[string]any{
		"tool_name": "read", "tool_run_id": "run-e", "finish_reason": "error", "error": "file not found",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !row.isError || row.finishReason != "error" {
		t.Fatalf("a failed call lost its error: %#v", row)
	}
	if row.toolOutput == nil || *row.toolOutput != `{"error":"file not found"}` {
		t.Fatalf("a failed call dropped its error text from tool_output: %#v", row.toolOutput)
	}
}

// The pre-1066 interrupt recognition reads a string a tool controls: an MCP
// server or a tool wrapper can put any text in its exception. Only the exact
// shape of the old worker's HITL interrupt repr on a call the worker ended as
// an error is a pause; anything else that merely starts like one is a failure.
func TestCurrentAgentLegacyInterruptLookalikeIsStillAnError(t *testing.T) {
	for name, entry := range map[string]map[string]any{
		"tool text echoing the prefix": {
			"finish_reason": "error",
			"error":         "(Interrupt(value=boom) raised by remote server",
		},
		"quoted tool text echoing the prefix": {
			"finish_reason": "error",
			"error":         "\"(Interrupt(value={'reason': 'quota'}, id='x'),)\"",
		},
		"non-hitl interrupt value": {
			"finish_reason": "error",
			"error":         "\"(Interrupt(value={'type': 'other', 'interrupt_id': 'hitl_abc'}, id='x'),)\"",
		},
		"hitl shape on a call not ended as an error": {
			"finish_reason": "stop",
			"error":         "\"(Interrupt(value={'type': 'hitl', 'interrupt_id': 'hitl_abc'}, id='x'),)\"",
		},
	} {
		t.Run(name, func(t *testing.T) {
			full := map[string]any{"tool_name": "remote", "tool_run_id": "run-l", "run_id": "run-l"}
			for key, value := range entry {
				full[key] = value
			}
			row, err := currentAgentToolCallToRow(objectids.MessageIDFromTestNumber(9), currentAgentToolCall{key: "run-l", entry: full})
			if err != nil {
				t.Fatal(err)
			}
			if !row.isError || currentAgentToolCallPauseReasons[row.finishReason] {
				t.Fatalf("a failure was stored as a pause: is_error=%v finish_reason=%q", row.isError, row.finishReason)
			}
		})
	}
}

func TestCurrentAgentTraceDisplayTargetAndFanoutPersistence(t *testing.T) {
	t.Run("allowlisted semantic tools project bounded display_target", func(t *testing.T) {
		longPath := "references/" + strings.Repeat("a", 300) + "\x07\n.md"
		cases := []struct {
			name        string
			entry       map[string]any
			wantTarget  string
			wantSkill   string
			wantAgentTp string
		}{
			{
				name: "load_skill",
				entry: map[string]any{
					"tool_name":   "load_skill",
					"tool_inputs": map[string]any{"skill": "w3a-multi-artifact-skill", "secret": "redacted-fixture-value"},
				},
				wantTarget: "w3a-multi-artifact-skill",
				wantSkill:  "w3a-multi-artifact-skill",
			},
			{
				name: "read_skill_file_truncates_and_strips_ctrl",
				entry: map[string]any{
					"tool_name":   "read_skill_file",
					"tool_inputs": map[string]any{"skill": "w3a-multi-artifact-skill", "path": longPath},
				},
				wantTarget: "references/" + strings.Repeat("a", 245),
				wantSkill:  "w3a-multi-artifact-skill",
			},
			{
				name: "run_skill_script",
				entry: map[string]any{
					"tool_name":   "run_skill_script",
					"tool_inputs": map[string]any{"skill": "w3a-multi-artifact-skill", "script_path": "scripts/generate_artifacts.py"},
				},
				wantTarget: "scripts/generate_artifacts.py",
				wantSkill:  "w3a-multi-artifact-skill",
			},
			{
				name: "read_project_context",
				entry: map[string]any{
					"tool_name":   "read_project_context",
					"tool_inputs": map[string]any{"entry_path": "architecture/payments.md"},
				},
				wantTarget: "architecture/payments.md",
			},
			{
				name: "spawn_agent",
				entry: map[string]any{
					"tool_name":   "spawn_agent",
					"tool_inputs": map[string]any{"label": "fallback", "profile": map[string]any{"name": "Skills Finder"}},
				},
				wantTarget: "Skills Finder",
			},
			{
				name: "launch_capability_serde_completed_path",
				entry: map[string]any{
					"tool_name":   "launch_capability",
					"tool_inputs": map[string]any{"kind": "pipeline", "id": 42, "task": "ignore"},
					"tool_output": `{"Completed":{"output":"done","parent_agent_path":["orchestrator","Release Gate Pipeline"]}}`,
				},
				wantTarget:  "Release Gate Pipeline",
				wantAgentTp: "pipeline",
			},
			{
				name: "launch_capability_id_fallback",
				entry: map[string]any{
					"tool_name":   "launch_capability",
					"tool_inputs": map[string]any{"kind": "agent", "id": "00000000-0000-0000-0000-000000000007", "task": "secret prompt"},
				},
				wantTarget:  "agent 00000000-0000-0000-0000-000000000007",
				wantAgentTp: "application",
			},
			{
				// A number is no id any more: no target is made of it.
				name: "launch_capability_number_id_is_no_target",
				entry: map[string]any{
					"tool_name":   "launch_capability",
					"tool_inputs": map[string]any{"kind": "agent", "id": 7, "task": "secret prompt"},
				},
				wantTarget:  "",
				wantAgentTp: "application",
			},
			{
				name: "launch_capability_refusal_name_fallback",
				entry: map[string]any{
					"tool_name":   "launch_capability",
					"tool_inputs": map[string]any{"kind": "agent", "id": 1, "task": "run"},
					"tool_output": `{"admitted":false,"name":"w3a-saved-analyst","refusal_code":"DELEGATION_REFUSED"}`,
				},
				wantTarget:  "w3a-saved-analyst",
				wantAgentTp: "application",
			},
			{
				name: "launch_capability_refusal_entity_name_fallback",
				entry: map[string]any{
					"tool_name":   "launch_capability",
					"tool_inputs": map[string]any{"kind": "pipeline", "id": 3, "task": "run"},
					"tool_output": `{"admitted":false,"entity_name":"release-gate","refusal_code":"DELEGATION_REFUSED"}`,
				},
				wantTarget:  "release-gate",
				wantAgentTp: "pipeline",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				attrs := currentAgentToolCallAttrs(tc.entry)
				tm := currentAgentMap(attrs, "tool_meta")
				if got := currentAgentString(tm["display_target"]); got != tc.wantTarget {
					t.Fatalf("display_target = %q, want %q", got, tc.wantTarget)
				}
				if tc.wantSkill != "" {
					if got := currentAgentString(tm["loaded_skill"]); got != tc.wantSkill {
						t.Fatalf("loaded_skill = %q, want %q", got, tc.wantSkill)
					}
				}
				if tc.wantAgentTp != "" {
					if got := currentAgentString(tm["agent_type"]); got != tc.wantAgentTp {
						t.Fatalf("agent_type = %q, want %q", got, tc.wantAgentTp)
					}
				}
			})
		}
	})

	t.Run("non_semantic tools do not leak tool_inputs into attrs", func(t *testing.T) {
		for _, tool := range []string{"run_code", "http_request"} {
			attrs := currentAgentToolCallAttrs(map[string]any{
				"tool_name": tool,
				"tool_inputs": map[string]any{
					"skill":      "should-not-copy",
					"path":       "/etc/passwd",
					"code":       "print(1)",
					"headers":    map[string]any{"Authorization": "Bearer secret"},
					"entry_path": "nope",
				},
			})
			tm := currentAgentMap(attrs, "tool_meta")
			if _, leaked := tm["display_target"]; leaked {
				t.Fatalf("%s leaked display_target into attrs.tool_meta: %#v", tool, tm)
			}
		}
	})

	t.Run("semantic tool with empty target stamps display_target key to skip legacy fallback", func(t *testing.T) {
		attrs := currentAgentToolCallAttrs(map[string]any{
			"tool_name":   "list_skills",
			"tool_inputs": map[string]any{},
		})
		tm := currentAgentMap(attrs, "tool_meta")
		raw, exists := tm["display_target"]
		if !exists {
			t.Fatalf("expected display_target sentinel key for semantic tool list_skills, got %#v", tm)
		}
		if raw != "" {
			t.Fatalf("display_target = %#v, want empty string", raw)
		}
	})

	t.Run("fanout_v1 metadata preserves bounded display fields and drops unknown fields", func(t *testing.T) {
		attrs := currentAgentToolCallAttrs(map[string]any{
			"tool_name": "worker",
			"metadata": map[string]any{
				"node_type": "fanout_member",
				"fanout_v1": map[string]any{
					"kind":            "map",
					"node":            "fan_node",
					"member":          "left",
					"activation":      "act-123",
					"ordinal":         1,
					"total":           3,
					"join":            "append",
					"destination":     "results",
					"max_concurrency": 2,
					"extra_leak":      "drop-me",
				},
			},
		})
		md := currentAgentMap(attrs, "metadata")
		if md["node_type"] != "fanout_member" {
			t.Fatalf("node_type = %#v, want fanout_member", md["node_type"])
		}
		fanout := currentAgentMap(md, "fanout_v1")
		if fanout["kind"] != "map" || fanout["node"] != "fan_node" || fanout["ordinal"] != int64(1) || fanout["total"] != int64(3) ||
			fanout["join"] != "append" || fanout["destination"] != "results" || fanout["max_concurrency"] != int64(2) {
			t.Fatalf("unexpected normalized fanout_v1 = %#v", fanout)
		}
		if _, leaked := fanout["extra_leak"]; leaked {
			t.Fatalf("fanout_v1 kept unknown key: %#v", fanout)
		}
	})
}

func TestCurrentAgentThinkingStepFlagsHasThinking(t *testing.T) {
	finalOnly, err := currentAgentThinkingStepToRow(objectids.MessageIDFromTestNumber(9), map[string]any{
		"tool_run_id": "llm-final",
		"type":        "ChatGeneration",
		"text":        "Final answer",
		"thinking":    "   ",
	})
	if err != nil {
		t.Fatal(err)
	}
	if flag, ok := finalOnly.attrs["has_thinking"].(bool); !ok || flag {
		t.Fatalf("final-only thinking_step has_thinking = %#v, want false", finalOnly.attrs["has_thinking"])
	}

	withThought, err := currentAgentThinkingStepToRow(objectids.MessageIDFromTestNumber(9), map[string]any{
		"tool_run_id": "llm-thought",
		"type":        "ChatGeneration",
		"text":        "",
		"thinking":    "Compare candidate skills before invoking tool.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if flag, ok := withThought.attrs["has_thinking"].(bool); !ok || !flag {
		t.Fatalf("reasoning thinking_step has_thinking = %#v, want true", withThought.attrs["has_thinking"])
	}
}

func TestCurrentAgentToolErrorPreservesRedactedDescription(t *testing.T) {
	started := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	rawErr := `request failed: Bearer sk-secret1234567890 against http://elitea-main:9446/internal/run with SELECT * FROM users WHERE id = 1
Traceback (most recent call last):
  File "app.py", line 42, in run
    raise RuntimeError("boom")`
	row, err := currentAgentToolCallToRow(objectids.MessageIDFromTestNumber(9), currentAgentToolCall{
		key: "call-err-1",
		entry: map[string]any{
			"tool_name":        "http_fetch",
			"tool_run_id":      "call-err-1",
			"run_id":           "call-err-1",
			"finish_reason":    "error",
			"error":            rawErr,
			"tool_output":      `{"error":"` + strings.ReplaceAll(strings.ReplaceAll(rawErr, "\n", "\\n"), `"`, `\"`) + `","status":"error"}`,
			"timestamp_start":  started.Format(time.RFC3339Nano),
			"timestamp_finish": started.Add(time.Second).Format(time.RFC3339Nano),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !row.isError || row.toolOutput == nil {
		t.Fatalf("expected error row with preserved toolOutput, got %#v", row)
	}
	out := *row.toolOutput
	for _, secret := range []string{"sk-secret1234567890", "elitea-main:9446", "SELECT * FROM users", "File \"app.py\""} {
		if strings.Contains(out, secret) {
			t.Fatalf("toolOutput leaked sensitive detail %q: %s", secret, out)
		}
	}
	for _, marker := range []string{"[REDACTED]", "[REDACTED_INTERNAL_URL]", "[REDACTED_SQL]", "[REDACTED_STACK_TRACE]"} {
		if !strings.Contains(out, marker) {
			t.Fatalf("toolOutput missing redaction marker %q: %s", marker, out)
		}
	}
	// Fallback when worker only populated entry["error"] without tool_output.
	fallbackRow, err := currentAgentToolCallToRow(objectids.MessageIDFromTestNumber(9), currentAgentToolCall{
		key: "call-err-2",
		entry: map[string]any{
			"tool_name":        "query_db",
			"tool_run_id":      "call-err-2",
			"run_id":           "call-err-2",
			"finish_reason":    "error",
			"error":            "connection refused to postgres://user:pass@localhost:5432/db",
			"timestamp_start":  started.Format(time.RFC3339Nano),
			"timestamp_finish": started.Add(time.Second).Format(time.RFC3339Nano),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if fallbackRow.toolOutput == nil || strings.Contains(*fallbackRow.toolOutput, "user:pass@localhost") || !strings.Contains(*fallbackRow.toolOutput, "[REDACTED_DSN]") {
		t.Fatalf("fallback error output invalid: %#v", fallbackRow.toolOutput)
	}

	// Reconstruct must keep redacted error summary instead of collapsing to bare "error".
	_, _ = fallbackRow, row
	tools, _ := reconstructCurrentAgentTrace([]currentAgentTraceRow{{
		kind:         "tool_call",
		runID:        "call-err-1",
		toolName:     "http_fetch",
		isError:      true,
		toolOutput:   row.toolOutput,
		finishReason: "error",
	}})
	if len(tools) != 1 {
		t.Fatalf("expected 1 tool call, got %d", len(tools))
	}
	reconstructedErr, _ := tools[0].entry["error"].(string)
	if reconstructedErr == "" || reconstructedErr == "error" {
		t.Fatalf("reconstructed error collapsed: %q", reconstructedErr)
	}
}

// A personal access token (issue 2960) in a tool error is redacted whole.
func TestToolErrorTextRedactsAPersonalAccessToken(t *testing.T) {
	cleaned := sanitizeToolErrorText("upstream refused elitea_pat_42_q3Vt0bJx8yK2pZ5cR7nL1wE9sF4hD6gA0mT3vU8iO2k as expired")
	if strings.Contains(cleaned, "elitea_pat_") || strings.Contains(cleaned, "q3Vt0bJx8yK2") {
		t.Fatalf("sanitizeToolErrorText kept the token: %q", cleaned)
	}
}

func TestCurrentAgentToolErrorRedactsBareJWTAndJSONKeyedSecrets(t *testing.T) {
	started := time.Date(2026, 12, 7, 12, 5, 0, 0, time.UTC)
	jwt := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U"
	embedded := `upstream failed ` + jwt + ` payload={"api_key":"topsecret_val","access_token":"tok_abc123"}`
	payload, err := json.Marshal(map[string]any{
		"status":  "error",
		"message": embedded,
		"details": map[string]any{
			"api_key":       "raw_api_key_sentinel",
			"token":         "shorttok",
			"Authorization": "custom_opaque_header",
			"refresh_token": "refresh_sentinel_99",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	row, err := currentAgentToolCallToRow(objectids.MessageIDFromTestNumber(9), currentAgentToolCall{
		key: "call-err-jwt",
		entry: map[string]any{
			"tool_name":        "http_fetch",
			"tool_run_id":      "call-err-jwt",
			"run_id":           "call-err-jwt",
			"finish_reason":    "error",
			"error":            embedded,
			"tool_output":      string(payload),
			"timestamp_start":  started.Format(time.RFC3339Nano),
			"timestamp_finish": started.Add(time.Second).Format(time.RFC3339Nano),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if row.toolOutput == nil {
		t.Fatal("expected sanitized toolOutput")
	}
	out := *row.toolOutput
	for _, sentinel := range []string{
		jwt,
		"topsecret_val",
		"tok_abc123",
		"raw_api_key_sentinel",
		"shorttok",
		"custom_opaque_header",
		"refresh_sentinel_99",
	} {
		if strings.Contains(out, sentinel) {
			t.Fatalf("toolOutput leaked sensitive detail %q: %s", sentinel, out)
		}
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("toolOutput invalid JSON: %v (%s)", err, out)
	}
	details, _ := parsed["details"].(map[string]any)
	for _, key := range []string{"api_key", "token", "Authorization", "refresh_token"} {
		if details[key] != "[REDACTED]" {
			t.Fatalf("expected details[%q] to be [REDACTED], got %#v", key, details[key])
		}
	}
}

func TestWave5BPipelineAndFanoutTraceContracts(t *testing.T) {
	t.Run("fanout_v1 normalizes optional join destination and max_concurrency", func(t *testing.T) {
		attrs := currentAgentToolCallAttrs(map[string]any{
			"tool_name": "map_worker",
			"metadata": map[string]any{
				"fanout_v1": map[string]any{
					"kind":            "map",
					"node":            "map_1",
					"member":          "0",
					"activation":      "9f2c4e1a7b3d5f60",
					"ordinal":         1,
					"total":           4,
					"join":            "keyed",
					"destination":     "results",
					"max_concurrency": 3,
				},
			},
		})
		fanout := currentAgentMap(currentAgentMap(attrs, "metadata"), "fanout_v1")
		if fanout["join"] != "keyed" || fanout["destination"] != "results" || fanout["max_concurrency"] != int64(3) {
			t.Fatalf("unexpected fanout_v1 = %#v", fanout)
		}
	})

	t.Run("pipeline_node_v1, fanout_summary_v1, pipeline_state_v1, code_result_v1 allowlisted and validated", func(t *testing.T) {
		pnMd := map[string]any{
			"node_type":      "router",
			"langgraph_node": "route_1",
			"original_name":  "route_1",
			"pipeline_node_v1": map[string]any{
				"revision":        1,
				"node_type":       "router",
				"node_id":         "route_1",
				"selected_branch": "fast",
				"target_node":     "next_step",
				"changed_keys":    []any{"router_output"},
			},
		}
		fsMd := map[string]any{
			"node_type":      "map",
			"langgraph_node": "map_1",
			"original_name":  "map_1",
			"fanout_summary_v1": map[string]any{
				"revision":        1,
				"activation":      "9f2c4e1a7b3d5f60",
				"kind":            "map",
				"node":            "map_1",
				"worker":          "item_worker",
				"worker_kind":     "llm",
				"total":           4,
				"completed":       2,
				"running":         1,
				"remaining":       1,
				"paused":          0,
				"failed":          0,
				"cancelled":       0,
				"join":            "append",
				"destination":     "collected",
				"on_error":        "continue",
				"max_concurrency": 2,
			},
		}
		psMd := map[string]any{
			"node_type": "pipeline_state",
			"pipeline_state_v1": map[string]any{
				"revision":      1,
				"keys":          []any{"summary"},
				"internal_keys": []any{"messages"},
				"truncated":     false,
				"writers":       map[string]any{"summary": "llm_1"},
			},
		}
		delta := currentAgentTraceDelta{
			toolCalls: []currentAgentToolCall{
				{
					key: "pnode-1",
					entry: map[string]any{
						"tool_name":   "route_1",
						"metadata":    pnMd,
						"tool_meta":   map[string]any{"name": "route_1", "metadata": pnMd},
						"tool_output": `{"router_output":"fast"}`,
					},
				},
				{
					key: "fanout-map-9f2c4e1a7b3d5f60",
					entry: map[string]any{
						"tool_name": "map_1",
						"metadata":  fsMd,
						"tool_meta": map[string]any{"name": "map_1", "metadata": fsMd},
					},
				},
				{
					key: "pstate-1",
					entry: map[string]any{
						"tool_name":   "MyPipeline / state",
						"metadata":    psMd,
						"tool_meta":   map[string]any{"name": "MyPipeline / state", "metadata": psMd},
						"tool_output": `{"summary":"ok"}`,
					},
				},
			},
		}
		if err := validateCurrentAgentPipelineTraceDelta(delta); err != nil {
			t.Fatalf("valid pipeline trace contracts rejected: %v", err)
		}
		for _, call := range delta.toolCalls {
			row, err := currentAgentToolCallToRow(objectids.MessageIDFromTestNumber(11), call)
			if err != nil {
				t.Fatalf("row projection failed for %s: %v", call.key, err)
			}
			attrs := row.attrs
			md := currentAgentMap(attrs, "metadata")
			if len(md) == 0 {
				t.Fatalf("expected allowlisted metadata for %s", call.key)
			}
		}

		// Negative: counter invariant violation in fanout_summary_v1 fails closed.
		badFs := cloneCurrentAgentMap(fsMd)
		badSummary := cloneCurrentAgentMap(fsMd["fanout_summary_v1"].(map[string]any))
		badSummary["completed"] = 9
		badFs["fanout_summary_v1"] = badSummary
		badDelta := currentAgentTraceDelta{
			toolCalls: []currentAgentToolCall{{
				key: "fanout-bad",
				entry: map[string]any{
					"tool_name": "map_1",
					"metadata":  badFs,
					"tool_meta": map[string]any{"name": "map_1", "metadata": badFs},
				},
			}},
		}
		if err := validateCurrentAgentPipelineTraceDelta(badDelta); err == nil {
			t.Fatal("expected inconsistent fanout_summary_v1 counter sum to fail")
		}

		// Negative: omitted/empty/unknown writers entries in pipeline_state_v1 fail closed.
		for _, badWriters := range []any{
			map[string]any{},
			map[string]any{"messages": "node_1"},
			map[string]any{"__elitea_internal": "node_1"},
			map[string]any{"summary": ""},
		} {
			badPsMd := map[string]any{
				"node_type": "pipeline_state",
				"pipeline_state_v1": map[string]any{
					"revision":      1,
					"keys":          []any{"summary"},
					"internal_keys": []any{},
					"truncated":     false,
					"writers":       badWriters,
				},
			}
			badPsDelta := currentAgentTraceDelta{
				toolCalls: []currentAgentToolCall{{
					key: "ps-bad",
					entry: map[string]any{
						"tool_name":   "Pipe / state",
						"metadata":    badPsMd,
						"tool_meta":   map[string]any{"name": "Pipe / state", "metadata": badPsMd},
						"tool_output": `{"summary":"ok"}`,
					},
				}},
			}
			if err := validateCurrentAgentPipelineTraceDelta(badPsDelta); err == nil {
				t.Fatalf("expected invalid pipeline_state_v1 writers %#v to fail", badWriters)
			}
		}
	})

	t.Run("thinking step preserves node_type llm across row persistence and reload", func(t *testing.T) {
		row, err := currentAgentThinkingStepToRow(objectids.MessageIDFromTestNumber(9), map[string]any{
			"tool_run_id": "llm-step-1",
			"type":        "ChatGeneration",
			"text":        "Answer",
			"message": map[string]any{
				"response_metadata": map[string]any{
					"model_name": "gpt-4o",
					"tool_name":  "llm_node",
					"metadata": map[string]any{
						"node_type":      "llm",
						"langgraph_node": "llm_node",
						"original_name":  "llm_node",
					},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, steps := reconstructCurrentAgentTrace([]currentAgentTraceRow{row})
		if len(steps) != 1 {
			t.Fatalf("expected 1 step, got %d", len(steps))
		}
		rm := currentAgentMap(currentAgentMap(steps[0], "message"), "response_metadata")
		md := currentAgentMap(rm, "metadata")
		if md["node_type"] != "llm" || md["langgraph_node"] != "llm_node" || md["original_name"] != "llm_node" {
			t.Fatalf("reconstructed thinking metadata = %#v", md)
		}
	})

	t.Run("hardened pipeline trace validators enforce exclusivity, DeepEqual, node labels, error, multi-activation, and started_at", func(t *testing.T) {
		pnMd := map[string]any{
			"node_type":      "router",
			"langgraph_node": "route_1",
			"original_name":  "route_1",
			"pipeline_node_v1": map[string]any{
				"revision":    1,
				"node_type":   "router",
				"node_id":     "route_1",
				"target_node": "next_step",
			},
		}
		pnAltMismatch := map[string]any{
			"node_type":      "router",
			"langgraph_node": "route_1",
			"original_name":  "route_1",
			"pipeline_node_v1": map[string]any{
				"revision":    1,
				"node_type":   "router",
				"node_id":     "route_1",
				"target_node": "tampered_step",
			},
		}
		// 1. DeepEqual mismatch fails closed.
		if err := validateCurrentAgentPipelineTraceDelta(currentAgentTraceDelta{
			toolCalls: []currentAgentToolCall{{
				key: "pn-mismatch",
				entry: map[string]any{
					"tool_name":   "route_1",
					"metadata":    pnMd,
					"tool_meta":   map[string]any{"name": "route_1", "metadata": pnAltMismatch},
					"tool_output": "{}",
				},
			}},
		}); err == nil {
			t.Fatal("expected DeepEqual mismatch to fail")
		}

		// 2. Mutual exclusivity fails closed.
		mixedMd := cloneCurrentAgentMap(pnMd)
		mixedMd["pipeline_state_v1"] = map[string]any{"revision": 1, "keys": []any{}, "internal_keys": []any{}, "truncated": false}
		if err := validateCurrentAgentPipelineTraceDelta(currentAgentTraceDelta{
			toolCalls: []currentAgentToolCall{{
				key: "pn-mixed",
				entry: map[string]any{
					"tool_name":   "route_1",
					"metadata":    mixedMd,
					"tool_meta":   map[string]any{"name": "route_1", "metadata": mixedMd},
					"tool_output": "{}",
				},
			}},
		}); err == nil {
			t.Fatal("expected multiple trace contracts on one tool call to fail")
		}

		// 3. Node label mismatch fails closed.
		badLabelMd := cloneCurrentAgentMap(pnMd)
		badLabelMd["node_type"] = "decision"
		if err := validateCurrentAgentPipelineTraceDelta(currentAgentTraceDelta{
			toolCalls: []currentAgentToolCall{{
				key: "pn-label",
				entry: map[string]any{
					"tool_name":   "route_1",
					"metadata":    badLabelMd,
					"tool_meta":   map[string]any{"name": "route_1", "metadata": badLabelMd},
					"tool_output": "{}",
				},
			}},
		}); err == nil {
			t.Fatal("expected mismatched node_type label to fail")
		}

		// 4. Non-string tool_output on pipeline_node_v1 fails closed.
		if err := validateCurrentAgentPipelineTraceDelta(currentAgentTraceDelta{
			toolCalls: []currentAgentToolCall{{
				key: "pn-nonstring",
				entry: map[string]any{
					"tool_name":   "route_1",
					"metadata":    pnMd,
					"tool_meta":   map[string]any{"name": "route_1", "metadata": pnMd},
					"tool_output": map[string]any{"a": 1},
				},
			}},
		}); err == nil {
			t.Fatal("expected non-string tool_output on pipeline_node_v1 to fail")
		}

		// 5. Non-empty tool_output on fanout_summary_v1 fails closed; failed summary requires safe error + sets is_error.
		fsFailedMd := map[string]any{
			"node_type":      "map",
			"langgraph_node": "map_1",
			"original_name":  "map_1",
			"fanout_summary_v1": map[string]any{
				"revision":   1,
				"activation": "9f2c4e1a7b3d5f60",
				"kind":       "map",
				"node":       "map_1",
				"total":      2,
				"completed":  1,
				"running":    0,
				"remaining":  0,
				"paused":     0,
				"failed":     1,
				"cancelled":  0,
			},
		}
		if err := validateCurrentAgentPipelineTraceDelta(currentAgentTraceDelta{
			toolCalls: []currentAgentToolCall{{
				key: "fs-nonempty",
				entry: map[string]any{
					"tool_name":     "map_1",
					"metadata":      fsFailedMd,
					"tool_meta":     map[string]any{"name": "map_1", "metadata": fsFailedMd},
					"tool_output":   `{"unexpected":1}`,
					"finish_reason": "error",
					"error":         "Parallel branches failed.",
				},
			}},
		}); err == nil {
			t.Fatal("expected non-empty tool_output on fanout_summary_v1 to fail")
		}
		fsRow, err := currentAgentToolCallToRow(objectids.MessageIDFromTestNumber(11), currentAgentToolCall{
			key: "fanout-map-9f2c4e1a7b3d5f60",
			entry: map[string]any{
				"run_id":        "fanout-map-9f2c4e1a7b3d5f60",
				"tool_name":     "map_1",
				"metadata":      fsFailedMd,
				"tool_meta":     map[string]any{"name": "map_1", "metadata": fsFailedMd},
				"finish_reason": "error",
				"error":         "Parallel branches failed.",
			},
		})
		if err != nil || !fsRow.isError || fsRow.finishReason != "error" {
			t.Fatalf("expected failed fanout_summary_v1 row to have isError=true finishReason=error, got %+v err=%v", fsRow, err)
		}

		// 6. Multi-activation loop preserves distinct run_ids under dedupeCurrentAgentToolCalls.
		callA := currentAgentToolCall{
			key: "pipeline-node-a",
			entry: map[string]any{
				"run_id":      "pipeline-node-a",
				"tool_run_id": "pipeline-node-a",
				"tool_name":   "route_1",
				"metadata":    pnMd,
				"tool_meta":   map[string]any{"name": "route_1", "metadata": pnMd},
				"tool_inputs": map[string]any{},
				"tool_output": `{"step":1}`,
			},
		}
		callB := currentAgentToolCall{
			key: "pipeline-node-b",
			entry: map[string]any{
				"run_id":      "pipeline-node-b",
				"tool_run_id": "pipeline-node-b",
				"tool_name":   "route_1",
				"metadata":    pnMd,
				"tool_meta":   map[string]any{"name": "route_1", "metadata": pnMd},
				"tool_inputs": map[string]any{},
				"tool_output": `{"step":2}`,
			},
		}
		deduped := dedupeCurrentAgentToolCalls([]currentAgentToolCall{callA, callB})
		if len(deduped) != 2 {
			t.Fatalf("expected multi-activation calls to remain distinct, got len=%d", len(deduped))
		}

		// 7. Resume upsert preserves existing started_at on fanout_summary_v1.
		tStart := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		tResume := time.Date(2026, 12, 8, 10, 5, 0, 0, time.UTC)
		fsRunningMd := map[string]any{
			"node_type":      "map",
			"langgraph_node": "map_1",
			"original_name":  "map_1",
			"fanout_summary_v1": map[string]any{
				"revision":   1,
				"activation": "9f2c4e1a7b3d5f60",
				"kind":       "map",
				"node":       "map_1",
				"total":      2,
				"completed":  1,
				"running":    1,
				"remaining":  0,
				"paused":     0,
				"failed":     0,
				"cancelled":  0,
			},
		}
		existingRow, err := currentAgentToolCallToRow(objectids.MessageIDFromTestNumber(11), currentAgentToolCall{
			key: "fanout-map-9f2c4e1a7b3d5f60",
			entry: map[string]any{
				"run_id":          "fanout-map-9f2c4e1a7b3d5f60",
				"tool_name":       "map_1",
				"metadata":        fsRunningMd,
				"tool_meta":       map[string]any{"name": "map_1", "metadata": fsRunningMd},
				"timestamp_start": tStart.Format(time.RFC3339),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		mergedRows, err := mergeCurrentAgentTraceRows(objectids.MessageIDFromTestNumber(11), []currentAgentTraceRow{existingRow}, currentAgentTraceDelta{
			toolCalls: []currentAgentToolCall{{
				key: "fanout-map-9f2c4e1a7b3d5f60",
				entry: map[string]any{
					"run_id":           "fanout-map-9f2c4e1a7b3d5f60",
					"tool_name":        "map_1",
					"metadata":         fsFailedMd,
					"tool_meta":        map[string]any{"name": "map_1", "metadata": fsFailedMd},
					"timestamp_start":  tResume.Format(time.RFC3339),
					"timestamp_finish": tResume.Format(time.RFC3339),
					"finish_reason":    "error",
					"error":            "Parallel branches failed.",
				},
			}},
		})
		if err != nil || len(mergedRows) != 1 || mergedRows[0].startedAt == nil || !mergedRows[0].startedAt.Equal(tStart) {
			t.Fatalf("expected original startedAt=%v preserved on resume merge, got %+v err=%v", tStart, mergedRows, err)
		}
	})
}

func TestNormalizeCurrentAgentParentPathAndAttrsBounds(t *testing.T) {
	makePath := func(n int, callLen, nameLen int) []any {
		path := make([]any, 0, n)
		for i := range n {
			path = append(path, map[string]any{
				"name":    strings.Repeat("n", nameLen),
				"call_id": strings.Repeat(string(rune('a'+i)), callLen),
			})
		}
		return path
	}

	six := makePath(6, 1024, 256)
	normalized, ok := normalizeCurrentAgentParentPath(six)
	if !ok {
		t.Fatal("6-tier parent_agent_path must be accepted")
	}
	if len(normalized.([]any)) != 6 {
		t.Fatalf("got %d tiers, want 6", len(normalized.([]any)))
	}

	// 7 tiers must fail closed instead of truncating.
	if got, ok := normalizeCurrentAgentParentPath(makePath(7, 8, 8)); ok || got != nil {
		t.Fatalf("7-tier parent_agent_path must fail closed, got %v ok=%v", got, ok)
	}

	// Realistic 6-tier path with 1024B call_ids exceeds 8 KiB when paired with
	// tool metadata, yet fits inside currentAgentTraceMaxAttrsBytes (32 KiB).
	attrs := map[string]any{
		"metadata": map[string]any{"parent_agent_path": makePath(6, 1024, 400)},
	}
	encoded, err := json.Marshal(attrs)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) <= currentAgentTraceMaxIconBytes {
		t.Fatalf("fixture should exceed old 8 KiB icon bound, got %d bytes", len(encoded))
	}
	if err := validateCurrentAgentAttrs(attrs); err != nil {
		t.Fatalf("validateCurrentAgentAttrs refused realistic 6-tier attrs (%d bytes): %v", len(encoded), err)
	}

	oversized := map[string]any{"blob": strings.Repeat("x", currentAgentTraceMaxAttrsBytes)}
	if err := validateCurrentAgentAttrs(oversized); err == nil || err.Error() != "current agent trace attrs exceed their display bound" {
		t.Fatalf("oversized attrs err = %v, want display bound refusal", err)
	}

	// icon_meta remains capped at 8 KiB.
	toolAttrs := currentAgentToolCallAttrs(map[string]any{
		"tool_meta": map[string]any{"icon_meta": map[string]any{"svg": strings.Repeat("x", currentAgentTraceMaxIconBytes)}},
	})
	if toolAttrs != nil {
		t.Fatalf("oversized icon_meta should remain dropped, got %#v", toolAttrs)
	}
}
