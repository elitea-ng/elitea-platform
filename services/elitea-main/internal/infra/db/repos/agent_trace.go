package repos

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/nodeevent"
	"github.com/jackc/pgx/v5"
)

const (
	currentAgentTraceMaxStringRunes = 2048
	currentAgentTraceMaxIconBytes   = 8 * 1024
	// Sized for up to 6 parent_agent_path tiers with 1024-byte call_ids plus tool metadata.
	currentAgentTraceMaxAttrsBytes = 32 * 1024
	currentAgentMaxParentPathTiers = 6
)

var currentAgentHierarchyKeys = [...]string{
	"parent_agent_name",
	"parent_agent_call_id",
	"parent_agent_path",
	"sibling_ordinal",
	"child_thread_id",
	"thread_id",
}

var currentAgentToolMetadataKeys = [...]string{
	"node_type",
	"language",
	"code_lifecycle_v1",
	"code_result_v1",
	"code_debug_v1",
	"pipeline_node_v1",
	"fanout_summary_v1",
	"pipeline_state_v1",
	"parent_agent_name",
	"parent_agent_call_id",
	"parent_agent_path",
	"sibling_ordinal",
	"child_thread_id",
	"thread_id",
	"agent_type",
	"checkpoint_ns",
	"display_name",
	"hitl_deferred",
	"langgraph_node",
	"original_name",
	"fanout_v1",
	"toolkit_name",
	"toolkit_type",
	// toolkit_id is the frozen toolkit row id the worker bound the tool from
	// (demo issue 6). It is optional: an older worker sends only the name.
	"toolkit_id",
}

var currentAgentTransientInputKeys = map[string]struct{}{
	"hitl_decisions":    {},
	"state_types":       {},
	"parallel_tasks":    {},
	"messages":          {},
	"chat_history":      {},
	"_pipeline_blocked": {},
	"hitl_resume":       {},
	"hitl_action":       {},
	"hitl_value":        {},
}

type currentAgentTraceProjector interface {
	projectAgentTraceDelta(context.Context, sqlExecutor, objectids.ProjectID, outputapp.NodeEventFrame) error
}

type noopCurrentAgentTraceProjector struct{}

func (noopCurrentAgentTraceProjector) projectAgentTraceDelta(
	context.Context,
	sqlExecutor,
	objectids.ProjectID,
	outputapp.NodeEventFrame,
) error {
	return nil
}

// postgresCurrentAgentTraceProjector writes current partial_message deltas to
// the existing tenant chat tables. elitea_runtime owns only execution fencing
// and immutable browser correlation; it deliberately does not duplicate chat
// history, tool calls, thinking steps or checkpoint state.
type postgresCurrentAgentTraceProjector struct {
	readySchemas sync.Map
	// toolRecordsReady caches the presence of
	// elitea_runtime.tool_call_records, and only the POSITIVE answer. A
	// database that has not run shared migration 0119 must keep projecting
	// chat turns exactly as before — a missing analytics table cannot be
	// allowed to fail the transaction that writes the transcript — and a
	// negative answer is not cached, so the first turn after the migration
	// starts recording.
	toolRecordsReady atomic.Bool
}

type currentAgentTraceDelta struct {
	streamID            string
	messageID           string
	executionGeneration string
	sioEvent            string
	toolCalls           []currentAgentToolCall
	thinkingSteps       []map[string]any
	invokedSkills       json.RawMessage
	// outputChunk is one slice of a tool result too large to ride in a single
	// output frame (#956). It arrives as its own node event, ahead of the
	// completed tool call, and is APPENDED to the tool call's stored output
	// rather than replacing it — see mergeCurrentAgentTraceRows.
	outputChunk *nodeevent.ToolOutputChunk
}

type currentAgentToolCall struct {
	key   string
	entry map[string]any
}

type currentAgentTraceRow struct {
	id                objectids.ObjectID
	messageGroupID    objectids.MessageID
	kind              string
	runID             string
	parentAgentName   string
	parentAgentCallID string
	startedAt         *time.Time
	finishedAt        *time.Time
	isError           bool
	hasVisibleContent bool
	toolName          string
	toolInputs        any
	toolOutput        *string
	finishReason      string
	stepType          string
	text              *string
	thinking          *string
	modelName         string
	attrs             map[string]any
}

type currentAgentTraceBinding struct {
	streamID            string
	messageID           string
	executionGeneration string
	sioEvent            string
}

type currentAgentTraceBindingQuerier interface {
	GetCurrentAgentTraceBinding(
		context.Context,
		sqlcgen.GetCurrentAgentTraceBindingParams,
	) (sqlcgen.GetCurrentAgentTraceBindingRow, error)
}

func (p *postgresCurrentAgentTraceProjector) projectAgentTraceDelta(
	ctx context.Context,
	tx sqlExecutor,
	projectID objectids.ProjectID,
	frame outputapp.NodeEventFrame,
) error {
	delta, recognized, err := decodeCurrentAgentTraceDelta(frame.BrowserData)
	if err != nil || !recognized {
		return err
	}
	if err := validateCurrentAgentCodeTraceDelta(delta, frame); err != nil {
		return err
	}
	if err := validateCurrentAgentCodeResultDelta(delta, frame); err != nil {
		return err
	}
	if err := validateCurrentAgentCodeDebugDelta(ctx, tx, delta, frame); err != nil {
		return err
	}
	if err := validateCurrentAgentPipelineTraceDelta(delta); err != nil {
		return err
	}
	projectDatabaseID, ok := currentAgentDatabaseID(projectID)
	if !ok {
		return outputapp.ErrInvalidNodeEventOutput
	}
	binding, bound, err := loadCurrentAgentTraceBinding(
		ctx,
		tx,
		frame.Fence.ExecutionID,
		frame.Fence.Generation,
		projectDatabaseID,
	)
	if err != nil {
		return err
	}
	if !bound {
		return errors.New("current agent trace binding is unavailable")
	}
	if delta.streamID != binding.streamID || delta.messageID != binding.messageID ||
		delta.executionGeneration != binding.executionGeneration ||
		delta.sioEvent != binding.sioEvent {
		return errors.New("current agent trace delta conflicts with immutable admission")
	}

	schema, ready, err := p.currentSchemaReady(ctx, tx, projectID)
	if err != nil {
		return err
	}
	if !ready {
		return errors.New("current agent trace schema is unavailable")
	}
	messageGroupID, err := lockCurrentAgentMessageGroup(
		ctx,
		tx,
		schema,
		frame.Fence.ExecutionID,
		binding,
	)
	if err != nil {
		return err
	}
	if len(delta.invokedSkills) > 0 {
		if err := persistCurrentAgentTraceInvokedSkills(
			ctx,
			tx,
			schema,
			messageGroupID,
			delta.invokedSkills,
		); err != nil {
			return err
		}
	}
	existing, err := loadCurrentAgentTraceRows(ctx, tx, schema, messageGroupID)
	if err != nil {
		return err
	}
	desired, err := mergeCurrentAgentTraceRows(messageGroupID, existing, delta)
	if err != nil {
		return err
	}
	changedRows, err := reconcileCurrentAgentTraceRowsDiff(
		ctx,
		tx,
		schema,
		messageGroupID,
		existing,
		desired,
	)
	if err != nil {
		return err
	}
	if err := p.recordAgentToolCalls(
		ctx,
		tx,
		projectID,
		messageGroupID,
		frame.Fence.ExecutionID,
		frame.Fence.Generation,
		changedRows,
		frame.OccurredAt,
	); err != nil {
		return err
	}
	return nil
}

func (p *postgresCurrentAgentTraceProjector) currentSchemaReady(
	ctx context.Context,
	tx sqlExecutor,
	projectID objectids.ProjectID,
) (string, bool, error) {
	if tx == nil || !projectID.Valid() {
		return "", false, errors.New("invalid current agent trace schema binding")
	}
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return "", false, err
	}
	if _, ok := p.readySchemas.Load(projectID); ok {
		return schema, true, nil
	}
	var ready bool
	err = tx.QueryRow(ctx, `
SELECT to_regclass($1) IS NOT NULL
   AND to_regclass($2) IS NOT NULL
   AND to_regclass($3) IS NOT NULL`,
		schema+".chat_conversations",
		schema+".chat_message_group",
		schema+".chat_message_trace_step",
	).Scan(&ready)
	if err != nil {
		return "", false, fmt.Errorf("inspect current agent trace schema: %w", err)
	}
	if ready {
		p.readySchemas.Store(projectID, struct{}{})
	}
	return schema, ready, nil
}

func decodeCurrentAgentTraceDelta(
	raw json.RawMessage,
) (currentAgentTraceDelta, bool, error) {
	var event struct {
		Type                string          `json:"type"`
		StreamID            string          `json:"stream_id"`
		MessageID           string          `json:"message_id"`
		ExecutionGeneration string          `json:"execution_generation"`
		SIOEvent            string          `json:"sio_event"`
		ResponseMetadata    json.RawMessage `json:"response_metadata"`
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		return currentAgentTraceDelta{}, false, errors.New("decode current agent trace event")
	}
	// A CHUNK carries the same correlation as a partial message (it is bound
	// to the same turn and checked against the same immutable admission) and
	// no tool-call or thinking delta of its own: its whole payload is a slice
	// of one tool call's output.
	chunk, isChunk, err := nodeevent.DecodeToolOutputChunk(raw)
	if err != nil {
		return currentAgentTraceDelta{}, false, errors.New("decode current agent tool output chunk")
	}
	if event.Type != "partial_message" && !isChunk {
		return currentAgentTraceDelta{}, false, nil
	}
	if !validCurrentAgentCorrelation(event.StreamID) ||
		!validCurrentAgentCorrelation(event.MessageID) ||
		!validCurrentAgentCorrelation(event.ExecutionGeneration) ||
		(event.SIOEvent != "chat_predict" && event.SIOEvent != "chat_continue_predict") {
		return currentAgentTraceDelta{}, false, errors.New("current agent trace correlation is invalid")
	}
	if isChunk {
		return currentAgentTraceDelta{
			streamID:            event.StreamID,
			messageID:           event.MessageID,
			executionGeneration: event.ExecutionGeneration,
			sioEvent:            event.SIOEvent,
			outputChunk:         &chunk,
		}, true, nil
	}
	var metadata struct {
		ToolCalls     json.RawMessage   `json:"tool_calls"`
		ThinkingSteps []json.RawMessage `json:"thinking_steps"`
		InvokedSkills json.RawMessage   `json:"invoked_skills"`
	}
	if err := json.Unmarshal(event.ResponseMetadata, &metadata); err != nil {
		return currentAgentTraceDelta{}, false, errors.New("decode current agent trace metadata")
	}
	toolCalls, err := decodeOrderedCurrentAgentToolCalls(metadata.ToolCalls)
	if err != nil {
		return currentAgentTraceDelta{}, false, err
	}
	thinkingSteps := make([]map[string]any, 0, len(metadata.ThinkingSteps))
	for _, rawStep := range metadata.ThinkingSteps {
		step, err := decodeCurrentAgentJSONObject(rawStep)
		if err != nil {
			return currentAgentTraceDelta{}, false, errors.New("decode current agent thinking delta")
		}
		thinkingSteps = append(thinkingSteps, step)
	}
	var invokedSkills json.RawMessage
	if len(bytes.TrimSpace(metadata.InvokedSkills)) > 0 {
		invokedSkills, err = mergeCurrentAgentInvokedSkills(nil, metadata.InvokedSkills)
		if err != nil {
			return currentAgentTraceDelta{}, false, err
		}
	}
	return currentAgentTraceDelta{
		streamID:            event.StreamID,
		messageID:           event.MessageID,
		executionGeneration: event.ExecutionGeneration,
		sioEvent:            event.SIOEvent,
		toolCalls:           toolCalls,
		thinkingSteps:       thinkingSteps,
		invokedSkills:       invokedSkills,
	}, true, nil
}

func decodeOrderedCurrentAgentToolCalls(raw json.RawMessage) ([]currentAgentToolCall, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("current agent tool-call delta must be an object")
	}
	result := make([]currentAgentToolCall, 0, 1)
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil, errors.New("decode current agent tool-call key")
		}
		key, ok := keyToken.(string)
		if !ok || !validCurrentAgentCorrelation(key) {
			return nil, errors.New("current agent tool-call key is invalid")
		}
		var value any
		if err := decoder.Decode(&value); err != nil {
			return nil, errors.New("decode current agent tool-call delta")
		}
		entry, ok := value.(map[string]any)
		if !ok {
			return nil, errors.New("current agent tool-call delta must contain objects")
		}
		result = append(result, currentAgentToolCall{key: key, entry: entry})
	}
	if token, err = decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, errors.New("decode current agent tool-call object")
	}
	if token, err = decoder.Token(); !errors.Is(err, io.EOF) || token != nil {
		return nil, errors.New("current agent tool-call delta has trailing data")
	}
	return result, nil
}

func decodeCurrentAgentJSONObject(raw json.RawMessage) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if token, err := decoder.Token(); !errors.Is(err, io.EOF) || token != nil {
		return nil, errors.New("JSON value has trailing data")
	}
	result, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("JSON value must be an object")
	}
	return result, nil
}

func validCurrentAgentCorrelation(value string) bool {
	return value != "" && len(value) <= 512 && utf8.ValidString(value) &&
		!strings.ContainsAny(value, "\x00\r\n")
}

