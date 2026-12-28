package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	"github.com/jackc/pgx/v5"
)

const currentAgentProvisionalTextMaxBytes = defaultMaxProgressBytes

type currentAgentTextProjector interface {
	projectAgentTextDelta(context.Context, sqlExecutor, objectids.ProjectID, outputapp.NodeEventFrame) error
}

type noopCurrentAgentTextProjector struct{}

func (noopCurrentAgentTextProjector) projectAgentTextDelta(
	context.Context,
	sqlExecutor,
	objectids.ProjectID,
	outputapp.NodeEventFrame,
) error {
	return nil
}

// postgresCurrentAgentTextProjector stores visible model chunks in the current
// response group. A terminal success replaces this provisional text.
type postgresCurrentAgentTextProjector struct{}

type currentAgentTextDelta struct {
	resetProvisional    bool
	streamID            string
	messageID           string
	executionGeneration string
	sioEvent            string
	content             string
	resultChunk         json.RawMessage
}

type currentAgentTextOwner struct {
	ParentAgentName string            `json:"parent_agent_name"`
	ParentAgentPath []json.RawMessage `json:"parent_agent_path"`
}

func (owner currentAgentTextOwner) isChild() bool {
	return strings.TrimSpace(owner.ParentAgentName) != "" || len(owner.ParentAgentPath) > 0
}

func (postgresCurrentAgentTextProjector) projectAgentTextDelta(
	ctx context.Context,
	tx sqlExecutor,
	projectID objectids.ProjectID,
	frame outputapp.NodeEventFrame,
) error {
	delta, recognized, err := decodeCurrentAgentTextDelta(frame.BrowserData)
	if err != nil || !recognized || (delta.content == "" && !delta.resetProvisional) {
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
		return errors.New("current agent text binding is unavailable")
	}
	if delta.streamID != binding.streamID || delta.messageID != binding.messageID ||
		delta.executionGeneration != binding.executionGeneration ||
		delta.sioEvent != binding.sioEvent {
		return errors.New("current agent text delta conflicts with immutable admission")
	}
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return err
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
	if delta.resetProvisional {
		return resetCurrentAgentProvisionalText(ctx, tx, schema, messageGroupID, frame.Fence.ExecutionID, frame.Fence.Generation)
	}
	if len(delta.resultChunk) != 0 {
		return appendCurrentAgentResultChunk(ctx, tx, schema, messageGroupID, frame.Fence.ExecutionID, frame.Fence.Generation, delta.content, delta.resultChunk)
	}
	return appendCurrentAgentProvisionalText(
		ctx,
		tx,
		schema,
		messageGroupID,
		frame.Fence.ExecutionID,
		frame.Fence.Generation,
		delta.content,
	)
}

func decodeCurrentAgentTextDelta(raw json.RawMessage) (currentAgentTextDelta, bool, error) {
	var event struct {
		Type                string          `json:"type"`
		StreamID            string          `json:"stream_id"`
		MessageID           string          `json:"message_id"`
		ExecutionGeneration string          `json:"execution_generation"`
		SIOEvent            string          `json:"sio_event"`
		Content             json.RawMessage `json:"content"`
		ResponseMetadata    struct {
			currentAgentTextOwner
			ShouldContinue *bool                 `json:"should_continue"`
			ResultChunk    json.RawMessage       `json:"result_chunk_v1"`
			Metadata       currentAgentTextOwner `json:"metadata"`
			ToolMeta       struct {
				Metadata currentAgentTextOwner `json:"metadata"`
			} `json:"tool_meta"`
		} `json:"response_metadata"`
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		return currentAgentTextDelta{}, false, errors.New("decode current agent text event")
	}
	reset := event.Type == "agent_start" && event.ResponseMetadata.ShouldContinue != nil && !*event.ResponseMetadata.ShouldContinue
	if !reset && event.Type != "agent_llm_chunk" && event.Type != "agent_result_chunk" {
		return currentAgentTextDelta{}, false, nil
	}
	if event.Type == "agent_result_chunk" && len(event.ResponseMetadata.ResultChunk) == 0 {
		return currentAgentTextDelta{}, false, errors.New("result chunk metadata is required")
	}
	if event.Type != "agent_result_chunk" && len(event.ResponseMetadata.ResultChunk) != 0 {
		return currentAgentTextDelta{}, false, errors.New("result chunk metadata requires a result event")
	}
	owner := event.ResponseMetadata
	if owner.isChild() || owner.Metadata.isChild() || owner.ToolMeta.Metadata.isChild() {
		// The trace projector stores child output. Do not copy it into the parent answer.
		return currentAgentTextDelta{}, false, nil
	}
	if !validCurrentAgentCorrelation(event.StreamID) ||
		!validCurrentAgentCorrelation(event.MessageID) ||
		!validCurrentAgentCorrelation(event.ExecutionGeneration) ||
		(event.SIOEvent != "chat_predict" && event.SIOEvent != "chat_continue_predict") {
		return currentAgentTextDelta{}, false, errors.New("current agent text correlation is invalid")
	}
	if reset {
		return currentAgentTextDelta{
			streamID: event.StreamID, messageID: event.MessageID,
			executionGeneration: event.ExecutionGeneration, sioEvent: event.SIOEvent,
			resetProvisional: true,
		}, true, nil
	}
	if string(event.Content) == "null" {
		if event.Type == "agent_result_chunk" {
			return currentAgentTextDelta{}, false, errors.New("result chunk content is required")
		}
		return currentAgentTextDelta{
			streamID:            event.StreamID,
			messageID:           event.MessageID,
			executionGeneration: event.ExecutionGeneration,
			sioEvent:            event.SIOEvent,
		}, true, nil
	}
	var content string
	if err := json.Unmarshal(event.Content, &content); err != nil ||
		!utf8.ValidString(content) || strings.ContainsRune(content, '\x00') ||
		len(content) > outputapp.MaxNodeEventOutputBytes ||
		(event.Type == "agent_result_chunk" && content == "") {
		return currentAgentTextDelta{}, false, errors.New("current agent text content is invalid")
	}
	return currentAgentTextDelta{
		streamID:            event.StreamID,
		messageID:           event.MessageID,
		executionGeneration: event.ExecutionGeneration,
		sioEvent:            event.SIOEvent,
		content:             content,
		resultChunk:         event.ResponseMetadata.ResultChunk,
	}, true, nil
}

