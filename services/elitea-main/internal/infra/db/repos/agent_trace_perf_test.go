package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"
	"time"

	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func makeBenchTraceToolRow(groupID objectids.MessageID, rowID objectids.ObjectID, runID, output string, started, finished time.Time) currentAgentTraceRow {
	out := output
	return currentAgentTraceRow{
		id:                rowID,
		messageGroupID:    groupID,
		kind:              "tool_call",
		runID:             runID,
		startedAt:         &started,
		finishedAt:        &finished,
		hasVisibleContent: true,
		toolName:          "search_docs",
		toolInputs:        map[string]any{"query": runID},
		toolOutput:        &out,
		finishReason:      "stop",
		attrs: map[string]any{
			"metadata": map[string]any{
				"toolkit_id":   int64(7),
				"toolkit_name": "docs",
				"toolkit_type": "builtin",
			},
		},
	}
}

func TestReconcileCurrentAgentTraceRowsDiffSkipsUnchangedAndBatches(t *testing.T) {
	started := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	finished := started.Add(50 * time.Millisecond)

	const count = 60
	existing := make([]currentAgentTraceRow, 0, count)
	desired := make([]currentAgentTraceRow, 0, count)
	for i := 1; i <= count; i++ {
		runID := fmt.Sprintf("run-%02d", i)
		existing = append(existing, makeBenchTraceToolRow(objectids.MessageIDFromTestNumber(9), objectids.ObjectIDFromTestNumber(uint64(100+i)), runID, "ok", started, finished))
		row := makeBenchTraceToolRow(objectids.MessageIDFromTestNumber(9), objectids.ObjectID{}, runID, "ok", started, finished)
		// Verify json.Number from Postgres decode compares equal to int64 after JSON encoding.
		existing[i-1].attrs["metadata"].(map[string]any)["toolkit_id"] = json.Number("7")
		desired = append(desired, row)
	}

	// 1. All 60 unchanged -> 0 SQL statements.
	noopExec := &scriptedExecutor{}
	changed, err := reconcileCurrentAgentTraceRowsDiff(t.Context(), noopExec, `"p_1"`, objectids.MessageIDFromTestNumber(9), existing, desired)
	if err != nil {
		t.Fatalf("unchanged reconcile: %v", err)
	}
	if len(noopExec.execCalls) != 0 || len(changed) != 0 {
		t.Fatalf("unchanged rows triggered SQL writes: execs=%d changed=%d", len(noopExec.execCalls), len(changed))
	}

	// 2. 59 unchanged + 1 updated + 5 new -> 1 UPDATE + 1 batched INSERT (2 statements total, not 65).
	updatedDesired := append([]currentAgentTraceRow(nil), desired...)
	updatedOut := "updated-result"
	updatedDesired[59].toolOutput = &updatedOut
	updatedFin := finished.Add(time.Second)
	updatedDesired[59].finishedAt = &updatedFin
	for j := 61; j <= 65; j++ {
		updatedDesired = append(updatedDesired, makeBenchTraceToolRow(objectids.MessageIDFromTestNumber(9), objectids.ObjectID{}, fmt.Sprintf("run-%02d", j), "new", started, finished))
	}
	batchExec := &scriptedExecutor{
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("UPDATE 1"),
			pgconn.NewCommandTag("INSERT 0 5"),
		},
	}
	changed, err = reconcileCurrentAgentTraceRowsDiff(t.Context(), batchExec, `"p_1"`, objectids.MessageIDFromTestNumber(9), existing, updatedDesired)
	if err != nil {
		t.Fatalf("update+insert reconcile: %v", err)
	}
	if len(batchExec.execCalls) != 2 {
		t.Fatalf("expected 2 statements (1 update + 1 batch insert), got %d", len(batchExec.execCalls))
	}
	if !strings.Contains(batchExec.execCalls[0].sql, "UPDATE \"p_1\".chat_message_trace_step") {
		t.Fatalf("first statement was not single-row update: %s", batchExec.execCalls[0].sql)
	}
	if !strings.Contains(batchExec.execCalls[1].sql, "INSERT INTO \"p_1\".chat_message_trace_step") ||
		!strings.Contains(batchExec.execCalls[1].sql, "FROM unnest(") {
		t.Fatalf("second statement was not batched unnest insert: %s", batchExec.execCalls[1].sql)
	}
	if len(changed) != 6 {
		t.Fatalf("changed tool calls = %d, want 6 (1 updated + 5 inserted)", len(changed))
	}

	// 3. Batch update (3 rows) + batch delete (4 rows) -> 1 batch DELETE + 1 batch UPDATE (2 statements total).
	multiDesired := append([]currentAgentTraceRow(nil), desired[:56]...)
	for k := 0; k < 3; k++ {
		mod := "mod"
		multiDesired[k].toolOutput = &mod
	}
	multiExec := &scriptedExecutor{
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("DELETE 4"),
			pgconn.NewCommandTag("UPDATE 3"),
		},
	}
	if _, err := reconcileCurrentAgentTraceRowsDiff(t.Context(), multiExec, `"p_1"`, objectids.MessageIDFromTestNumber(9), existing, multiDesired); err != nil {
		t.Fatalf("batch delete+update reconcile: %v", err)
	}
	if len(multiExec.execCalls) != 2 {
		t.Fatalf("expected 2 statements (1 batch delete + 1 batch update), got %d", len(multiExec.execCalls))
	}
	if !strings.Contains(multiExec.execCalls[0].sql, "DELETE FROM \"p_1\".chat_message_trace_step") ||
		!strings.Contains(multiExec.execCalls[0].sql, "ANY($2::bigint[])") {
		t.Fatalf("delete was not batched: %s", multiExec.execCalls[0].sql)
	}
	if !strings.Contains(multiExec.execCalls[1].sql, "FROM unnest(") {
		t.Fatalf("multi-row update was not batched: %s", multiExec.execCalls[1].sql)
	}
}