func loadCurrentAgentTraceBinding(
	ctx context.Context,
	tx sqlExecutor,
	executionID string,
	generation uint64,
	projectID objectids.ProjectID,
) (currentAgentTraceBinding, bool, error) {
	querier, ok := tx.(currentAgentTraceBindingQuerier)
	if !ok {
		return currentAgentTraceBinding{}, false, errors.New("current agent trace binding query is unavailable")
	}
	row, err := querier.GetCurrentAgentTraceBinding(ctx, sqlcgen.GetCurrentAgentTraceBindingParams{
		ExecutionID: executionID,
		Generation:  int64(generation),
		ProjectID:   projectID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return currentAgentTraceBinding{}, false, nil
	}
	if err != nil {
		return currentAgentTraceBinding{}, false, fmt.Errorf("load current agent trace binding: %w", err)
	}
	return currentAgentTraceBinding{
		streamID:            row.ClientStreamID,
		messageID:           row.ClientMessageID,
		executionGeneration: row.ClientExecutionGeneration,
		sioEvent:            row.SioEvent,
	}, true, nil
}

func lockCurrentAgentMessageGroup(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	executionID string,
	binding currentAgentTraceBinding,
) (objectids.MessageID, error) {
	var messageGroupID objectids.MessageID
	// An id that is no canonical GUID becomes the nil GUID, which no row has: the
	// read finds nothing and the group is unavailable, as it was for any text.
	messageID, _ := objectids.Param[objectids.MessageID](binding.messageID)
	streamID, _ := objectids.Param[objectids.ConversationID](binding.streamID)
	err := tx.QueryRow(ctx, fmt.Sprintf(`
SELECT message_group.id
FROM %s AS message_group
JOIN %s AS conversation
  ON conversation.id = message_group.conversation_id
WHERE message_group.id = $1
  AND conversation.id = $2
  AND message_group.task_id = $3
  AND message_group.meta->>'execution_generation' = $4
FOR UPDATE OF message_group`,
		schema+".chat_message_group",
		schema+".chat_conversations",
	),
		messageID,
		streamID,
		executionID,
		binding.executionGeneration,
	).Scan(&messageGroupID)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.MessageID{}, errors.New("current agent response message group is unavailable")
	}
	if err != nil {
		return objectids.MessageID{}, fmt.Errorf("lock current agent response message group: %w", err)
	}
	return messageGroupID, nil
}

func loadCurrentAgentTraceRows(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	messageGroupID objectids.MessageID,
) ([]currentAgentTraceRow, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(`
SELECT id, message_group_id, kind, COALESCE(run_id, ''),
       COALESCE(parent_agent_name, ''), COALESCE(parent_agent_call_id, ''),
       started_at, finished_at, is_error, has_visible_content,
       COALESCE(tool_name, ''), tool_inputs, tool_output,
       COALESCE(finish_reason, ''), COALESCE(step_type, ''),
       text, thinking, COALESCE(model_name, ''), COALESCE(attrs, '{}'::jsonb)
FROM %s
WHERE message_group_id = $1
ORDER BY seq
FOR UPDATE`, schema+".chat_message_trace_step"), messageGroupID)
	if err != nil {
		return nil, fmt.Errorf("load current agent trace rows: %w", err)
	}
	defer rows.Close()
	result := make([]currentAgentTraceRow, 0, 8)
	for rows.Next() {
		var row currentAgentTraceRow
		var toolInputs, attrs []byte
		if err := rows.Scan(
			&row.id,
			&row.messageGroupID,
			&row.kind,
			&row.runID,
			&row.parentAgentName,
			&row.parentAgentCallID,
			&row.startedAt,
			&row.finishedAt,
			&row.isError,
			&row.hasVisibleContent,
			&row.toolName,
			&toolInputs,
			&row.toolOutput,
			&row.finishReason,
			&row.stepType,
			&row.text,
			&row.thinking,
			&row.modelName,
			&attrs,
		); err != nil {
			return nil, fmt.Errorf("scan current agent trace row: %w", err)
		}
		if len(toolInputs) != 0 {
			row.toolInputs, err = decodeCurrentAgentJSONValue(toolInputs)
			if err != nil {
				return nil, errors.New("decode stored current agent tool inputs")
			}
		}
		if len(attrs) != 0 {
			value, decodeErr := decodeCurrentAgentJSONValue(attrs)
			if decodeErr != nil {
				return nil, errors.New("decode stored current agent trace attrs")
			}
			row.attrs, _ = value.(map[string]any)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate current agent trace rows: %w", err)
	}
	return result, nil
}

func decodeCurrentAgentJSONValue(raw []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return value, nil
}

func mergeCurrentAgentTraceRows(
	messageGroupID objectids.MessageID,
	existing []currentAgentTraceRow,
	delta currentAgentTraceDelta,
) ([]currentAgentTraceRow, error) {
	toolCalls, thinkingSteps := reconstructCurrentAgentTrace(existing)
	positions := make(map[string]int, len(toolCalls))
	for index, toolCall := range toolCalls {
		positions[toolCall.key] = index
	}
	if chunk := delta.outputChunk; chunk != nil {
		if err := applyCurrentAgentOutputChunk(toolCalls, positions, *chunk); err != nil {
			return nil, err
		}
	}
	for _, incoming := range delta.toolCalls {
		incoming.entry = sanitizeCurrentAgentJSON(incoming.entry).(map[string]any)
		if index, ok := positions[incoming.key]; ok {
			codeMerged, err := mergeCurrentAgentCodeTrace(toolCalls[index].entry, incoming.entry)
			if err != nil {
				return nil, err
			}
			resultMerged, err := mergeCurrentAgentCodeResult(toolCalls[index].entry, codeMerged)
			if err != nil {
				return nil, err
			}
			debugMerged, err := mergeCurrentAgentCodeDebug(toolCalls[index].entry, resultMerged)
			if err != nil {
				return nil, err
			}
			merged, err := mergeAgentToolOutputChunk(toolCalls[index].entry, debugMerged)
			if err != nil {
				return nil, err
			}
			incoming.entry = merged
			if currentAgentMap(currentAgentMap(incoming.entry, "metadata"), currentAgentFanoutSummaryTraceKey) != nil {
				if previousStart := currentAgentString(toolCalls[index].entry["timestamp_start"]); previousStart != "" {
					incoming.entry["timestamp_start"] = previousStart
				}
			}
			// A COMPLETED call whose output was chunked (#956) carries the
			// chunk count instead of the text: its inline `tool_output` is
			// empty by construction, and overwriting the accumulated text with
			// it would throw away everything the chunks just delivered — the
			// same "a truncated result reads like a complete one" failure the
			// digest exists to prevent, arriving from the other direction.
			carryCurrentAgentChunkedOutput(toolCalls[index].entry, incoming.entry)
			toolCalls[index] = incoming
		} else {
			merged, err := mergeAgentToolOutputChunk(nil, incoming.entry)
			if err != nil {
				return nil, err
			}
			incoming.entry = merged
			positions[incoming.key] = len(toolCalls)
			toolCalls = append(toolCalls, incoming)
		}
	}
	toolCalls = dedupeCurrentAgentToolCalls(toolCalls)
	var err error
	thinkingSteps, err = mergeCurrentAgentThinkingSteps(thinkingSteps, delta.thinkingSteps)
	if err != nil {
		return nil, err
	}

	desired := make([]currentAgentTraceRow, 0, len(toolCalls))
	for _, toolCall := range toolCalls {
		row, err := currentAgentToolCallToRow(messageGroupID, toolCall)
		if err != nil {
			return nil, err
		}
		desired = append(desired, row)
	}
	for _, step := range thinkingSteps {
		row, err := currentAgentThinkingStepToRow(messageGroupID, step)
		if err != nil {
			return nil, err
		}
		desired = append(desired, row)
	}
	return desired, nil
}

func reconstructCurrentAgentTrace(
	rows []currentAgentTraceRow,
) ([]currentAgentToolCall, []map[string]any) {
	toolCalls := make([]currentAgentToolCall, 0, len(rows))
	thinkingSteps := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		switch row.kind {
		case "tool_call":
			metadata := cloneCurrentAgentMap(currentAgentMap(row.attrs, "metadata"))
			metadata["parent_agent_name"] = currentAgentNilIfEmpty(row.parentAgentName)
			metadata["parent_agent_call_id"] = currentAgentNilIfEmpty(row.parentAgentCallID)
			entry := map[string]any{
				"run_id":           currentAgentNilIfEmpty(row.runID),
				"tool_run_id":      currentAgentNilIfEmpty(row.runID),
				"tool_name":        currentAgentNilIfEmpty(row.toolName),
				"metadata":         metadata,
				"tool_inputs":      row.toolInputs,
				"tool_output":      stringPointerValue(row.toolOutput),
				"finish_reason":    currentAgentNilIfEmpty(row.finishReason),
				"error":            nil,
				"timestamp_start":  currentAgentTimeString(row.startedAt),
				"timestamp_finish": currentAgentTimeString(row.finishedAt),
			}
			if chunk, ok := row.attrs["tool_output_chunk_v1"]; ok {
				entry["tool_output_chunk_v1"] = chunk
			}
			if row.isError {
				sanitizedOutput := sanitizeToolErrorOutputPointer(row.toolOutput)
				entry["tool_output"] = stringPointerValue(sanitizedOutput)
				if value, ok := stringPointerValue(sanitizedOutput).(string); ok && strings.TrimSpace(value) != "" {
					entry["error"] = extractToolErrorSummary(value)
				} else {
					entry["error"] = "error"
				}
			}
			if toolMeta := currentAgentMap(row.attrs, "tool_meta"); toolMeta != nil {
				entry["tool_meta"] = cloneCurrentAgentMap(toolMeta)
			}
			if pause := currentAgentMap(row.attrs, "pause"); pause != nil {
				entry["pause"] = cloneCurrentAgentMap(pause)
			}
			// The chunk progress travels back onto the entry so the NEXT
			// chunk knows which index it is waiting for. Without it every
			// chunk would look like index 0 against a fresh row and only the
			// first would ever be applied.
			if progress := currentAgentMap(row.attrs, currentAgentChunkProgressKey); progress != nil {
				entry[currentAgentChunkProgressKey] = cloneCurrentAgentMap(progress)
			}
			toolCalls = append(toolCalls, currentAgentToolCall{key: row.runID, entry: entry})
		case "thinking_step":
			responseMetadata := cloneCurrentAgentMap(currentAgentMap(row.attrs, "response_metadata"))
			responseMetadata["model_name"] = currentAgentNilIfEmpty(row.modelName)
			entry := map[string]any{
				"tool_run_id":          currentAgentNilIfEmpty(row.runID),
				"parent_agent_name":    currentAgentNilIfEmpty(row.parentAgentName),
				"parent_agent_call_id": currentAgentNilIfEmpty(row.parentAgentCallID),
				"type":                 currentAgentNilIfEmpty(row.stepType),
				"text":                 stringPointerValue(row.text),
				"thinking":             stringPointerValue(row.thinking),
				"timestamp_start":      currentAgentTimeString(row.startedAt),
				"timestamp_finish":     currentAgentTimeString(row.finishedAt),
				"message": map[string]any{
					"response_metadata": responseMetadata,
				},
			}
			for _, key := range currentAgentHierarchyKeys {
				if value, ok := row.attrs[key]; ok && value != nil {
					entry[key] = value
				}
			}
			for _, key := range []string{"text_chunk_v1", "thinking_chunk_v1"} {
				if value, ok := row.attrs[key]; ok {
					entry[key] = value
				}
			}
			thinkingSteps = append(thinkingSteps, entry)
		}
	}
	return toolCalls, thinkingSteps
}

func currentAgentToolCallToRow(
	messageGroupID objectids.MessageID,
	toolCall currentAgentToolCall,
) (currentAgentTraceRow, error) {
	entry := toolCall.entry
	hierarchy := currentAgentHierarchyMetadata(entry)
	runID := currentAgentString(entry["run_id"])
	if runID == "" {
		runID = currentAgentString(entry["tool_run_id"])
	}
	if runID == "" {
		runID = toolCall.key
	}
	toolName := currentAgentString(entry["tool_name"])
	toolMeta := currentAgentMap(entry, "tool_meta")
	if toolName == "" {
		toolName = currentAgentString(toolMeta["name"])
	}
	toolInputs := entry["tool_inputs"]
	if _, object := toolInputs.(map[string]any); !object {
		if _, array := toolInputs.([]any); !array {
			toolInputs = nil
		}
	}
	attrs := currentAgentToolCallAttrs(entry)
	if attrs == nil {
		attrs = map[string]any{}
	}
	if err := validateCurrentAgentAttrs(attrs); err != nil {
		return currentAgentTraceRow{}, err
	}
	isError, finishReason := currentAgentToolCallOutcome(entry)
	toolOutput := currentAgentStringPointer(entry["tool_output"])
	isCodeTrace := currentAgentMap(currentAgentMap(entry, "metadata"), currentAgentCodeTraceKey) != nil ||
		currentAgentMap(currentAgentMap(entry, "metadata"), currentAgentCodeResultKey) != nil
	if isError {
		if toolOutput == nil || strings.TrimSpace(*toolOutput) == "" {
			if !isCodeTrace {
				if errText := strings.TrimSpace(currentAgentString(entry["error"])); errText != "" && !strings.EqualFold(errText, "error") {
					encoded, marshalErr := json.Marshal(map[string]any{"error": sanitizeToolErrorText(errText)})
					if marshalErr == nil {
						text := string(encoded)
						toolOutput = &text
					}
				}
			}
		} else {
			toolOutput = sanitizeToolErrorOutputPointer(toolOutput)
		}
	}
	return currentAgentTraceRow{
		messageGroupID:    messageGroupID,
		kind:              "tool_call",
		runID:             boundedCurrentAgentString(runID),
		parentAgentName:   boundedCurrentAgentString(currentAgentString(hierarchy["parent_agent_name"])),
		parentAgentCallID: boundedCurrentAgentString(currentAgentString(hierarchy["parent_agent_call_id"])),
		startedAt:         parseCurrentAgentTime(entry["timestamp_start"]),
		finishedAt:        parseCurrentAgentTime(entry["timestamp_finish"]),
		isError:           isError,
		hasVisibleContent: true,
		toolName:          boundedCurrentAgentString(toolName),
		toolInputs:        toolInputs,
		toolOutput:        toolOutput,
		finishReason:      finishReason,
		attrs:             attrs,
	}, nil
}