// The worker replays the complete accepted prefix after checkpoint recovery.
// Match the live browser's replacement start inside the fenced event transaction.
func resetCurrentAgentProvisionalText(
	ctx context.Context, tx sqlExecutor, schema string, messageGroupID objectids.MessageID,
	executionID string, generation uint64,
) error {
	_, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s AS text_item
SET content = ''
FROM %s AS item
WHERE text_item.id = item.id
  AND item.message_group_id = $1
  AND item.item_type = 'text_message'
  AND item.meta ->> 'runtime_stream_execution_id' = $2
  AND item.meta ->> 'runtime_stream_generation' = $3
  AND item.meta ->> 'runtime_stream_provisional' = 'true'`,
		schema+".chat_messages_text", schema+".chat_message_items"),
		messageGroupID, executionID, fmt.Sprint(generation))
	if err != nil {
		return fmt.Errorf("reset current agent provisional text: %w", err)
	}
	return nil
}

func appendCurrentAgentProvisionalText(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	messageGroupID objectids.MessageID,
	executionID string,
	generation uint64,
	content string,
) error {
	var itemID objectids.ObjectID
	var currentBytes int64
	err := tx.QueryRow(ctx, fmt.Sprintf(`
SELECT item.id, octet_length(text_item.content)
FROM %s AS item
JOIN %s AS text_item ON text_item.id = item.id
WHERE item.message_group_id = $1
  AND item.item_type = 'text_message'
  AND item.meta ->> 'runtime_stream_execution_id' = $2
  AND item.meta ->> 'runtime_stream_generation' = $3
ORDER BY item.seq
LIMIT 1
FOR UPDATE OF item, text_item`,
		schema+".chat_message_items",
		schema+".chat_messages_text",
	), messageGroupID, executionID, fmt.Sprint(generation)).Scan(&itemID, &currentBytes)
	if err == nil {
		if currentBytes+int64(len(content)) > currentAgentProvisionalTextMaxBytes {
			return outputapp.ErrInvalidNodeEventOutput
		}
		result, updateErr := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s
SET content = content || $2::text
WHERE id = $1`, schema+".chat_messages_text"), itemID, content)
		if updateErr != nil {
			return fmt.Errorf("append current agent provisional text: %w", updateErr)
		}
		if result.RowsAffected() != 1 {
			return errors.New("current agent provisional text is unavailable")
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("load current agent provisional text: %w", err)
	}
	result, err := tx.Exec(ctx, fmt.Sprintf(`
WITH next_order AS MATERIALIZED (
    SELECT COALESCE(max(order_index), -1) + 1 AS order_index
    FROM %s
    WHERE message_group_id = $1
), inserted_item AS (
    INSERT INTO %s (
        id, item_type, order_index, meta, message_group_id, created_at
    )
    SELECT gen_random_uuid(),
           'text_message',
           next_order.order_index,
           jsonb_build_object(
               'runtime_stream_execution_id', $2::text,
               'runtime_stream_generation', $3::text,
               'runtime_stream_provisional', TRUE
           ),
           $1,
           now() AT TIME ZONE 'UTC'
    FROM next_order
    RETURNING id
)
INSERT INTO %s (id, content)
SELECT inserted_item.id, $4::text
FROM inserted_item`,
		schema+".chat_message_items",
		schema+".chat_message_items",
		schema+".chat_messages_text",
	), messageGroupID, executionID, fmt.Sprint(generation), content)
	if err != nil {
		return fmt.Errorf("insert current agent provisional text: %w", err)
	}
	if result.RowsAffected() != 1 {
		return errors.New("current agent provisional text was not inserted")
	}
	return nil
}