func TestRecordAgentToolCallsOnlyWritesChangedAndBatches(t *testing.T) {
	started := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	finished := started.Add(50 * time.Millisecond)

	projector := &postgresCurrentAgentTraceProjector{}
	projector.toolRecordsReady.Store(true)

	// 59 unchanged + 1 output-only chunk update -> 0 tool_call_records writes.
	existing := make([]currentAgentTraceRow, 0, 60)
	desired := make([]currentAgentTraceRow, 0, 60)
	for i := 1; i <= 60; i++ {
		runID := fmt.Sprintf("run-%02d", i)
		existing = append(existing, makeBenchTraceToolRow(objectids.MessageIDFromTestNumber(9), objectids.ObjectIDFromTestNumber(uint64(i)), runID, "part-1", started, finished))
		desired = append(desired, makeBenchTraceToolRow(objectids.MessageIDFromTestNumber(9), objectids.ObjectID{}, runID, "part-1", started, finished))
	}
	chunkOut := "part-1part-2"
	desired[0].toolOutput = &chunkOut

	execNoToolWrite := &scriptedExecutor{execTags: []pgconn.CommandTag{pgconn.NewCommandTag("UPDATE 1")}}
	changed, err := reconcileCurrentAgentTraceRowsDiff(t.Context(), execNoToolWrite, `"p_1"`, objectids.MessageIDFromTestNumber(9), existing, desired)
	if err != nil {
		t.Fatalf("chunk diff: %v", err)
	}
	if err := projector.recordAgentToolCalls(t.Context(), execNoToolWrite, objectids.ProjectIDFromTestNumber(1), objectids.MessageIDFromTestNumber(9), "exec-1", 1, changed, started); err != nil {
		t.Fatalf("recordAgentToolCalls chunk: %v", err)
	}
	if len(execNoToolWrite.execCalls) != 1 {
		t.Fatalf("expected 1 trace update and 0 tool_call_records writes, got %d execs", len(execNoToolWrite.execCalls))
	}

	// 10 new tool calls -> 1 batched RecordToolCalls statement.
	withNew := append([]currentAgentTraceRow(nil), existing...)
	for i := 61; i <= 70; i++ {
		withNew = append(withNew, makeBenchTraceToolRow(objectids.MessageIDFromTestNumber(9), objectids.ObjectID{}, fmt.Sprintf("run-%02d", i), "ok", started, finished))
	}
	execBatch := &scriptedExecutor{
		execTags: []pgconn.CommandTag{
			pgconn.NewCommandTag("INSERT 0 10"),
			pgconn.NewCommandTag("INSERT 0 10"),
		},
		// The person who started the turn (#3312): the job's actor id.
		rowResults: []scriptedRow{{values: []any{"00000000-0000-0000-0000-000000000042"}}},
	}
	changed, err = reconcileCurrentAgentTraceRowsDiff(t.Context(), execBatch, `"p_1"`, objectids.MessageIDFromTestNumber(9), existing, withNew)
	if err != nil {
		t.Fatalf("new batch diff: %v", err)
	}
	if err := projector.recordAgentToolCalls(t.Context(), execBatch, objectids.ProjectIDFromTestNumber(1), objectids.MessageIDFromTestNumber(9), "exec-1", 1, changed, started); err != nil {
		t.Fatalf("recordAgentToolCalls batch: %v", err)
	}
	if len(execBatch.execCalls) != 2 {
		t.Fatalf("expected 2 batched statements (1 trace insert + 1 tool_call_records unnest), got %d", len(execBatch.execCalls))
	}
	if !strings.Contains(execBatch.execCalls[1].sql, "elitea_runtime.tool_call_records") ||
		!strings.Contains(execBatch.execCalls[1].sql, "FROM unnest(") {
		t.Fatalf("expected batched tool_call_records unnest upsert, got: %s", execBatch.execCalls[1].sql)
	}
	if len(execBatch.rowCalls) != 1 || execBatch.rowCalls[0].args[0] != "exec-1" {
		t.Fatalf("expected one actor lookup for the execution, got %+v", execBatch.rowCalls)
	}
	// Every call in the batch is attributed to the person who started the turn.
	actors, _ := execBatch.execCalls[1].args[10].([]*objectids.UserID)
	if len(actors) != 10 {
		t.Fatalf("expected 10 actor ids in the batch, got %d", len(actors))
	}
	for i, actor := range actors {
		if actor == nil || *actor != objectids.UserIDFromTestNumber(42) {
			t.Fatalf("tool call %d: actor = %v, want 42", i, actor)
		}
	}
	refs := execBatch.execCalls[1].args[2].([]string)
	if len(refs) != 10 {
		t.Fatalf("expected 10 newly added tool calls in batch (not 70), got %d", len(refs))
	}
}