func currentAgentThinkingStepToRow(
	messageGroupID objectids.MessageID,
	entry map[string]any,
) (currentAgentTraceRow, error) {
	entry = sanitizeCurrentAgentJSON(entry).(map[string]any)
	hierarchy := currentAgentHierarchyMetadata(entry)
	message := currentAgentMap(entry, "message")
	responseMetadata := currentAgentMap(message, "response_metadata")
	displayMetadata := map[string]any{}
	if toolName := boundedCurrentAgentString(currentAgentString(responseMetadata["tool_name"])); toolName != "" {
		displayMetadata["tool_name"] = toolName
	}
	stepMetadata := cloneCurrentAgentMap(hierarchy)
	for _, source := range []map[string]any{
		currentAgentMap(responseMetadata, "metadata"),
		currentAgentMap(entry, "metadata"),
		entry,
	} {
		if nodeType := currentAgentString(source["node_type"]); nodeType == "llm" {
			if _, exists := stepMetadata["node_type"]; !exists {
				stepMetadata["node_type"] = nodeType
			}
		}
		for _, key := range []string{"langgraph_node", "original_name"} {
			if _, exists := stepMetadata[key]; !exists {
				if val := boundedCurrentAgentString(currentAgentString(source[key])); val != "" {
					stepMetadata[key] = val
				}
			}
		}
	}
	if len(stepMetadata) != 0 {
		displayMetadata["metadata"] = stepMetadata
	}
	attrs := cloneCurrentAgentMap(hierarchy)
	for _, key := range []string{"text_chunk_v1", "thinking_chunk_v1"} {
		if value, ok := entry[key]; ok {
			attrs[key] = value
		}
	}
	if len(displayMetadata) != 0 {
		attrs["response_metadata"] = displayMetadata
	}
	text := currentAgentStringPointer(entry["text"])
	thinking := currentAgentStringPointer(entry["thinking"])
	attrs["has_thinking"] = thinking != nil && strings.TrimSpace(*thinking) != ""
	if err := validateCurrentAgentAttrs(attrs); err != nil {
		return currentAgentTraceRow{}, err
	}
	runID := currentAgentString(entry["tool_run_id"])
	if runID == "" {
		runID = currentAgentString(entry["run_id"])
	}
	parentName := currentAgentString(hierarchy["parent_agent_name"])
	if parentName == "" {
		parentName = currentAgentString(entry["parent_agent_name"])
	}
	parentCallID := currentAgentString(hierarchy["parent_agent_call_id"])
	if parentCallID == "" {
		parentCallID = currentAgentString(entry["parent_agent_call_id"])
	}
	return currentAgentTraceRow{
		messageGroupID:    messageGroupID,
		kind:              "thinking_step",
		runID:             boundedCurrentAgentString(runID),
		parentAgentName:   boundedCurrentAgentString(parentName),
		parentAgentCallID: boundedCurrentAgentString(parentCallID),
		startedAt:         parseCurrentAgentTime(entry["timestamp_start"]),
		finishedAt:        parseCurrentAgentTime(entry["timestamp_finish"]),
		hasVisibleContent: currentAgentVisible(text, thinking, hierarchy),
		stepType:          boundedCurrentAgentString(currentAgentString(entry["type"])),
		text:              text,
		thinking:          thinking,
		modelName:         boundedCurrentAgentString(currentAgentString(responseMetadata["model_name"])),
		attrs:             attrs,
	}, nil
}

func mergeCurrentAgentThinkingSteps(
	oldSteps,
	newSteps []map[string]any,
) ([]map[string]any, error) {
	merged := append([]map[string]any(nil), oldSteps...)
	positions := make(map[string]int, len(merged))
	for index, step := range merged {
		if identity := currentAgentThinkingIdentity(step); identity != "" {
			positions[identity] = index
		}
	}
	for _, rawStep := range newSteps {
		step := sanitizeCurrentAgentJSON(rawStep).(map[string]any)
		identity := currentAgentThinkingIdentity(step)
		if index, ok := positions[identity]; ok && identity != "" {
			next, err := mergeAgentModelStep(merged[index], step)
			if err != nil {
				return nil, err
			}
			merged[index] = next
			continue
		}
		if identity != "" {
			positions[identity] = len(merged)
		}
		next, err := mergeAgentModelStep(nil, step)
		if err != nil {
			return nil, err
		}
		merged = append(merged, next)
	}
	return merged, nil
}

func currentAgentThinkingIdentity(step map[string]any) string {
	runID := currentAgentString(step["tool_run_id"])
	if runID == "" {
		runID = currentAgentString(step["run_id"])
	}
	if runID != "" {
		return "run:" + runID
	}
	if timestamp := currentAgentString(step["timestamp_start"]); timestamp != "" {
		return "timestamp:" + timestamp
	}
	return ""
}

func dedupeCurrentAgentToolCalls(values []currentAgentToolCall) []currentAgentToolCall {
	if len(values) < 2 {
		return values
	}
	type bestEntry struct {
		value currentAgentToolCall
		rank  int
	}
	epochs := make(map[string]int)
	best := make(map[string]bestEntry)
	order := make([]string, 0, len(values))
	for _, value := range values {
		identity := currentAgentToolCallIdentity(value.entry)
		epoch := epochs[identity]
		key := identity + "\x00" + fmt.Sprint(epoch)
		rank := currentAgentToolCompleteness(value.entry)
		if current, ok := best[key]; !ok {
			best[key] = bestEntry{value: value, rank: rank}
			order = append(order, key)
		} else if rank > current.rank {
			best[key] = bestEntry{value: value, rank: rank}
		}
		if currentAgentTruthy(value.entry["tool_output"]) {
			epochs[identity] = epoch + 1
		}
	}
	result := make([]currentAgentToolCall, 0, len(order))
	for _, key := range order {
		result = append(result, best[key].value)
	}
	return result
}

func currentAgentToolCallIdentity(entry map[string]any) string {
	if proof, present, err := currentAgentCodeProof(entry); present && err == nil {
		return "code:" + proof.runID()
	}
	if proof, present, err := currentAgentCodeResultProof(entry); present && err == nil {
		return "code-result:" + proof.runID()
	}
	metadata := currentAgentMap(entry, "metadata")
	toolMeta := currentAgentMap(entry, "tool_meta")
	toolMetaMetadata := currentAgentMap(toolMeta, "metadata")
	for _, traceKey := range []string{
		currentAgentPipelineNodeTraceKey,
		currentAgentFanoutSummaryTraceKey,
		currentAgentPipelineStateTraceKey,
	} {
		if _, ok := metadata[traceKey]; ok {
			if runID := currentAgentString(entry["run_id"]); runID != "" {
				return traceKey + ":" + runID
			}
			if runID := currentAgentString(entry["tool_run_id"]); runID != "" {
				return traceKey + ":" + runID
			}
		}
	}
	name := currentAgentString(toolMeta["name"])
	if name == "" {
		name = currentAgentString(entry["tool_name"])
	}
	parent := currentAgentString(metadata["parent_agent_name"])
	if parent == "" {
		parent = currentAgentString(toolMetaMetadata["parent_agent_name"])
	}
	rootInstance := currentAgentString(metadata["child_thread_id"])
	if rootInstance == "" {
		rootInstance = currentAgentString(toolMetaMetadata["child_thread_id"])
	}
	if rootInstance == "" {
		path, _ := metadata["parent_agent_path"].([]any)
		if len(path) == 0 {
			path, _ = toolMetaMetadata["parent_agent_path"].([]any)
		}
		if len(path) != 0 {
			root, _ := path[0].(map[string]any)
			rootInstance = currentAgentString(root["call_id"])
			if rootInstance == "" {
				rootInstance = currentAgentString(root["name"]) + ":" + currentAgentString(root["sibling_ordinal"])
			}
		}
	}
	namespace := currentAgentString(metadata["checkpoint_ns"])
	node := ""
	if namespace != "" {
		node = strings.SplitN(namespace, ":", 2)[0]
	} else {
		node = currentAgentString(metadata["langgraph_node"])
	}
	stableInputs := entry["tool_inputs"]
	if object, ok := stableInputs.(map[string]any); ok {
		copyObject := make(map[string]any, len(object))
		for key, value := range object {
			if _, transient := currentAgentTransientInputKeys[key]; !transient {
				copyObject[key] = value
			}
		}
		stableInputs = copyObject
	}
	encodedInputs, err := json.Marshal(stableInputs)
	if err != nil {
		encodedInputs = []byte(fmt.Sprint(stableInputs))
	}
	components, _ := json.Marshal([]string{name, rootInstance, parent, node, string(encodedInputs)})
	return string(components)
}

func currentAgentToolCompleteness(entry map[string]any) int {
	if currentAgentTruthy(entry["tool_output"]) {
		return 2
	}
	if currentAgentTruthy(entry["timestamp_finish"]) {
		return 1
	}
	return 0
}

func currentAgentHierarchyMetadata(entry map[string]any) map[string]any {
	toolMeta := currentAgentMap(entry, "tool_meta")
	message := currentAgentMap(entry, "message")
	responseMetadata := currentAgentMap(message, "response_metadata")
	sources := []map[string]any{
		entry,
		currentAgentMap(entry, "metadata"),
		currentAgentMap(toolMeta, "metadata"),
		currentAgentMap(responseMetadata, "metadata"),
	}
	result := map[string]any{}
	for _, key := range currentAgentHierarchyKeys {
		for _, source := range sources {
			value, ok := source[key]
			if !ok || value == nil {
				continue
			}
			normalized, ok := normalizeCurrentAgentHierarchyValue(key, value)
			if ok {
				result[key] = normalized
				break
			}
		}
	}
	return result
}

// The finish reasons of a tool call that PAUSED for the user rather than
// ending (issue 1066): a sensitive-tool approval, a clarifying question, or
// another LangGraph interrupt. A paused call is not a failed one — the client
// contract's frame catalogue documents them on `agent_tool_paused`.
var currentAgentToolCallPauseReasons = map[string]bool{
	"awaiting_approval": true,
	"awaiting_input":    true,
	"interrupted":       true,
}

// currentAgentLegacyInterruptErrorPrefix is how a Python worker built before
// issue 1066 reported a pause: the call's error was
// `_trace_text(GraphInterrupt(...))`, i.e. `json.dumps(str(exc))`, so the
// repr arrives still wrapped in one pair of JSON quotes (and possibly
// truncated, losing the closing one). Recognising it keeps a mixed-version
// rollout from storing a pause as a failure. The text itself is never stored
// (it carries the call's arguments).
//
// The text is a tool's exception message, which a tool or remote server
// controls, so only the full head of the SDK's HITL payload counts (both the
// sensitive-tool guard and ask_user open with `type: hitl` and a `hitl_`
// interrupt id), and only on a call the worker ended as an error. Any other
// interrupt from a pre-1066 worker stays a failure, as it was before.
const currentAgentLegacyInterruptErrorPrefix = "(Interrupt(value={'type': 'hitl', 'interrupt_id': 'hitl_"

// currentAgentLegacyClarifyingQuestionMarker is the ask_user guardrail inside
// that repr: a question to the user, which the current worker reports as
// awaiting_input rather than awaiting_approval.
const currentAgentLegacyClarifyingQuestionMarker = "'guardrail_type': 'clarifying_question'"

// currentAgentLegacyInterruptReason is the pause finish reason of a pre-1066
// worker's interrupt-repr error, or "" when the text is not one.
func currentAgentLegacyInterruptReason(finishReason, text string) string {
	if finishReason != "error" {
		return ""
	}
	text = strings.TrimPrefix(text, `"`)
	if !strings.HasPrefix(text, currentAgentLegacyInterruptErrorPrefix) {
		return ""
	}
	if strings.Contains(text, currentAgentLegacyClarifyingQuestionMarker) {
		return "awaiting_input"
	}
	return "awaiting_approval"
}

// currentAgentToolCallOutcome is the stored (is_error, finish_reason) of one
// tool call entry.
func currentAgentToolCallOutcome(entry map[string]any) (bool, string) {
	finishReason := boundedCurrentAgentString(currentAgentString(entry["finish_reason"]))
	if currentAgentToolCallPauseReasons[finishReason] {
		return false, finishReason
	}
	if text, ok := entry["error"].(string); ok {
		if reason := currentAgentLegacyInterruptReason(finishReason, text); reason != "" {
			return false, reason
		}
	}
	return finishReason == "error" || currentAgentTruthy(entry["error"]), finishReason
}

