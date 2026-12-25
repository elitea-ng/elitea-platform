package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const (
	maxChatTraceSteps        = 50
	maxChatTracePayloadBytes = 32 << 10
	maxChatTraceFieldBytes   = 4 << 10
)

type chatTraceStepQuery struct {
	ConversationID objectids.ConversationID
	MessageGroupID *objectids.MessageID
	Kind           string
	Limit          int
	Offset         int
	IncludeDetails bool
}

type chatTraceStepReader interface {
	ReadTraceSteps(ctx context.Context, projectID objectids.ProjectID, query chatTraceStepQuery) ([]map[string]any, error)
}

type postgresChatTraceStepReader struct {
	pool *pgxpool.Pool
}

func newPostgresChatTraceStepReader(pool *pgxpool.Pool) chatTraceStepReader {
	if pool == nil {
		return nil
	}
	return &postgresChatTraceStepReader{pool: pool}
}

func (r *postgresChatTraceStepReader) ReadTraceSteps(ctx context.Context, projectID objectids.ProjectID, query chatTraceStepQuery) ([]map[string]any, error) {
	if r == nil || r.pool == nil || !projectID.Valid() {
		return nil, errors.New("trace reader unavailable")
	}
	schema, ok := projectSchema(projectID.String())
	if !ok {
		return nil, errors.New("invalid project id")
	}
	limit := query.Limit
	if limit <= 0 || limit > maxChatTraceSteps {
		limit = maxChatTraceSteps
	}
	offset := query.Offset
	if offset < 0 {
		offset = 0
	}

	args := []any{query.ConversationID}
	where := "mg.conversation_id = $1 AND (trace.kind <> 'thinking_step' OR trace.has_visible_content)"
	if query.MessageGroupID != nil {
		args = append(args, *query.MessageGroupID)
		where += fmt.Sprintf(" AND trace.message_group_id = $%d", len(args))
	}
	if query.Kind != "" {
		args = append(args, query.Kind)
		where += fmt.Sprintf(" AND trace.kind = $%d", len(args))
	}
	args = append(args, limit, offset)
	limitIdx := len(args) - 1
	offsetIdx := len(args)

	selectCols := `trace.id, trace.message_group_id, trace.kind, trace.tool_name,
		trace.parent_agent_name, trace.parent_agent_call_id,
		trace.started_at, trace.finished_at, trace.is_error,
		trace.step_type, trace.model_name, trace.finish_reason, trace.attrs`
	if query.IncludeDetails {
		selectCols += `, trace.tool_inputs, trace.tool_output, trace.text, trace.thinking`
	}

	stmt := fmt.Sprintf(`
SELECT %s
FROM %s.chat_message_trace_step AS trace
JOIN %s.chat_message_group AS mg ON mg.id = trace.message_group_id
WHERE %s
ORDER BY trace.started_at ASC NULLS LAST, trace.seq ASC
LIMIT $%d OFFSET $%d`, selectCols, schema, schema, where, limitIdx, offsetIdx)

	pgRows, err := r.pool.Query(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer pgRows.Close()

	rows := make([]map[string]any, 0)
	for pgRows.Next() {
		var (
			id                objectids.ObjectID
			messageGroupID    objectids.MessageID
			kind              string
			toolName          *string
			parentAgentName   *string
			parentAgentCallID *string
			startedAt         *time.Time
			finishedAt        *time.Time
			isError           bool
			stepType          *string
			modelName         *string
			finishReason      *string
			attrsRaw          []byte
			toolInputsRaw     []byte
			toolOutput        *string
			text              *string
			thinking          *string
		)
		dest := []any{
			&id, &messageGroupID, &kind, &toolName,
			&parentAgentName, &parentAgentCallID,
			&startedAt, &finishedAt, &isError,
			&stepType, &modelName, &finishReason, &attrsRaw,
		}
		if query.IncludeDetails {
			dest = append(dest, &toolInputsRaw, &toolOutput, &text, &thinking)
		}
		if err := pgRows.Scan(dest...); err != nil {
			return nil, err
		}
		step := map[string]any{
			"id":               id,
			"message_group_id": messageGroupID,
			"kind":             kind,
			"is_error":         isError,
		}
		if toolName != nil {
			step["tool_name"] = *toolName
		}
		if parentAgentName != nil {
			step["parent_agent_name"] = *parentAgentName
		}
		if parentAgentCallID != nil {
			step["parent_agent_call_id"] = *parentAgentCallID
		}
		if startedAt != nil {
			step["started_at"] = startedAt.UTC().Format(time.RFC3339Nano)
		}
		if finishedAt != nil {
			step["finished_at"] = finishedAt.UTC().Format(time.RFC3339Nano)
		}
		if stepType != nil {
			step["step_type"] = *stepType
		}
		if modelName != nil {
			step["model_name"] = *modelName
		}
		if finishReason != nil {
			step["finish_reason"] = *finishReason
		}
		if len(attrsRaw) > 0 {
			var attrs any
			if err := json.Unmarshal(attrsRaw, &attrs); err == nil {
				step["attrs"] = attrs
			}
		}
		if query.IncludeDetails {
			if len(toolInputsRaw) > 0 {
				var inputs any
				if err := json.Unmarshal(toolInputsRaw, &inputs); err == nil {
					step["tool_inputs"] = inputs
				} else {
					step["tool_inputs"] = string(toolInputsRaw)
				}
			}
			if toolOutput != nil {
				step["tool_output"] = *toolOutput
			}
			if text != nil {
				step["text"] = *text
			}
			if thinking != nil {
				step["thinking"] = *thinking
			}
		}
		rows = append(rows, step)
	}
	return rows, pgRows.Err()
}

func (e *handlerInternalChatExecutor) executeTraceSteps(ctx context.Context, projectID objectids.ProjectID, args map[string]any) (internalApplicationExecution, error) {
	if e.traces == nil {
		return internalApplicationExecution{}, errors.New("trace step reader is unavailable")
	}
	conversationID, ok := objectids.Param[objectids.ConversationID](scalarArgument(args["conversation_id"]))
	if !ok {
		return internalNotificationBadRequest("invalid conversation_id")
	}

	// Delegate visibility, membership, private-conversation, and project-boundary
	// enforcement to conversations.Get and normalize any refusal/missing result to
	// a uniform 404 to avoid conversation existence enumeration.
	visibilityQuery := url.Values{}
	visibilityQuery.Set("messages_limit", "0")
	visibilityRes, err := invokeInternalHandler(ctx, http.MethodGet, visibilityQuery, nil, map[string]string{
		"projectID":      projectID.String(),
		"conversationID": conversationID.String(),
	}, e.conversations.Get)
	if err != nil {
		return internalApplicationExecution{}, err
	}
	if visibilityRes.status != http.StatusOK {
		return jsonExecution(http.StatusNotFound, map[string]any{"error": "conversation not found"})
	}

	query := chatTraceStepQuery{
		ConversationID: conversationID,
		Limit:          maxChatTraceSteps,
	}
	// A message id that cannot be read is an error, never "every message".
	if raw, given := args["message_group_id"]; given {
		messageID, ok := objectids.Param[objectids.MessageID](scalarArgument(raw))
		if !ok {
			return internalNotificationBadRequest("invalid message_group_id")
		}
		query.MessageGroupID = &messageID
	}
	if kind, ok := args["kind"].(string); ok && kind != "" {
		if kind != "tool_call" && kind != "thinking_step" {
			return internalNotificationBadRequest("invalid trace step kind")
		}
		query.Kind = kind
	}
	if limit, ok := integerArg(args["limit"]); ok {
		if limit < 1 {
			limit = 1
		}
		if limit > maxChatTraceSteps {
			limit = maxChatTraceSteps
		}
		query.Limit = int(limit)
	}
	if offset, ok := integerArg(args["offset"]); ok && offset >= 0 {
		query.Offset = int(offset)
	}
	if include, ok := args["include_details"].(bool); ok {
		query.IncludeDetails = include
	}

	rawSteps, err := e.traces.ReadTraceSteps(ctx, projectID, query)
	if err != nil {
		return internalApplicationExecution{}, err
	}
	if len(rawSteps) > maxChatTraceSteps {
		rawSteps = rawSteps[:maxChatTraceSteps]
	}

	boundedRows, truncated := boundAndRedactTraceSteps(rawSteps, maxChatTracePayloadBytes)
	payload := map[string]any{
		"conversation_id": conversationID,
		"count":           len(boundedRows),
		"truncated":       truncated,
		"rows":            boundedRows,
	}
	return jsonExecution(http.StatusOK, payload)
}

func boundAndRedactTraceSteps(rawSteps []map[string]any, maxBytes int) ([]map[string]any, bool) {
	if maxBytes <= 0 {
		maxBytes = maxChatTracePayloadBytes
	}
	// Reserve headroom for the envelope {"conversation_id":..., "count":..., "truncated":..., "rows":[...]}.
	const envelopeHeadroom = 256
	budget := maxBytes - envelopeHeadroom
	if budget < 256 {
		budget = 256
	}
	out := make([]map[string]any, 0, len(rawSteps))
	truncated := false
	used := 2 // "[]"
	for i, step := range rawSteps {
		if i >= maxChatTraceSteps {
			truncated = true
			break
		}
		redacted := sanitizeTraceStep(step)
		encoded, err := json.Marshal(redacted)
		if err != nil {
			continue
		}
		sep := 0
		if len(out) > 0 {
			sep = 1
		}
		if used+sep+len(encoded) > budget {
			if len(out) == 0 {
				// Fit at least one compact summary step rather than returning empty when a single detail step is oversized.
				compact := compactTraceStep(redacted)
				if compactBytes, err := json.Marshal(compact); err == nil && len(compactBytes)+2 <= budget {
					out = append(out, compact)
				}
			}
			truncated = true
			break
		}
		used += sep + len(encoded)
		out = append(out, redacted)
	}
	return out, truncated
}

func sanitizeTraceStep(step map[string]any) map[string]any {
	redactedAny := RedactSecretFields(step)
	redacted, ok := redactedAny.(map[string]any)
	if !ok {
		return map[string]any{}
	}
	for _, textKey := range []string{"tool_output", "text", "thinking"} {
		if str, ok := redacted[textKey].(string); ok {
			str = RedactCredentialString(str)
			if len(str) > maxChatTraceFieldBytes {
				str = truncateUTF8Bytes(str, maxChatTraceFieldBytes) + "...[truncated]"
			}
			redacted[textKey] = str
		}
	}
	return redacted
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func compactTraceStep(step map[string]any) map[string]any {
	compact := map[string]any{}
	for _, key := range []string{"id", "message_group_id", "kind", "tool_name", "step_type", "model_name", "finish_reason", "is_error", "started_at", "finished_at"} {
		if val, ok := step[key]; ok {
			compact[key] = val
		}
	}
	compact["details_omitted"] = true
	return compact
}

func integerArg(value any) (int64, bool) {
	switch typed := value.(type) {
	case int:
		return int64(typed), true
	case int32:
		return int64(typed), true
	case int64:
		return typed, true
	case float64:
		if typed != float64(int64(typed)) {
			return 0, false
		}
		return int64(typed), true
	case json.Number:
		v, err := typed.Int64()
		return v, err == nil
	default:
		return 0, false
	}
}