func TestRecordToolCallsDeduplicatesAndValidatesBatch(t *testing.T) {
	started := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	valid := ToolCallRecord{
		ProjectID: objectids.ProjectIDFromTestNumber(1), Source: ToolCallSourceAgentTurn, SourceRef: "9:run-1",
		ToolName: "search", StartedAt: started,
	}
	invalid := ToolCallRecord{ProjectID: objectids.ProjectIDFromTestNumber(1), Source: ToolCallSourceAgentTurn, SourceRef: "", ToolName: "search", StartedAt: started}
	if err := RecordToolCalls(context.Background(), &scriptedExecutor{}, []ToolCallRecord{valid, invalid}); !errors.Is(err, ErrInvalidToolCallRecord) {
		t.Fatalf("expected ErrInvalidToolCallRecord, got %v", err)
	}

	// Duplicate keys collapse to one single-row write.
	exec := &scriptedExecutor{execTags: []pgconn.CommandTag{pgconn.NewCommandTag("INSERT 0 1")}}
	later := valid
	later.IsError = true
	if err := RecordToolCalls(context.Background(), exec, []ToolCallRecord{valid, later}); err != nil {
		t.Fatalf("dedup batch: %v", err)
	}
	if len(exec.execCalls) != 1 || exec.execCalls[0].args[9] != true {
		t.Fatalf("expected collapsed single upsert with latest state, got %+v", exec.execCalls)
	}
}

func BenchmarkReconcileCurrentAgentTraceRowsDiff60Unchanged(b *testing.B) {
	started := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	finished := started.Add(50 * time.Millisecond)
	existing := make([]currentAgentTraceRow, 0, 60)
	desired := make([]currentAgentTraceRow, 0, 60)
	for i := 1; i <= 60; i++ {
		runID := fmt.Sprintf("run-%02d", i)
		existing = append(existing, makeBenchTraceToolRow(objectids.MessageIDFromTestNumber(9), objectids.ObjectIDFromTestNumber(uint64(i)), runID, "ok", started, finished))
		desired = append(desired, makeBenchTraceToolRow(objectids.MessageIDFromTestNumber(9), objectids.ObjectID{}, runID, "ok", started, finished))
	}
	exec := &scriptedExecutor{}
	b.ReportAllocs()
	for range b.N {
		if _, err := reconcileCurrentAgentTraceRowsDiff(b.Context(), exec, `"p_1"`, objectids.MessageIDFromTestNumber(9), existing, desired); err != nil {
			b.Fatal(err)
		}
	}
}

var _ = outputapp.NodeEventFrame{}
var _ = runtimedomain.Fence{}

func TestAgentTurnActor(t *testing.T) {
	for name, tc := range map[string]struct {
		row  scriptedRow
		want objectids.UserID
	}{
		"a person":        {scriptedRow{values: []any{"00000000-0000-0000-0000-000000000042"}}, objectids.UserIDFromTestNumber(42)},
		"not a user id":   {scriptedRow{values: []any{"system"}}, objectids.UserID{}},
		"zero":            {scriptedRow{values: []any{"0"}}, objectids.UserID{}},
		"no admitted job": {scriptedRow{err: pgx.ErrNoRows}, objectids.UserID{}},
	} {
		t.Run(name, func(t *testing.T) {
			exec := &scriptedExecutor{rowResults: []scriptedRow{tc.row}}
			got, err := agentTurnActor(t.Context(), exec, objectids.ProjectIDFromTestNumber(1), "exec-1", 3)
			if err != nil || got != tc.want {
				t.Fatalf("agentTurnActor = %s, %v; want %s", got, err, tc.want)
			}
		})
	}
}