// currentAgentToolCallPauseAttrs keeps the two identity fields of a paused
// call that tie it to its approval card, and nothing else from the pause.
func currentAgentToolCallPauseAttrs(entry map[string]any) map[string]any {
	pause := currentAgentMap(entry, "pause")
	if pause == nil {
		return nil
	}
	kept := map[string]any{}
	for _, key := range []string{"interrupt_id", "guardrail_type"} {
		if value := boundedCurrentAgentString(currentAgentString(pause[key])); value != "" {
			kept[key] = value
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return kept
}

func currentAgentToolCallAttrs(entry map[string]any) map[string]any {
	attrs := map[string]any{}
	if chunk, ok := entry["tool_output_chunk_v1"]; ok {
		attrs["tool_output_chunk_v1"] = chunk
	}
	metadata := allowlistedCurrentAgentMetadata(currentAgentMap(entry, "metadata"))
	for key, value := range currentAgentHierarchyMetadata(entry) {
		if _, exists := metadata[key]; !exists {
			metadata[key] = value
		}
	}
	if len(metadata) != 0 {
		attrs["metadata"] = metadata
	}
	rawToolMeta := currentAgentMap(entry, "tool_meta")
	toolMeta := map[string]any{}
	for _, key := range []string{"name", "display_name", "model_name", "loaded_skill"} {
		if value := boundedCurrentAgentString(currentAgentString(rawToolMeta[key])); value != "" {
			toolMeta[key] = value
		}
	}
	toolMetadata := allowlistedCurrentAgentMetadata(currentAgentMap(rawToolMeta, "metadata"))
	for key, value := range metadata {
		if _, exists := toolMetadata[key]; !exists {
			toolMetadata[key] = value
		}
	}
	toolName := currentAgentString(entry["tool_name"])
	if toolName == "" {
		toolName = currentAgentString(rawToolMeta["name"])
	}
	if displayTarget, derivedSkill, derivedAgentType, semantic := extractCurrentAgentDisplayTarget(toolName, entry); semantic {
		// Always record display_target (including "") on newly projected semantic
		// tool rows so listSteps skips TOASTed tool_inputs detoasting via `tool_meta ? 'display_target'`.
		toolMeta["display_target"] = displayTarget
		if derivedSkill != "" {
			if _, exists := toolMeta["loaded_skill"]; !exists {
				toolMeta["loaded_skill"] = derivedSkill
			}
		}
		if derivedAgentType != "" {
			if _, exists := toolMeta["agent_type"]; !exists {
				toolMeta["agent_type"] = derivedAgentType
			}
			if _, exists := toolMetadata["agent_type"]; !exists {
				toolMetadata["agent_type"] = derivedAgentType
			}
		}
	}
	if len(toolMetadata) != 0 {
		toolMeta["metadata"] = toolMetadata
	}
	if icon, ok := rawToolMeta["icon_meta"].(map[string]any); ok {
		encoded, err := json.Marshal(icon)
		if err == nil && len(encoded) <= currentAgentTraceMaxIconBytes {
			toolMeta["icon_meta"] = sanitizeCurrentAgentJSON(icon)
		}
	}
	if len(toolMeta) != 0 {
		attrs["tool_meta"] = toolMeta
	}
	if progress := currentAgentChunkProgressAttrs(entry); progress != nil {
		attrs[currentAgentChunkProgressKey] = progress
	}
	if pause := currentAgentToolCallPauseAttrs(entry); pause != nil {
		attrs["pause"] = pause
	}
	if len(attrs) == 0 {
		return nil
	}
	return attrs
}

func allowlistedCurrentAgentMetadata(value map[string]any) map[string]any {
	result := map[string]any{}
	for _, key := range currentAgentToolMetadataKeys {
		raw, ok := value[key]
		if !ok || raw == nil {
			continue
		}
		if normalized, ok := normalizeCurrentAgentMetadataValue(key, raw); ok {
			result[key] = normalized
		}
	}
	return result
}

func normalizeCurrentAgentHierarchyValue(key string, value any) (any, bool) {
	if key == "parent_agent_path" {
		return normalizeCurrentAgentParentPath(value)
	}
	if key == "sibling_ordinal" {
		ordinal, ok := currentAgentPositiveInteger(value)
		return ordinal, ok
	}
	text, ok := value.(string)
	if !ok || text == "" {
		return nil, false
	}
	return boundedCurrentAgentString(text), true
}

func normalizeCurrentAgentMetadataValue(key string, value any) (any, bool) {
	if key == currentAgentCodeDebugKey {
		return normalizedCurrentAgentCodeDebug(value)
	}
	if key == currentAgentCodeTraceKey {
		return normalizedCurrentAgentCodeLifecycle(value)
	}
	if key == currentAgentCodeResultKey {
		return normalizedCurrentAgentCodeResult(value)
	}
	if key == "pipeline_node_v1" {
		return normalizedCurrentAgentPipelineNodeV1(value)
	}
	if key == "fanout_summary_v1" {
		return normalizedCurrentAgentFanoutSummaryV1(value)
	}
	if key == "pipeline_state_v1" {
		return normalizedCurrentAgentPipelineStateV1(value)
	}
	if key == "fanout_v1" {
		return normalizeCurrentAgentFanoutV1(value)
	}
	if key == "hitl_deferred" {
		flag, ok := value.(bool)
		return flag, ok
	}
	if key == "toolkit_id" {
		id, ok := currentAgentToolkitID(value)
		return id, ok
	}
	return normalizeCurrentAgentHierarchyValue(key, value)
}

func normalizeCurrentAgentParentPath(value any) (any, bool) {
	items, ok := value.([]any)
	if !ok || len(items) > currentAgentMaxParentPathTiers {
		return nil, false
	}
	result := make([]any, 0, len(items))
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := boundedCurrentAgentString(currentAgentString(item["name"]))
		callID := boundedCurrentAgentString(currentAgentString(item["call_id"]))
		if name == "" && callID == "" {
			continue
		}
		normalized := map[string]any{"name": name, "call_id": callID}
		if ordinal, ok := currentAgentPositiveInteger(item["sibling_ordinal"]); ok {
			normalized["sibling_ordinal"] = ordinal
		}
		result = append(result, normalized)
	}
	return result, len(result) != 0
}

func currentAgentPositiveInteger(value any) (int64, bool) {
	switch typed := value.(type) {
	case json.Number:
		integer, err := typed.Int64()
		return integer, err == nil && integer > 0
	case int:
		return int64(typed), typed > 0
	case int64:
		return typed, typed > 0
	default:
		return 0, false
	}
}

func validateCurrentAgentAttrs(attrs map[string]any) error {
	encoded, err := json.Marshal(attrs)
	if err != nil || len(encoded) > currentAgentTraceMaxAttrsBytes {
		return errors.New("current agent trace attrs exceed their display bound")
	}
	return nil
}

const (
	currentAgentDisplayTargetMaxRunes = 256
	currentAgentFanoutStringMaxRunes  = 128
	currentAgentToolOutputDecodeLimit = 64 * 1024
)

func sanitizeCurrentAgentDisplayText(value string, maxRunes int) string {
	var b strings.Builder
	b.Grow(len(value))
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if cleaned == "" {
		return ""
	}
	if maxRunes > 0 && utf8.RuneCountInString(cleaned) > maxRunes {
		runes := []rune(cleaned)
		return strings.TrimSpace(string(runes[:maxRunes]))
	}
	return cleaned
}

func firstSanitizedCurrentAgentText(m map[string]any, maxRunes int, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, key := range keys {
		raw, ok := m[key].(string)
		if !ok {
			continue
		}
		if cleaned := sanitizeCurrentAgentDisplayText(raw, maxRunes); cleaned != "" {
			return cleaned
		}
	}
	return ""
}

func normalizeCurrentAgentFanoutV1(value any) (any, bool) {
	m, ok := value.(map[string]any)
	if !ok || len(m) == 0 {
		return nil, false
	}
	kind := strings.ToLower(firstSanitizedCurrentAgentText(m, 32, "kind"))
	if kind != "parallel" && kind != "map" {
		return nil, false
	}
	out := map[string]any{"kind": kind}
	for _, key := range []string{"node", "member", "activation"} {
		if text := firstSanitizedCurrentAgentText(m, currentAgentFanoutStringMaxRunes, key); text != "" {
			out[key] = text
		}
	}
	for _, key := range []string{"ordinal", "total"} {
		if num, ok := currentAgentPositiveInteger(m[key]); ok {
			out[key] = num
		}
	}
	if join := strings.ToLower(firstSanitizedCurrentAgentText(m, 32, "join")); join == "append" || join == "keyed" || join == "merge" {
		out["join"] = join
	}
	if dest := firstSanitizedCurrentAgentText(m, currentAgentFanoutStringMaxRunes, "destination"); dest != "" {
		out["destination"] = dest
	}
	if mc, ok := currentAgentPositiveInteger(m["max_concurrency"]); ok && mc <= 1024 {
		out["max_concurrency"] = mc
	}
	return out, true
}

const (
	currentAgentPipelineNodeTraceKey   = "pipeline_node_v1"
	currentAgentFanoutSummaryTraceKey  = "fanout_summary_v1"
	currentAgentPipelineStateTraceKey  = "pipeline_state_v1"
	currentAgentPipelineStateOutputMax = 64 * 1024
)

type currentAgentPipelineNodeV1 struct {
	Revision       int      `json:"revision"`
	NodeType       string   `json:"node_type"`
	NodeID         string   `json:"node_id"`
	SelectedBranch *string  `json:"selected_branch,omitempty"`
	TargetNode     *string  `json:"target_node,omitempty"`
	ChangedKeys    []string `json:"changed_keys,omitempty"`
	ItemCount      *int     `json:"item_count,omitempty"`
	Detail         *string  `json:"detail,omitempty"`
	Transition     *string  `json:"transition,omitempty"`
}

type currentAgentFanoutSummaryV1 struct {
	Revision       int     `json:"revision"`
	Activation     string  `json:"activation"`
	Kind           string  `json:"kind"`
	Node           string  `json:"node"`
	Worker         *string `json:"worker,omitempty"`
	WorkerKind     *string `json:"worker_kind,omitempty"`
	Total          int     `json:"total"`
	Completed      int     `json:"completed"`
	Running        int     `json:"running"`
	Remaining      int     `json:"remaining"`
	Paused         int     `json:"paused"`
	Failed         int     `json:"failed"`
	Cancelled      int     `json:"cancelled"`
	Join           *string `json:"join,omitempty"`
	Destination    *string `json:"destination,omitempty"`
	OnError        *string `json:"on_error,omitempty"`
	MaxConcurrency *int    `json:"max_concurrency,omitempty"`
}

type currentAgentPipelineStateV1 struct {
	Revision     int               `json:"revision"`
	Keys         []string          `json:"keys"`
	InternalKeys []string          `json:"internal_keys"`
	Truncated    bool              `json:"truncated"`
	Writers      map[string]string `json:"writers,omitempty"`
}

func decodeStrictCurrentAgentContract[T any](raw any, maxBytes int) (T, error) {
	var zero T
	encoded, err := json.Marshal(raw)
	if err != nil || len(encoded) > maxBytes {
		return zero, errors.New("trace contract exceeds size bound")
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	var parsed T
	if err := decoder.Decode(&parsed); err != nil {
		return zero, errors.New("invalid trace contract")
	}
	if token, err := decoder.Token(); !errors.Is(err, io.EOF) || token != nil {
		return zero, errors.New("trailing trace contract data")
	}
	return parsed, nil
}

func decodeCurrentAgentPipelineNodeV1(raw any) (currentAgentPipelineNodeV1, error) {
	parsed, err := decodeStrictCurrentAgentContract[currentAgentPipelineNodeV1](raw, currentAgentCodeResultMaxBytes)
	if err != nil {
		return parsed, err
	}
	invalid := errors.New("invalid pipeline_node_v1 metadata")
	if parsed.Revision != 1 || !codeTraceNodeID(parsed.NodeID) {
		return parsed, invalid
	}
	switch parsed.NodeType {
	case "router", "decision", "state_modifier", "split_out", "aggregate", "printer":
	default:
		return parsed, invalid
	}
	if parsed.SelectedBranch != nil && !codeTraceIdentity(*parsed.SelectedBranch, 256) {
		return parsed, invalid
	}
	if parsed.TargetNode != nil && *parsed.TargetNode != "END" && !codeTraceNodeID(*parsed.TargetNode) {
		return parsed, invalid
	}
	if parsed.Transition != nil && *parsed.Transition != "END" && !codeTraceNodeID(*parsed.Transition) {
		return parsed, invalid
	}
	if parsed.Detail != nil && (!codeTraceIdentity(*parsed.Detail, 256) || containsRawCodeSecret(*parsed.Detail)) {
		return parsed, invalid
	}
	if parsed.ItemCount != nil && (*parsed.ItemCount < 0 || *parsed.ItemCount > 100_000) {
		return parsed, invalid
	}
	if len(parsed.ChangedKeys) > 64 {
		return parsed, invalid
	}
	for _, key := range parsed.ChangedKeys {
		if !codeTraceIdentity(key, 128) || isOmittedPipelineStateKey(key) {
			return parsed, invalid
		}
	}
	return parsed, nil
}

func decodeCurrentAgentFanoutSummaryV1(raw any) (currentAgentFanoutSummaryV1, error) {
	parsed, err := decodeStrictCurrentAgentContract[currentAgentFanoutSummaryV1](raw, currentAgentCodeResultMaxBytes)
	if err != nil {
		return parsed, err
	}
	invalid := errors.New("invalid fanout_summary_v1 metadata")
	if parsed.Revision != 1 ||
		len(parsed.Activation) != 16 ||
		strings.Trim(parsed.Activation, "0123456789abcdef") != "" ||
		(parsed.Kind != "parallel" && parsed.Kind != "map") ||
		!codeTraceNodeID(parsed.Node) {
		return parsed, invalid
	}
	if parsed.Total < 0 || parsed.Total > 64 ||
		parsed.Completed < 0 || parsed.Running < 0 || parsed.Remaining < 0 ||
		parsed.Paused < 0 || parsed.Failed < 0 || parsed.Cancelled < 0 ||
		parsed.Completed+parsed.Running+parsed.Remaining+parsed.Paused+parsed.Failed+parsed.Cancelled != parsed.Total {
		return parsed, invalid
	}
	if parsed.Worker != nil && !codeTraceIdentity(*parsed.Worker, 128) {
		return parsed, invalid
	}
	if parsed.WorkerKind != nil && !codeTraceIdentity(*parsed.WorkerKind, 64) {
		return parsed, invalid
	}
	if parsed.Join != nil && *parsed.Join != "append" && *parsed.Join != "keyed" && *parsed.Join != "merge" {
		return parsed, invalid
	}
	if parsed.Destination != nil && !codeTraceIdentity(*parsed.Destination, 128) {
		return parsed, invalid
	}
	if parsed.OnError != nil && *parsed.OnError != "continue" && *parsed.OnError != "stop" {
		return parsed, invalid
	}
	if parsed.MaxConcurrency != nil && (*parsed.MaxConcurrency < 1 || *parsed.MaxConcurrency > 1024) {
		return parsed, invalid
	}
	return parsed, nil
}

func decodeCurrentAgentPipelineStateV1(raw any) (currentAgentPipelineStateV1, error) {
	parsed, err := decodeStrictCurrentAgentContract[currentAgentPipelineStateV1](raw, currentAgentCodeResultMaxBytes)
	if err != nil {
		return parsed, err
	}
	invalid := errors.New("invalid pipeline_state_v1 metadata")
	if parsed.Revision != 1 || parsed.Keys == nil || parsed.InternalKeys == nil ||
		len(parsed.Keys) > 256 || len(parsed.InternalKeys) > 256 {
		return parsed, invalid
	}
	for _, key := range parsed.Keys {
		if !codeTraceIdentity(key, 128) || isOmittedPipelineStateKey(key) {
			return parsed, invalid
		}
	}
	for _, key := range parsed.InternalKeys {
		if !codeTraceIdentity(key, 128) {
			return parsed, invalid
		}
	}
	if parsed.Writers != nil {
		if len(parsed.Writers) == 0 || len(parsed.Writers) > 256 {
			return parsed, invalid
		}
		for key, writer := range parsed.Writers {
			if !codeTraceIdentity(key, 128) || isOmittedPipelineStateKey(key) || !codeTraceIdentity(writer, 128) {
				return parsed, invalid
			}
		}
	}
	return parsed, nil
}

func normalizedCurrentAgentPipelineNodeV1(raw any) (any, bool) {
	parsed, err := decodeCurrentAgentPipelineNodeV1(raw)
	if err != nil {
		return nil, false
	}
	encoded, _ := json.Marshal(parsed)
	normalized, err := decodeCurrentAgentJSONValue(encoded)
	return normalized, err == nil
}

func normalizedCurrentAgentFanoutSummaryV1(raw any) (any, bool) {
	parsed, err := decodeCurrentAgentFanoutSummaryV1(raw)
	if err != nil {
		return nil, false
	}
	encoded, _ := json.Marshal(parsed)
	normalized, err := decodeCurrentAgentJSONValue(encoded)
	return normalized, err == nil
}

func normalizedCurrentAgentPipelineStateV1(raw any) (any, bool) {
	parsed, err := decodeCurrentAgentPipelineStateV1(raw)
	if err != nil {
		return nil, false
	}
	encoded, _ := json.Marshal(parsed)
	normalized, err := decodeCurrentAgentJSONValue(encoded)
	return normalized, err == nil
}

func validateCurrentAgentPipelineTraceDelta(delta currentAgentTraceDelta) error {
	traceKeys := []string{
		currentAgentCodeTraceKey,
		currentAgentCodeResultKey,
		currentAgentPipelineNodeTraceKey,
		currentAgentFanoutSummaryTraceKey,
		currentAgentPipelineStateTraceKey,
	}
	for _, call := range delta.toolCalls {
		metadata := currentAgentMap(call.entry, "metadata")
		toolMetadata := currentAgentMap(currentAgentMap(call.entry, "tool_meta"), "metadata")
		presentCount := 0
		for _, traceKey := range traceKeys {
			_, inMeta := metadata[traceKey]
			_, inToolMeta := toolMetadata[traceKey]
			if inMeta || inToolMeta {
				presentCount++
			}
		}
		if presentCount > 1 {
			return errors.New("conflicting multiple trace contracts in one tool call")
		}
		if err := validatePipelineNodeCallEntry(call.entry, metadata, toolMetadata); err != nil {
			return err
		}
		if err := validateFanoutSummaryCallEntry(call.entry, metadata, toolMetadata); err != nil {
			return err
		}
		if err := validatePipelineStateCallEntry(call.entry, metadata, toolMetadata); err != nil {
			return err
		}
	}
	return nil
}

func requireMatchedTraceMetadataPair(
	metadata, toolMetadata map[string]any,
	key string,
) (any, any, bool, error) {
	raw, hasMeta := metadata[key]
	alt, hasToolMeta := toolMetadata[key]
	if !hasMeta && !hasToolMeta {
		return nil, nil, false, nil
	}
	if !hasMeta || !hasToolMeta {
		return nil, nil, true, errors.New("conflicting pipeline trace metadata")
	}
	for _, md := range []map[string]any{metadata, toolMetadata} {
		encoded, err := json.Marshal(md)
		if err != nil || len(encoded) > currentAgentCodeResultMaxBytes {
			return nil, nil, true, errors.New("pipeline trace metadata exceeds 2048 bytes")
		}
	}
	return raw, alt, true, nil
}

func validateTraceNodeLabels(metadata, toolMetadata map[string]any, nodeType, nodeID string) error {
	for _, md := range []map[string]any{metadata, toolMetadata} {
		if md["node_type"] != nodeType || md["langgraph_node"] != nodeID || md["original_name"] != nodeID {
			return errors.New("conflicting pipeline trace node labels")
		}
	}
	return nil
}

func validatePipelineNodeCallEntry(entry, metadata, toolMetadata map[string]any) error {
	raw, alt, present, err := requireMatchedTraceMetadataPair(metadata, toolMetadata, currentAgentPipelineNodeTraceKey)
	if err != nil || !present {
		return err
	}
	parsedRaw, err := decodeCurrentAgentPipelineNodeV1(raw)
	if err != nil {
		return err
	}
	parsedAlt, err := decodeCurrentAgentPipelineNodeV1(alt)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(parsedRaw, parsedAlt) {
		return errors.New("conflicting pipeline_node_v1 metadata")
	}
	if err := validateTraceNodeLabels(metadata, toolMetadata, parsedRaw.NodeType, parsedRaw.NodeID); err != nil {
		return err
	}
	out, ok := entry["tool_output"].(string)
	if !ok || !validateBoundedSafeTraceOutput(out, currentAgentCodeOutputMaxBytes) {
		return errors.New("pipeline_node_v1 tool_output must be a bounded safe string")
	}
	return nil
}

func validateFanoutSummaryCallEntry(entry, metadata, toolMetadata map[string]any) error {
	raw, alt, present, err := requireMatchedTraceMetadataPair(metadata, toolMetadata, currentAgentFanoutSummaryTraceKey)
	if err != nil || !present {
		return err
	}
	parsedRaw, err := decodeCurrentAgentFanoutSummaryV1(raw)
	if err != nil {
		return err
	}
	parsedAlt, err := decodeCurrentAgentFanoutSummaryV1(alt)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(parsedRaw, parsedAlt) {
		return errors.New("conflicting fanout_summary_v1 metadata")
	}
	if err := validateTraceNodeLabels(metadata, toolMetadata, parsedRaw.Kind, parsedRaw.Node); err != nil {
		return err
	}
	if rawOut, exists := entry["tool_output"]; exists && rawOut != nil {
		out, ok := rawOut.(string)
		if !ok || out != "" {
			return errors.New("fanout_summary_v1 tool_output must be nil or empty")
		}
	}
	terminal := parsedRaw.Running == 0 && parsedRaw.Remaining == 0 && parsedRaw.Paused == 0
	if terminal {
		errored := parsedRaw.Failed > 0 || parsedRaw.Cancelled > 0
		if errored {
			errText, ok := entry["error"].(string)
			if entry["finish_reason"] != "error" || !ok || !codeTraceIdentity(errText, currentAgentCodeErrorMaxMessage) || containsRawCodeSecret(errText) {
				return errors.New("failed fanout_summary_v1 must carry safe error and finish_reason error")
			}
		} else if entry["finish_reason"] != "stop" || currentAgentTruthy(entry["error"]) {
			return errors.New("completed fanout_summary_v1 must carry finish_reason stop without error")
		}
	}
	return nil
}

func validatePipelineStateCallEntry(entry, metadata, toolMetadata map[string]any) error {
	raw, alt, present, err := requireMatchedTraceMetadataPair(metadata, toolMetadata, currentAgentPipelineStateTraceKey)
	if err != nil || !present {
		return err
	}
	parsedRaw, err := decodeCurrentAgentPipelineStateV1(raw)
	if err != nil {
		return err
	}
	parsedAlt, err := decodeCurrentAgentPipelineStateV1(alt)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(parsedRaw, parsedAlt) {
		return errors.New("conflicting pipeline_state_v1 metadata")
	}
	for _, md := range []map[string]any{metadata, toolMetadata} {
		if md["node_type"] != "pipeline_state" {
			return errors.New("conflicting pipeline_state_v1 node_type")
		}
	}
	out, ok := entry["tool_output"].(string)
	if !ok || !validateBoundedSafeTraceOutput(out, currentAgentPipelineStateOutputMax) {
		return errors.New("pipeline_state_v1 tool_output must be a bounded safe string")
	}
	return nil
}

func launchCapabilityPathNameFromOutput(raw any) string {
	var parsed map[string]any
	switch v := raw.(type) {
	case map[string]any:
		parsed = v
	case string:
		trimmed := strings.TrimSpace(v)
		if len(trimmed) == 0 || len(trimmed) > currentAgentToolOutputDecodeLimit || !strings.HasPrefix(trimmed, "{") {
			return ""
		}
		if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
			return ""
		}
	default:
		return ""
	}
	if parsed == nil {
		return ""
	}
	extractLast := func(container map[string]any) string {
		items, ok := container["parent_agent_path"].([]any)
		if !ok {
			return ""
		}
		for i := len(items) - 1; i >= 0; i-- {
			if s, ok := items[i].(string); ok {
				if cleaned := sanitizeCurrentAgentDisplayText(s, currentAgentDisplayTargetMaxRunes); cleaned != "" {
					return cleaned
				}
			}
		}
		return ""
	}
	if name := extractLast(parsed); name != "" {
		return name
	}
	for _, variant := range []string{"Completed", "Failed", "Paused"} {
		if nested, ok := parsed[variant].(map[string]any); ok {
			if name := extractLast(nested); name != "" {
				return name
			}
		}
	}
	return firstSanitizedCurrentAgentText(parsed, currentAgentDisplayTargetMaxRunes, "name", "entity_name")
}

func extractCurrentAgentDisplayTarget(toolName string, entry map[string]any) (target, loadedSkill, agentType string, isSemantic bool) {
	normalizedTool := strings.ToLower(strings.TrimSpace(toolName))
	if normalizedTool == "" {
		return "", "", "", false
	}
	rawToolMeta := currentAgentMap(entry, "tool_meta")
	inputs := currentAgentMap(entry, "tool_inputs")
	existingSkill := sanitizeCurrentAgentDisplayText(currentAgentString(rawToolMeta["loaded_skill"]), currentAgentDisplayTargetMaxRunes)

	switch normalizedTool {
	case "load_skill":
		isSemantic = true
		target = firstSanitizedCurrentAgentText(inputs, currentAgentDisplayTargetMaxRunes, "skill", "skill_name", "name")
		if target == "" {
			target = existingSkill
		}
		loadedSkill = target
	case "read_skill_file", "load_skill_resource":
		isSemantic = true
		target = firstSanitizedCurrentAgentText(inputs, currentAgentDisplayTargetMaxRunes, "path", "file", "file_path", "resource_path")
		if target == "" {
			target = firstSanitizedCurrentAgentText(inputs, currentAgentDisplayTargetMaxRunes, "skill", "skill_name")
		}
		loadedSkill = firstSanitizedCurrentAgentText(inputs, currentAgentDisplayTargetMaxRunes, "skill", "skill_name")
		if loadedSkill == "" {
			loadedSkill = existingSkill
		}
	case "run_skill_script":
		isSemantic = true
		target = firstSanitizedCurrentAgentText(inputs, currentAgentDisplayTargetMaxRunes, "script_path", "path", "file")
		if target == "" {
			target = firstSanitizedCurrentAgentText(inputs, currentAgentDisplayTargetMaxRunes, "skill", "skill_name")
		}
		loadedSkill = firstSanitizedCurrentAgentText(inputs, currentAgentDisplayTargetMaxRunes, "skill", "skill_name")
		if loadedSkill == "" {
			loadedSkill = existingSkill
		}
	case "list_skills":
		isSemantic = true
		target = firstSanitizedCurrentAgentText(inputs, currentAgentDisplayTargetMaxRunes, "query", "filter")
	case "read_project_context", "load_project_context":
		isSemantic = true
		target = firstSanitizedCurrentAgentText(inputs, currentAgentDisplayTargetMaxRunes, "entry_path", "path", "title", "query")
	case "search_project_context":
		isSemantic = true
		target = firstSanitizedCurrentAgentText(inputs, currentAgentDisplayTargetMaxRunes, "query")
	case "list_project_context":
		isSemantic = true
		target = firstSanitizedCurrentAgentText(inputs, currentAgentDisplayTargetMaxRunes, "prefix", "path")
	case "spawn_agent":
		isSemantic = true
		profile := currentAgentMap(inputs, "profile")
		target = firstSanitizedCurrentAgentText(profile, currentAgentDisplayTargetMaxRunes, "name")
		if target == "" {
			target = firstSanitizedCurrentAgentText(inputs, currentAgentDisplayTargetMaxRunes, "display_name", "label")
		}
	case "launch_capability":
		isSemantic = true
		kind := strings.ToLower(firstSanitizedCurrentAgentText(inputs, 64, "kind"))
		switch kind {
		case "pipeline":
			agentType = "pipeline"
		case "agent", "application":
			agentType = "application"
		}
		target = launchCapabilityPathNameFromOutput(entry["tool_output"])
		if target == "" {
			target = firstSanitizedCurrentAgentText(inputs, currentAgentDisplayTargetMaxRunes, "name")
		}
		if target == "" && kind != "" && inputs != nil {
			if text, isText := inputs["id"].(string); isText {
				if id, ok := objectids.Param[objectids.ObjectID](text); ok {
					target = sanitizeCurrentAgentDisplayText(fmt.Sprintf("%s %s", kind, id), currentAgentDisplayTargetMaxRunes)
				}
			}
		}
	}
	return target, loadedSkill, agentType, isSemantic
}

// recordAgentToolCalls writes the durable per-tool-call record for the tools an
// AGENT called inside this turn (issue 618).
//
// This is the half the analytics TOOL dimension was missing and the half that
// matters most: the explicit tool run — the test button and MCP tools/call — is
// the small end of tool usage, and everything an agent reaches for during a
// chat turn was recorded nowhere a project-wide read could reach.
// p_<id>.chat_message_trace_step holds it, but it is per-tenant, carries no
// toolkit id, and covers chat turns only, so a Tools tab built on it would
// silently exclude the other producer.
//
// It writes in the CALLER'S TRANSACTION on purpose. The record describes the
// trace step reconciled immediately above it, and a record committed on another
// connection could outlive a rollback of the turn it claims to describe.
//
// It is keyed by (message group, run id) — the same natural key the reconcile
// above matches rows by — so a streaming turn, which re-projects the same tool
// call on every partial message as its output and finish time arrive, updates
// one record rather than counting one call many times.
//
// executionID is frame.Fence.ExecutionID — the same value
// lockCurrentAgentMessageGroup above already matched against
// message_group.task_id, and the value the gateway writes onto
// gateway.llm_request_logs.execution_id (shared 0100). Stamping it here (#875)
// is what lets a cost read correlate this tool call back to the LLM spend of
// the execution it ran inside, the way GetAgentAnalytics already correlates an
// execution to an agent — see internal/api/v2/analytics/estimate.go. Before
// this it was left NULL for every agent-turn row, so the only tool calls a
// cost read could ever reach were explicit runs (toolkit.call_tool.v1), which
// make no LLM call at all.
func (p *postgresCurrentAgentTraceProjector) recordAgentToolCalls(
	ctx context.Context,
	tx sqlExecutor,
	projectID objectids.ProjectID,
	messageGroupID objectids.MessageID,
	executionID string,
	generation uint64,
	changed []currentAgentTraceRow,
	occurredAt time.Time,
) error {
	records := make([]ToolCallRecord, 0, len(changed))
	for _, row := range changed {
		if row.kind != "tool_call" || row.toolName == "" || row.runID == "" {
			continue
		}
		started := occurredAt
		if row.startedAt != nil {
			started = *row.startedAt
		}
		if started.IsZero() {
			// A call the producer cannot time is recorded at the moment its
			// frame arrived rather than dropped: a missing timestamp must not
			// silently shrink a count.
			started = time.Now().UTC()
		}
		record := ToolCallRecord{
			ProjectID: projectID,
			Source:    ToolCallSourceAgentTurn,
			SourceRef: messageGroupID.String() + ":" + row.runID,
			// The toolkit id is the WORKER's: the native worker names the
			// frozen toolkit row it bound the tool from (demo issue 6). A
			// frame without one stores NULL. Resolving the name back to a row
			// here would store a guess as a fact, so it is never done.
			ToolkitID:   currentAgentToolkitIDAttr(row.attrs),
			ToolkitName: currentAgentToolkitAttr(row.attrs, "toolkit_name"),
			ToolkitType: currentAgentToolkitAttr(row.attrs, "toolkit_type"),
			ToolName:    row.toolName,
			StartedAt:   started,
			IsError:     row.isError,
			ExecutionID: executionID,
		}
		if row.finishedAt != nil && !row.finishedAt.Before(started) {
			record.FinishedAt = *row.finishedAt
		}
		records = append(records, record)
	}
	if len(records) == 0 {
		return nil
	}
	ready, err := p.toolRecordsAvailable(ctx, tx)
	if err != nil || !ready {
		return err
	}
	// The person who started the turn owns every tool call inside it, so the
	// per-person tool counts include them (#3312).
	actor, err := agentTurnActor(ctx, tx, projectID, executionID, generation)
	if err != nil {
		return err
	}
	for i := range records {
		records[i].ActorUserID = actor
	}
	return RecordToolCalls(ctx, tx, records)
}

// agentTurnActor is the person who started the execution: the admitted job's
// actor id, which the start path writes as the person's decimal id. It is 0
// (recorded as NULL) when the job has no person, as for a run no one started,
// or an actor that is not a user id.
func agentTurnActor(
	ctx context.Context,
	tx sqlExecutor,
	projectID objectids.ProjectID,
	executionID string,
	generation uint64,
) (objectids.UserID, error) {
	var actor string
	err := tx.QueryRow(ctx, `
SELECT actor_id
FROM elitea_runtime.execution_jobs
WHERE execution_id = $1
  AND generation = $2
  AND resource_project_id = $3`,
		executionID, int64(generation), projectID,
	).Scan(&actor)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.UserID{}, nil
	}
	if err != nil {
		return objectids.UserID{}, fmt.Errorf("load agent turn actor: %w", err)
	}
	id, err := objectids.ParseUserID(actor)
	if err != nil || !id.Valid() {
		return objectids.UserID{}, nil
	}
	return id, nil
}

// currentAgentToolkitAttr reads one allowlisted toolkit attribute out of a
// projected tool-call row.
//
// The attributes are NESTED, in two places, because currentAgentToolCallAttrs
// folds the worker's `metadata` and its `tool_meta.metadata` separately and the
// worker fills whichever one its emitting frame carried. Reading the top level
// finds neither, which is the shape of bug that would leave every recorded
// toolkit name empty while every test on the trace row still passed.
func currentAgentToolkitAttr(attrs map[string]any, key string) string {
	if value := currentAgentString(currentAgentMap(attrs, "metadata")[key]); value != "" {
		return value
	}
	toolMeta := currentAgentMap(attrs, "tool_meta")
	return currentAgentString(currentAgentMap(toolMeta, "metadata")[key])
}

// currentAgentToolkitIDAttr reads the optional toolkit id out of the same two
// nested places as currentAgentToolkitAttr. Zero means "not named".
func currentAgentToolkitIDAttr(attrs map[string]any) objectids.ToolkitID {
	if id, ok := currentAgentToolkitID(currentAgentMap(attrs, "metadata")["toolkit_id"]); ok {
		return id
	}
	toolMeta := currentAgentMap(attrs, "tool_meta")
	id, _ := currentAgentToolkitID(currentAgentMap(toolMeta, "metadata")["toolkit_id"])
	return id
}

// currentAgentToolkitID accepts the canonical GUID text of a toolkit, as a JSON
// decode or a jsonb round trip produces it. Anything else (a number, other
// text, the nil GUID) is not an id.
func currentAgentToolkitID(value any) (objectids.ToolkitID, bool) {
	switch typed := value.(type) {
	case string:
		return objectids.Param[objectids.ToolkitID](typed)
	case objectids.ToolkitID:
		return typed, typed.Valid()
	}
	return objectids.ToolkitID{}, false
}

// toolRecordsAvailable probes the analytics record table, caching only the
// positive answer. See the field comment on toolRecordsReady.
func (p *postgresCurrentAgentTraceProjector) toolRecordsAvailable(
	ctx context.Context,
	tx sqlExecutor,
) (bool, error) {
	if p.toolRecordsReady.Load() {
		return true, nil
	}
	var ready bool
	if err := tx.QueryRow(ctx,
		`SELECT to_regclass('elitea_runtime.tool_call_records') IS NOT NULL`,
	).Scan(&ready); err != nil {
		return false, fmt.Errorf("inspect tool call record table: %w", err)
	}
	if ready {
		p.toolRecordsReady.Store(true)
	}
	return ready, nil
}

type encodedCurrentAgentTraceRow struct {
	row        currentAgentTraceRow
	toolInputs []byte
	attrs      []byte
}

func reconcileCurrentAgentTraceRows(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	messageGroupID objectids.MessageID,
	existing,
	desired []currentAgentTraceRow,
) error {
	_, err := reconcileCurrentAgentTraceRowsDiff(ctx, tx, schema, messageGroupID, existing, desired)
	return err
}

func reconcileCurrentAgentTraceRowsDiff(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	messageGroupID objectids.MessageID,
	existing,
	desired []currentAgentTraceRow,
) ([]currentAgentTraceRow, error) {
	existingByKey := make(map[string]currentAgentTraceRow, len(existing))
	for _, row := range existing {
		existingByKey[currentAgentTraceNaturalKey(row, fmt.Sprintf("existing:%s", row.id))] = row
	}
	seen := make(map[string]struct{}, len(desired))
	toUpdate := make([]encodedCurrentAgentTraceRow, 0, len(desired))
	updateIdxByID := make(map[objectids.ObjectID]int, len(desired))
	toInsert := make([]encodedCurrentAgentTraceRow, 0, len(desired))
	changedToolCalls := make([]currentAgentTraceRow, 0, len(desired))

	for index, row := range desired {
		key := currentAgentTraceNaturalKey(row, fmt.Sprintf("new:%d", index))
		desiredInputs, desiredAttrs, err := encodeCurrentAgentTraceJSON(row)
		if err != nil {
			return nil, err
		}
		if current, ok := existingByKey[key]; ok {
			row.id = current.id
			currentInputs, currentAttrs, err := encodeCurrentAgentTraceJSON(current)
			if err != nil {
				return nil, err
			}
			if !currentAgentTraceRowsEqual(current, currentInputs, currentAttrs, row, desiredInputs, desiredAttrs) {
				encoded := encodedCurrentAgentTraceRow{
					row:        row,
					toolInputs: desiredInputs,
					attrs:      desiredAttrs,
				}
				if pos, queued := updateIdxByID[row.id]; queued {
					toUpdate[pos] = encoded
				} else {
					updateIdxByID[row.id] = len(toUpdate)
					toUpdate = append(toUpdate, encoded)
				}
				if row.kind == "tool_call" && !currentAgentToolCallRecordEqual(current, row) {
					changedToolCalls = append(changedToolCalls, row)
				}
			}
		} else {
			toInsert = append(toInsert, encodedCurrentAgentTraceRow{
				row:        row,
				toolInputs: desiredInputs,
				attrs:      desiredAttrs,
			})
			if row.kind == "tool_call" {
				changedToolCalls = append(changedToolCalls, row)
			}
		}
		seen[key] = struct{}{}
	}

	toDeleteIDs := make([]objectids.ObjectID, 0, len(existing))
	for _, row := range existing {
		key := currentAgentTraceNaturalKey(row, fmt.Sprintf("existing:%s", row.id))
		if _, ok := seen[key]; !ok {
			toDeleteIDs = append(toDeleteIDs, row.id)
		}
	}

	if len(toDeleteIDs) > 0 {
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			"DELETE FROM %s WHERE message_group_id = $1 AND id = ANY($2::uuid[])",
			schema+".chat_message_trace_step",
		), messageGroupID, toDeleteIDs); err != nil {
			return nil, fmt.Errorf("delete collapsed current agent trace rows: %w", err)
		}
	}
	if len(toUpdate) > 0 {
		if err := updateCurrentAgentTraceRows(ctx, tx, schema, messageGroupID, toUpdate); err != nil {
			return nil, err
		}
	}
	if len(toInsert) > 0 {
		if err := insertCurrentAgentTraceRows(ctx, tx, schema, messageGroupID, toInsert); err != nil {
			return nil, err
		}
	}
	return changedToolCalls, nil
}

func currentAgentTraceRowsEqual(
	existing currentAgentTraceRow,
	existingToolInputs []byte,
	existingAttrs []byte,
	desired currentAgentTraceRow,
	desiredToolInputs []byte,
	desiredAttrs []byte,
) bool {
	return existing.messageGroupID == desired.messageGroupID &&
		existing.kind == desired.kind &&
		existing.runID == desired.runID &&
		existing.parentAgentName == desired.parentAgentName &&
		existing.parentAgentCallID == desired.parentAgentCallID &&
		currentAgentTimePtrEqual(existing.startedAt, desired.startedAt) &&
		currentAgentTimePtrEqual(existing.finishedAt, desired.finishedAt) &&
		existing.isError == desired.isError &&
		existing.hasVisibleContent == desired.hasVisibleContent &&
		existing.toolName == desired.toolName &&
		currentAgentStringPtrEqual(existing.toolOutput, desired.toolOutput) &&
		existing.finishReason == desired.finishReason &&
		existing.stepType == desired.stepType &&
		currentAgentStringPtrEqual(existing.text, desired.text) &&
		currentAgentStringPtrEqual(existing.thinking, desired.thinking) &&
		existing.modelName == desired.modelName &&
		bytes.Equal(existingToolInputs, desiredToolInputs) &&
		bytes.Equal(existingAttrs, desiredAttrs)
}

func currentAgentToolCallRecordEqual(existing, desired currentAgentTraceRow) bool {
	return existing.startedAt != nil &&
		desired.startedAt != nil &&
		existing.startedAt.Equal(*desired.startedAt) &&
		currentAgentTimePtrEqual(existing.finishedAt, desired.finishedAt) &&
		existing.isError == desired.isError &&
		existing.toolName == desired.toolName &&
		existing.runID == desired.runID &&
		currentAgentToolkitIDAttr(existing.attrs) == currentAgentToolkitIDAttr(desired.attrs) &&
		currentAgentToolkitAttr(existing.attrs, "toolkit_name") == currentAgentToolkitAttr(desired.attrs, "toolkit_name") &&
		currentAgentToolkitAttr(existing.attrs, "toolkit_type") == currentAgentToolkitAttr(desired.attrs, "toolkit_type")
}

func currentAgentTimePtrEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func currentAgentStringPtrEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func currentAgentTraceNaturalKey(row currentAgentTraceRow, fallback string) string {
	if row.runID != "" {
		return row.kind + ":run:" + row.runID
	}
	if row.kind == "thinking_step" && row.startedAt != nil {
		return row.kind + ":timestamp:" + row.startedAt.UTC().Format(time.RFC3339Nano)
	}
	return row.kind + ":object:" + fallback
}

func updateCurrentAgentTraceRows(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	messageGroupID objectids.MessageID,
	rows []encodedCurrentAgentTraceRow,
) error {
	if len(rows) == 1 {
		item := rows[0]
		command, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s
SET kind = $2, run_id = NULLIF($3, ''), parent_agent_name = NULLIF($4, ''),
    parent_agent_call_id = NULLIF($5, ''), started_at = $6, finished_at = $7,
    is_error = $8, has_visible_content = $9, tool_name = NULLIF($10, ''),
    tool_inputs = $11::jsonb, tool_output = $12,
    finish_reason = NULLIF($13, ''), step_type = NULLIF($14, ''),
    text = $15, thinking = $16, model_name = NULLIF($17, ''), attrs = $18::jsonb
WHERE id = $1 AND message_group_id = $19`, schema+".chat_message_trace_step"),
			item.row.id, item.row.kind, item.row.runID, item.row.parentAgentName, item.row.parentAgentCallID,
			item.row.startedAt, item.row.finishedAt, item.row.isError, item.row.hasVisibleContent,
			item.row.toolName, item.toolInputs, item.row.toolOutput, item.row.finishReason, item.row.stepType,
			item.row.text, item.row.thinking, item.row.modelName, item.attrs, messageGroupID,
		)
		if err != nil {
			return fmt.Errorf("update current agent trace row: %w", err)
		}
		if command.RowsAffected() != 1 {
			return errors.New("current agent trace row update lost its target")
		}
		return nil
	}

	n := len(rows)
	ids := make([]objectids.ObjectID, n)
	kinds := make([]string, n)
	runIDs := make([]string, n)
	parentNames := make([]string, n)
	parentCallIDs := make([]string, n)
	startedAts := make([]*time.Time, n)
	finishedAts := make([]*time.Time, n)
	isErrors := make([]bool, n)
	hasVisible := make([]bool, n)
	toolNames := make([]string, n)
	toolInputs := make([]*string, n)
	toolOutputs := make([]*string, n)
	finishReasons := make([]string, n)
	stepTypes := make([]string, n)
	texts := make([]*string, n)
	thinkings := make([]*string, n)
	modelNames := make([]string, n)
	attrs := make([]string, n)

	for i, item := range rows {
		ids[i] = item.row.id
		kinds[i] = item.row.kind
		runIDs[i] = item.row.runID
		parentNames[i] = item.row.parentAgentName
		parentCallIDs[i] = item.row.parentAgentCallID
		startedAts[i] = item.row.startedAt
		finishedAts[i] = item.row.finishedAt
		isErrors[i] = item.row.isError
		hasVisible[i] = item.row.hasVisibleContent
		toolNames[i] = item.row.toolName
		if len(item.toolInputs) > 0 {
			s := string(item.toolInputs)
			toolInputs[i] = &s
		}
		toolOutputs[i] = item.row.toolOutput
		finishReasons[i] = item.row.finishReason
		stepTypes[i] = item.row.stepType
		texts[i] = item.row.text
		thinkings[i] = item.row.thinking
		modelNames[i] = item.row.modelName
		attrs[i] = string(item.attrs)
	}

	command, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s AS t
SET kind = u.kind,
    run_id = NULLIF(u.run_id, ''),
    parent_agent_name = NULLIF(u.parent_agent_name, ''),
    parent_agent_call_id = NULLIF(u.parent_agent_call_id, ''),
    started_at = u.started_at,
    finished_at = u.finished_at,
    is_error = u.is_error,
    has_visible_content = u.has_visible_content,
    tool_name = NULLIF(u.tool_name, ''),
    tool_inputs = u.tool_inputs::jsonb,
    tool_output = u.tool_output,
    finish_reason = NULLIF(u.finish_reason, ''),
    step_type = NULLIF(u.step_type, ''),
    text = u.text,
    thinking = u.thinking,
    model_name = NULLIF(u.model_name, ''),
    attrs = u.attrs::jsonb
FROM unnest(
    $2::uuid[], $3::text[], $4::text[], $5::text[], $6::text[],
    $7::timestamptz[], $8::timestamptz[], $9::boolean[], $10::boolean[],
    $11::text[], $12::text[], $13::text[], $14::text[], $15::text[],
    $16::text[], $17::text[], $18::text[], $19::text[]
) AS u(
    id, kind, run_id, parent_agent_name, parent_agent_call_id,
    started_at, finished_at, is_error, has_visible_content,
    tool_name, tool_inputs, tool_output, finish_reason, step_type,
    text, thinking, model_name, attrs
)
WHERE t.id = u.id
  AND t.message_group_id = $1`, schema+".chat_message_trace_step"),
		messageGroupID, ids, kinds, runIDs, parentNames, parentCallIDs,
		startedAts, finishedAts, isErrors, hasVisible,
		toolNames, toolInputs, toolOutputs, finishReasons, stepTypes,
		texts, thinkings, modelNames, attrs,
	)
	if err != nil {
		return fmt.Errorf("update current agent trace rows batch: %w", err)
	}
	if int(command.RowsAffected()) != n {
		return errors.New("current agent trace row update lost its target")
	}
	return nil
}

func insertCurrentAgentTraceRows(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	messageGroupID objectids.MessageID,
	rows []encodedCurrentAgentTraceRow,
) error {
	if len(rows) == 1 {
		item := rows[0]
		command, err := tx.Exec(ctx, fmt.Sprintf(`
INSERT INTO %s (
    message_group_id, kind, run_id, parent_agent_name, parent_agent_call_id,
    started_at, finished_at, is_error, has_visible_content, tool_name,
    tool_inputs, tool_output, finish_reason, step_type, text, thinking,
    model_name, attrs
) VALUES (
    $1, $2, NULLIF($3, ''), NULLIF($4, ''), NULLIF($5, ''),
    $6, $7, $8, $9, NULLIF($10, ''), $11::jsonb, $12,
    NULLIF($13, ''), NULLIF($14, ''), $15, $16, NULLIF($17, ''), $18::jsonb
)`, schema+".chat_message_trace_step"),
			messageGroupID, item.row.kind, item.row.runID, item.row.parentAgentName,
			item.row.parentAgentCallID, item.row.startedAt, item.row.finishedAt, item.row.isError,
			item.row.hasVisibleContent, item.row.toolName, item.toolInputs, item.row.toolOutput,
			item.row.finishReason, item.row.stepType, item.row.text, item.row.thinking, item.row.modelName, item.attrs,
		)
		if err != nil {
			return fmt.Errorf("insert current agent trace row: %w", err)
		}
		if command.RowsAffected() != 1 {
			return errors.New("current agent trace row was not inserted")
		}
		return nil
	}

	n := len(rows)
	kinds := make([]string, n)
	runIDs := make([]string, n)
	parentNames := make([]string, n)
	parentCallIDs := make([]string, n)
	startedAts := make([]*time.Time, n)
	finishedAts := make([]*time.Time, n)
	isErrors := make([]bool, n)
	hasVisible := make([]bool, n)
	toolNames := make([]string, n)
	toolInputs := make([]*string, n)
	toolOutputs := make([]*string, n)
	finishReasons := make([]string, n)
	stepTypes := make([]string, n)
	texts := make([]*string, n)
	thinkings := make([]*string, n)
	modelNames := make([]string, n)
	attrs := make([]string, n)

	for i, item := range rows {
		kinds[i] = item.row.kind
		runIDs[i] = item.row.runID
		parentNames[i] = item.row.parentAgentName
		parentCallIDs[i] = item.row.parentAgentCallID
		startedAts[i] = item.row.startedAt
		finishedAts[i] = item.row.finishedAt
		isErrors[i] = item.row.isError
		hasVisible[i] = item.row.hasVisibleContent
		toolNames[i] = item.row.toolName
		if len(item.toolInputs) > 0 {
			s := string(item.toolInputs)
			toolInputs[i] = &s
		}
		toolOutputs[i] = item.row.toolOutput
		finishReasons[i] = item.row.finishReason
		stepTypes[i] = item.row.stepType
		texts[i] = item.row.text
		thinkings[i] = item.row.thinking
		modelNames[i] = item.row.modelName
		attrs[i] = string(item.attrs)
	}

	command, err := tx.Exec(ctx, fmt.Sprintf(`
INSERT INTO %s (
    message_group_id, kind, run_id, parent_agent_name, parent_agent_call_id,
    started_at, finished_at, is_error, has_visible_content, tool_name,
    tool_inputs, tool_output, finish_reason, step_type, text, thinking,
    model_name, attrs
)
SELECT $1,
       u.kind,
       NULLIF(u.run_id, ''),
       NULLIF(u.parent_agent_name, ''),
       NULLIF(u.parent_agent_call_id, ''),
       u.started_at,
       u.finished_at,
       u.is_error,
       u.has_visible_content,
       NULLIF(u.tool_name, ''),
       u.tool_inputs::jsonb,
       u.tool_output,
       NULLIF(u.finish_reason, ''),
       NULLIF(u.step_type, ''),
       u.text,
       u.thinking,
       NULLIF(u.model_name, ''),
       u.attrs::jsonb
FROM unnest(
    $2::text[], $3::text[], $4::text[], $5::text[],
    $6::timestamptz[], $7::timestamptz[], $8::boolean[], $9::boolean[],
    $10::text[], $11::text[], $12::text[], $13::text[], $14::text[],
    $15::text[], $16::text[], $17::text[], $18::text[]
) AS u(
    kind, run_id, parent_agent_name, parent_agent_call_id,
    started_at, finished_at, is_error, has_visible_content,
    tool_name, tool_inputs, tool_output, finish_reason, step_type,
    text, thinking, model_name, attrs
)`, schema+".chat_message_trace_step"),
		messageGroupID, kinds, runIDs, parentNames, parentCallIDs,
		startedAts, finishedAts, isErrors, hasVisible,
		toolNames, toolInputs, toolOutputs, finishReasons, stepTypes,
		texts, thinkings, modelNames, attrs,
	)
	if err != nil {
		return fmt.Errorf("insert current agent trace rows batch: %w", err)
	}
	if int(command.RowsAffected()) != n {
		return errors.New("current agent trace rows were not inserted")
	}
	return nil
}

func encodeCurrentAgentTraceJSON(row currentAgentTraceRow) ([]byte, []byte, error) {
	var toolInputs []byte
	var err error
	if row.toolInputs != nil {
		toolInputs, err = json.Marshal(row.toolInputs)
		if err != nil {
			return nil, nil, errors.New("encode current agent tool inputs")
		}
	}
	attrs := row.attrs
	if attrs == nil {
		attrs = map[string]any{}
	}
	encodedAttrs, err := json.Marshal(attrs)
	if err != nil {
		return nil, nil, errors.New("encode current agent trace attrs")
	}
	return toolInputs, encodedAttrs, nil
}

func currentAgentMap(value map[string]any, key string) map[string]any {
	if value == nil {
		return nil
	}
	result, _ := value[key].(map[string]any)
	return result
}

func cloneCurrentAgentMap(value map[string]any) map[string]any {
	result := make(map[string]any, len(value))
	for key, item := range value {
		result[key] = item
	}
	return result
}

func currentAgentString(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.ReplaceAll(typed, "\x00", "")
	case json.Number:
		return typed.String()
	case int:
		return fmt.Sprint(typed)
	case int64:
		return fmt.Sprint(typed)
	default:
		return ""
	}
}

func boundedCurrentAgentString(value string) string {
	value = strings.ReplaceAll(value, "\x00", "")
	if utf8.RuneCountInString(value) <= currentAgentTraceMaxStringRunes {
		return value
	}
	runes := []rune(value)
	return string(runes[:currentAgentTraceMaxStringRunes])
}

func currentAgentStringPointer(value any) *string {
	if value == nil {
		return nil
	}
	text, ok := value.(string)
	if !ok {
		return nil
	}
	text = strings.ReplaceAll(text, "\x00", "")
	return &text
}

func stringPointerValue(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func currentAgentTimeString(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func parseCurrentAgentTime(value any) *time.Time {
	text := currentAgentString(value)
	if text == "" {
		return nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, text)
	if err != nil || parsed.IsZero() {
		return nil
	}
	parsed = parsed.UTC()
	return &parsed
}

func currentAgentTruthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case json.Number:
		return typed.String() != "0" && typed.String() != "0.0"
	case []any:
		return len(typed) != 0
	case map[string]any:
		return len(typed) != 0
	default:
		return true
	}
}

func currentAgentVisible(text, thinking *string, hierarchy map[string]any) bool {
	return (text != nil && strings.TrimSpace(*text) != "") ||
		(thinking != nil && strings.TrimSpace(*thinking) != "") ||
		currentAgentString(hierarchy["parent_agent_name"]) != "" ||
		hierarchy["parent_agent_path"] != nil
}

func sanitizeCurrentAgentJSON(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		result := make(map[string]any, len(typed))
		for key, item := range typed {
			result[strings.ReplaceAll(key, "\x00", "")] = sanitizeCurrentAgentJSON(item)
		}
		return result
	case []any:
		result := make([]any, len(typed))
		for index, item := range typed {
			result[index] = sanitizeCurrentAgentJSON(item)
		}
		return result
	case string:
		return strings.ReplaceAll(typed, "\x00", "")
	default:
		return value
	}
}

func currentAgentNilIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}

var (
	toolErrorBearerPattern      = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{4,}`)
	toolErrorTokenPrefixPattern = regexp.MustCompile(`\b(?:elitea_pat_[0-9]+_[A-Za-z0-9_-]{43}|sk-[A-Za-z0-9_-]{8,}|ghp_[A-Za-z0-9]{10,}|gho_[A-Za-z0-9]{10,}|github_pat_[A-Za-z0-9_]{10,}|xox[baprs]-[A-Za-z0-9-]+|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{20,}|eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*)`)
	toolErrorPEMPattern         = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`)
	toolErrorDSNPattern         = regexp.MustCompile(`(?i)\b(?:postgres(?:ql)?|mysql|redis|rediss|amqp|amqps|mongodb(?:\+srv)?)://[^\s"'` + "`" + `<>]+`)
	toolErrorSecretKVPattern    = regexp.MustCompile(`(?i)(["']?\b(?:password|passwd|pwd|secret|api_key|apikey|token|authorization|access_token|refresh_token)\b["']?)\s*[:=]\s*(?:"[^"]*"|'[^']*'|[^\s,;}\]]+)`)
	toolErrorURLPattern         = regexp.MustCompile(`(?i)\bhttps?://[^\s"'<>]+`)
	toolErrorSQLPattern         = regexp.MustCompile(`(?i)\b(?:SELECT\s+.+?\s+FROM\s+|INSERT\s+INTO\s+|UPDATE\s+[a-z0-9_."]+\s+SET\s+|DELETE\s+FROM\s+|CREATE\s+TABLE\s+|ALTER\s+TABLE\s+|DROP\s+TABLE\s+)[^\n;]*`)
	toolErrorStackLinePattern   = regexp.MustCompile(`(?i)^\s*(?:Traceback \(most recent call last\):|File ".*", line \d+|goroutine \d+ \[|at .+\(.*:\d+.*\)|\d+:\s+0x[0-9a-f]+|stack backtrace:|runtime/debug\.|panic:)`)
)

const (
	maxToolErrorOutputBytes  = 16 * 1024
	maxToolErrorSummaryBytes = 512
)

func truncateUTF8Bytes(raw string, maxBytes int) string {
	if len(raw) <= maxBytes {
		return raw
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(raw[end]) {
		end--
	}
	return raw[:end]
}

func isInternalToolErrorURL(raw string) bool {
	lower := strings.ToLower(raw)
	rest := strings.TrimPrefix(strings.TrimPrefix(lower, "https://"), "http://")
	if idx := strings.IndexAny(rest, "/?#"); idx >= 0 {
		rest = rest[:idx]
	}
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		rest = rest[at+1:]
	}
	host := rest
	if strings.HasPrefix(rest, "[") {
		if end := strings.Index(rest, "]"); end >= 0 {
			host = rest[:end+1]
		}
	} else if colon := strings.IndexByte(rest, ':'); colon >= 0 {
		host = rest[:colon]
	}
	if host == "" {
		return false
	}
	if host == "localhost" || host == "127.0.0.1" || host == "[::1]" ||
		strings.HasPrefix(host, "10.") ||
		strings.HasPrefix(host, "192.168.") ||
		strings.HasPrefix(host, "169.254.") ||
		strings.HasSuffix(host, ".internal") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".svc") ||
		strings.HasSuffix(host, ".cluster.local") {
		return true
	}
	if strings.HasPrefix(host, "172.") {
		parts := strings.SplitN(strings.TrimPrefix(host, "172."), ".", 2)
		if len(parts) > 0 && len(parts[0]) == 2 && parts[0] >= "16" && parts[0] <= "31" {
			return true
		}
	}
	return !strings.Contains(host, ".")
}

func sanitizeToolErrorText(raw string) string {
	cleaned := strings.ReplaceAll(raw, "\x00", "")
	cleaned = toolErrorPEMPattern.ReplaceAllString(cleaned, "[REDACTED_KEY]")
	cleaned = toolErrorDSNPattern.ReplaceAllString(cleaned, "[REDACTED_DSN]")
	cleaned = toolErrorBearerPattern.ReplaceAllString(cleaned, "$1 [REDACTED]")
	cleaned = toolErrorTokenPrefixPattern.ReplaceAllString(cleaned, "[REDACTED]")
	cleaned = toolErrorSecretKVPattern.ReplaceAllString(cleaned, "$1=[REDACTED]")
	cleaned = toolErrorURLPattern.ReplaceAllStringFunc(cleaned, func(match string) string {
		if isInternalToolErrorURL(match) {
			return "[REDACTED_INTERNAL_URL]"
		}
		return match
	})
	cleaned = toolErrorSQLPattern.ReplaceAllString(cleaned, "[REDACTED_SQL]")

	lines := strings.Split(cleaned, "\n")
	filtered := make([]string, 0, len(lines))
	inStack := false
	for _, line := range lines {
		if toolErrorStackLinePattern.MatchString(line) {
			if !inStack {
				filtered = append(filtered, "[REDACTED_STACK_TRACE]")
				inStack = true
			}
			continue
		}
		inStack = false
		filtered = append(filtered, line)
	}
	out := strings.TrimSpace(strings.Join(filtered, "\n"))
	return truncateUTF8Bytes(out, maxToolErrorOutputBytes)
}

func isSensitiveToolErrorJSONKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "password", "passwd", "pwd", "secret", "api_key", "apikey", "token", "authorization", "access_token", "refresh_token":
		return true
	default:
		return false
	}
}

func sanitizeToolErrorJSONValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, v := range typed {
			cleanKey := strings.ReplaceAll(k, "\x00", "")
			if isSensitiveToolErrorJSONKey(cleanKey) {
				if strVal, ok := v.(string); ok {
					if strings.TrimSpace(strVal) == "" {
						out[cleanKey] = ""
					} else {
						out[cleanKey] = "[REDACTED]"
					}
					continue
				}
			}
			out[cleanKey] = sanitizeToolErrorJSONValue(v)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, v := range typed {
			out[i] = sanitizeToolErrorJSONValue(v)
		}
		return out
	case string:
		return sanitizeToolErrorText(typed)
	default:
		return value
	}
}

func sanitizeToolErrorOutputPointer(raw *string) *string {
	if raw == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*raw)
	if trimmed == "" {
		return raw
	}
	var parsed any
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
			sanitized := sanitizeToolErrorJSONValue(parsed)
			if encoded, err := json.Marshal(sanitized); err == nil {
				text := truncateUTF8Bytes(string(encoded), maxToolErrorOutputBytes)
				return &text
			}
		}
	}
	text := sanitizeToolErrorText(*raw)
	return &text
}

func extractToolErrorSummary(sanitizedOutput string) string {
	trimmed := strings.TrimSpace(sanitizedOutput)
	if trimmed == "" {
		return "Tool execution failed"
	}
	var obj map[string]any
	if strings.HasPrefix(trimmed, "{") && json.Unmarshal([]byte(trimmed), &obj) == nil {
		for _, key := range []string{"error", "message", "detail", "details", "reason"} {
			if msg := extractNestedErrorText(obj[key]); msg != "" {
				return truncateUTF8Bytes(msg, maxToolErrorSummaryBytes)
			}
		}
	}
	return truncateUTF8Bytes(trimmed, maxToolErrorSummaryBytes)
}

func extractNestedErrorText(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case map[string]any:
		for _, key := range []string{"message", "error", "detail", "code"} {
			if s, ok := typed[key].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

// CHUNKED TOOL OUTPUT, THE REASSEMBLY HALF (#956).
//
// A tool result larger than one output frame is emitted as an ordered sequence
// of `agent_tool_output_chunk` events ahead of the completed tool call
// (services/elitea-main/internal/transport/runtimegrpc/nodeevent/
// tool_output_chunk.go states the whole contract). Reassembly happens HERE —
// on the row the trace is read back from — rather than in a buffer in front of
// the projector, because every node event is durably appended and acked one at
// a time: a buffer is state a crash loses in the middle of a value the sender
// has already been told was accepted, while a row is what a replay converges
// onto.
//
// PROGRESS IS PART OF THE ROW. `attrs.tool_output_chunks` records how many
// chunks have been applied, how many are expected, and the digest of the whole
// output. That is what makes the append IDEMPOTENT: a chunk is applied only
// when its index is exactly the next one, so re-projecting an event that is
// already in the row is a no-op rather than a second copy of its text — and
// node-event projection is explicitly replayable (see
// output.NodeEventService.IngestNodeEvent).
const (
	currentAgentChunkProgressKey = "tool_output_chunks"
	currentAgentChunkDigestKey   = "tool_output_sha256"
	currentAgentChunkReceivedKey = "received"
	currentAgentChunkTotalKey    = "total"
	currentAgentChunkCompleteKey = "complete"
	// currentAgentChunkSanitizedKey records that a NUL was stripped out of at
	// least one chunk — see `sanitizedCurrentAgentChunkText`.
	currentAgentChunkSanitizedKey = "sanitized"
)

// sanitizedCurrentAgentChunkText removes the one byte a Postgres TEXT column
// cannot hold, and says whether it had to.
//
// EVERY OTHER PATH ALREADY DOES THIS. An inline tool output arrives inside
// `incoming.entry` and goes through `sanitizeCurrentAgentJSON` before anything
// touches the row. A CHUNK does not: `DecodeToolOutputChunk` checks only that
// the text is valid UTF-8, and `\x00` is valid UTF-8. A python tool that
// returns a large result containing a NUL — a binary sniff, a grep over a
// mixed file — therefore reached the UPDATE as-is, Postgres answered `invalid
// byte sequence for encoding "UTF8": 0x00`, the node event was rejected
// NON-RETRYABLY, and every replay of that event was rejected the same way. The
// turn was unrecoverable over one byte nobody could see.
//
// The DIGEST is the cost, and it is recorded rather than hidden. The producer
// hashed the text it sent, NUL included, so the assembled text can no longer
// hash to what the entry declares. Completeness therefore falls back to the
// chunk arithmetic (all `total` chunks applied in order) whenever this flag is
// set, and the flag is kept in the progress object so a reader can tell a
// genuine byte-for-byte reassembly from this one.
func sanitizedCurrentAgentChunkText(text string) (string, bool) {
	if !strings.Contains(text, "\x00") {
		return text, false
	}
	return strings.ReplaceAll(text, "\x00", ""), true
}

// currentAgentChunksSanitized reports whether this row has already had a NUL
// stripped out of an earlier chunk.
func currentAgentChunksSanitized(progress map[string]any) bool {
	if progress == nil {
		return false
	}
	sanitized, _ := progress[currentAgentChunkSanitizedKey].(bool)
	return sanitized
}

// applyCurrentAgentOutputChunk appends one chunk to the tool call it belongs
// to.
//
// An UNKNOWN call id is not an error: the chunk names a tool call this message
// group has no row for, which a replay of a partially projected turn can
// produce, and failing the projection would fail the whole turn over a trace
// detail. It is dropped, and the completion check below is what notices that
// the assembled text is short — the digest is carried precisely so absence is
// detectable rather than invisible.
func applyCurrentAgentOutputChunk(
	toolCalls []currentAgentToolCall,
	positions map[string]int,
	chunk nodeevent.ToolOutputChunk,
) error {
	index, ok := positions[chunk.ToolCallID]
	if !ok {
		return nil
	}
	entry := toolCalls[index].entry
	if entry == nil {
		return nil
	}
	progress := currentAgentMap(entry, currentAgentChunkProgressKey)
	received := 0
	if progress != nil {
		count, ok := currentAgentChunkCount(progress[currentAgentChunkReceivedKey])
		if !ok {
			return errors.New("current agent tool output chunk progress is malformed")
		}
		received = int(count)
		if digest := currentAgentString(progress[currentAgentChunkDigestKey]); digest != "" &&
			digest != chunk.Digest {
			// The row is accumulating a DIFFERENT value under the same call
			// id — two outputs for one tool call. Refusing is the only honest
			// answer: appending would interleave two results into one.
			return errors.New("current agent tool output chunk belongs to another result")
		}
	}
	if chunk.Index != received {
		// Already applied (replay) or out of order. Either way the row is left
		// exactly as it is: the index IS the position, so nothing is lost by
		// ignoring a chunk that is not the next one — a later replay in order
		// converges, and a genuinely missing one is caught at completion.
		return nil
	}
	text := currentAgentString(entry["tool_output"])
	chunkText, stripped := sanitizedCurrentAgentChunkText(chunk.Text)
	sanitized := stripped || currentAgentChunksSanitized(progress)
	assembled := text + chunkText
	entry["tool_output"] = assembled
	entry[currentAgentChunkProgressKey] = map[string]any{
		currentAgentChunkReceivedKey:  int64(chunk.Index + 1),
		currentAgentChunkTotalKey:     int64(chunk.Total),
		currentAgentChunkDigestKey:    chunk.Digest,
		currentAgentChunkSanitizedKey: sanitized,
		currentAgentChunkCompleteKey: chunk.Index+1 == chunk.Total &&
			(sanitized || nodeevent.ToolOutputDigest(assembled) == chunk.Digest),
	}
	return nil
}

// carryCurrentAgentChunkedOutput moves the accumulated text from the row onto
// the completed entry that is about to replace it.
//
// The completed entry names the chunk count and digest and carries no text (it
// could not — that is why the output was chunked), so without this the
// replacement would silently empty the output. `complete` is recomputed here
// rather than trusted from either side: it is true only when the row actually
// holds every chunk AND the assembled text hashes to what the producer said it
// would, so a lost chunk leaves a row that says so.
func carryCurrentAgentChunkedOutput(existing, incoming map[string]any) {
	if existing == nil || incoming == nil {
		return
	}
	declared := currentAgentMap(incoming, currentAgentChunkProgressKey)
	progress := currentAgentMap(existing, currentAgentChunkProgressKey)
	if declared == nil && progress == nil {
		return
	}
	accumulated := currentAgentString(existing["tool_output"])
	if accumulated == "" {
		return
	}
	// Stripped here too, not only on the append. The accumulated text is the
	// row's own and is already clean, but the completed entry may carry inline
	// text of its own and this value is written straight into `tool_output`.
	accumulated, strippedHere := sanitizedCurrentAgentChunkText(accumulated)
	if currentAgentString(incoming["tool_output"]) == "" {
		incoming["tool_output"] = accumulated
	}
	total := int64(0)
	digest := ""
	for _, source := range []map[string]any{declared, progress} {
		if source == nil {
			continue
		}
		if total == 0 {
			if value, ok := currentAgentPositiveInteger(source[currentAgentChunkTotalKey]); ok {
				total = value
			}
		}
		if digest == "" {
			digest = currentAgentString(source[currentAgentChunkDigestKey])
		}
	}
	received := int64(0)
	if progress != nil {
		if value, ok := currentAgentChunkCount(progress[currentAgentChunkReceivedKey]); ok {
			received = value
		}
	}
	sanitized := strippedHere || currentAgentChunksSanitized(progress) ||
		currentAgentChunksSanitized(declared)
	incoming[currentAgentChunkProgressKey] = map[string]any{
		currentAgentChunkReceivedKey:  received,
		currentAgentChunkTotalKey:     total,
		currentAgentChunkDigestKey:    digest,
		currentAgentChunkSanitizedKey: sanitized,
		currentAgentChunkCompleteKey: total > 0 && received == total && digest != "" &&
			(sanitized ||
				nodeevent.ToolOutputDigest(currentAgentString(incoming["tool_output"])) == digest),
	}
}

// currentAgentChunkProgressAttrs is the row-facing projection of the progress
// object: bounded, typed, and small enough to sit beside the display metadata
// under the attrs ceiling.
// currentAgentChunkCount reads a chunk COUNT, which — unlike every other
// number in this file — is legitimately zero: a row that has recorded a
// declared total but received nothing yet says exactly that, and
// currentAgentPositiveInteger would report it as malformed.
func currentAgentChunkCount(value any) (int64, bool) {
	switch typed := value.(type) {
	case nil:
		return 0, true
	case json.Number:
		integer, err := typed.Int64()
		return integer, err == nil && integer >= 0
	case int:
		return int64(typed), typed >= 0
	case int64:
		return typed, typed >= 0
	default:
		return 0, false
	}
}

func currentAgentChunkProgressAttrs(entry map[string]any) map[string]any {
	progress := currentAgentMap(entry, currentAgentChunkProgressKey)
	if progress == nil {
		return nil
	}
	digest := boundedCurrentAgentString(currentAgentString(progress[currentAgentChunkDigestKey]))
	received, _ := currentAgentChunkCount(progress[currentAgentChunkReceivedKey])
	total, _ := currentAgentChunkCount(progress[currentAgentChunkTotalKey])
	if digest == "" && received == 0 && total == 0 {
		return nil
	}
	complete, _ := progress[currentAgentChunkCompleteKey].(bool)
	return map[string]any{
		currentAgentChunkReceivedKey: received,
		currentAgentChunkTotalKey:    total,
		currentAgentChunkDigestKey:   digest,
		currentAgentChunkCompleteKey: complete,
		// Carried onto the row so "complete, but the digest was not the test"
		// is readable afterwards rather than inferable — see
		// `sanitizedCurrentAgentChunkText`.
		currentAgentChunkSanitizedKey: currentAgentChunksSanitized(progress),
	}
}
