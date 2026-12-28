package repos

import (
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"

	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPostgresCurrentAgentTextSurvivesAWorkerFailure(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentActivitySchemas(t, pool)

	const (
		conversationID   = "10000000-0000-4000-8000-000000000021"
		responseID       = "20000000-0000-4000-8000-000000000021"
		clientGeneration = "30000000-0000-4000-8000-000000000021"
	)
	admitted := admitPostgresAgentExecution(
		t,
		pool,
		conversationID,
		responseID,
		clientGeneration,
	)
	seedCurrentAgentResponseGroup(
		t,
		pool,
		conversationID,
		responseID,
		clientGeneration,
		admitted.ExecutionID,
	)

	store, err := newPostgresSharedStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	projector := postgresCurrentAgentTextProjector{}
	for _, content := range []string{"durable ", "child result", "partial answer"} {
		frame := currentAgentTextFrame(
			admitted.ExecutionID,
			conversationID,
			responseID,
			clientGeneration,
			content,
		)
		if content == "child result" {
			var event map[string]any
			if err := json.Unmarshal(frame.BrowserData, &event); err != nil {
				t.Fatal(err)
			}
			event["response_metadata"] = map[string]any{
				"parent_agent_name": "Name Resolver",
				"parent_agent_path": []any{map[string]any{"name": "Name Resolver", "call_id": "name-call"}},
			}
			frame.BrowserData, err = json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := store.WithinTx(
			t.Context(),
			pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite},
			func(tx sqlExecutor) error {
				return projector.projectAgentTextDelta(t.Context(), tx, objectids.ProjectIDFromTestNumber(1), frame)
			},
		); err != nil {
			t.Fatal(err)
		}
	}

	// Recovery replays the complete accepted prefix. The new root start must
	// replace this execution's provisional text before the replay arrives.
	start := currentAgentTextFrame(admitted.ExecutionID, conversationID, responseID, clientGeneration, "")
	start.BrowserData = []byte(fmt.Sprintf(`{"type":"agent_start","stream_id":%q,"message_id":%q,
"execution_generation":%q,"sio_event":"chat_predict","content":null,
"response_metadata":{"should_continue":false}}`, conversationID, responseID, clientGeneration))
	replay := currentAgentTextFrame(admitted.ExecutionID, conversationID, responseID, clientGeneration, "durable partial answer")
	for _, frame := range []outputapp.NodeEventFrame{start, replay} {
		if err := store.WithinTx(t.Context(), pgx.TxOptions{}, func(tx sqlExecutor) error {
			return projector.projectAgentTextDelta(t.Context(), tx, objectids.ProjectIDFromTestNumber(1), frame)
		}); err != nil {
			t.Fatal(err)
		}
	}

	err = store.WithinTx(
		t.Context(),
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite},
		func(tx sqlExecutor) error {
			return persistCurrentAgentRuntimeTerminal(
				t.Context(),
				tx,
				objectids.ProjectIDFromTestNumber(1),
				executiondomain.AgentApplicationCapability,
				outputRecord{ExecutionID: admitted.ExecutionID, Generation: 1},
				"OUTPUT_CONTINUATION_EXHAUSTED",
				"Automatic continuation could not finish.",
			)
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	var content, metadata string
	var isStreaming bool
	if err := pool.QueryRow(t.Context(), tq(`
SELECT text_item.content, message_group.meta::text, message_group.is_streaming
FROM p_00000000000000000000000000000001.chat_message_group AS message_group
JOIN p_00000000000000000000000000000001.chat_message_items AS item
  ON item.message_group_id = message_group.id
JOIN p_00000000000000000000000000000001.chat_messages_text AS text_item ON text_item.id = item.id
WHERE message_group.id::text = $1
  AND item.meta ->> 'runtime_stream_execution_id' = $2`),
		responseID,
		admitted.ExecutionID,
	).Scan(&content, &metadata, &isStreaming); err != nil {
		t.Fatal(err)
	}
	if content != "durable partial answer" || isStreaming ||
		!containsAll(metadata, `"is_error": true`, `"error_code": "OUTPUT_CONTINUATION_EXHAUSTED"`, "Automatic continuation could not finish.") {
		t.Fatalf("content=%q streaming=%t metadata=%s", content, isStreaming, metadata)
	}

	projects, err := newPostgresProjectStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	responseGroupID := currentResponseGroupID(t, pool, responseID)
	err = projects.WithinProjectTx(
		t.Context(),
		objectids.ProjectIDFromTestNumber(1),
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite},
		func(tx sqlExecutor) error {
			writer := tx.(currentAgentTerminalWriter)
			return writer.DeleteCurrentAgentProvisionalText(
				t.Context(),
				sqlcgen.DeleteCurrentAgentProvisionalTextParams{
					MessageGroupID: objectids.PG(responseGroupID),
					ExecutionID:    admitted.ExecutionID,
					Generation:     1,
				},
			)
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := pool.QueryRow(t.Context(), tq(`
SELECT count(*)
FROM p_00000000000000000000000000000001.chat_message_items AS item
JOIN p_00000000000000000000000000000001.chat_message_group AS message_group
  ON message_group.id = item.message_group_id
WHERE message_group.id::text = $1
  AND item.meta ->> 'runtime_stream_execution_id' = $2`),
		responseID,
		admitted.ExecutionID,
	).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("provisional text rows = %d", remaining)
	}
}

func currentAgentTextFrame(
	executionID,
	conversationID,
	responseID,
	clientGeneration,
	content string,
) outputapp.NodeEventFrame {
	return outputapp.NodeEventFrame{
		Fence: runtimedomain.Fence{ExecutionID: executionID, Generation: 1},
		BrowserData: []byte(fmt.Sprintf(`{
  "type":"agent_llm_chunk",
  "stream_id":%q,
  "message_id":%q,
  "execution_generation":%q,
  "sio_event":"chat_predict",
  "content":%q
}`, conversationID, responseID, clientGeneration, content)),
	}
}

func currentResponseGroupID(t *testing.T, pool *pgxpool.Pool, responseID string) objectids.MessageID {
	t.Helper()
	var id objectids.MessageID
	if err := pool.QueryRow(t.Context(), tq(`
SELECT id FROM p_00000000000000000000000000000001.chat_message_group WHERE id::text = $1`), responseID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPostgresPipelineTerminalClearsPausedProvisionalTextButKeepsCommittedHistory(t *testing.T) {
	for _, pipeline := range []bool{false, true} {
		t.Run(fmt.Sprint(pipeline), func(t *testing.T) {
			pool := newMigratedPostgresIntegrationPool(t)
			seedCurrentActivitySchemas(t, pool)
			const conversationID = "10000000-0000-4000-8000-000000000031"
			const responseID = "20000000-0000-4000-8000-000000000031"
			const generationID = "30000000-0000-4000-8000-000000000031"
			admitted := admitPostgresAgentExecution(t, pool, conversationID, responseID, generationID)
			seedCurrentAgentResponseGroup(t, pool, conversationID, responseID, generationID, admitted.ExecutionID)
			groupID := currentResponseGroupID(t, pool, responseID)
			_, err := pool.Exec(t.Context(), tq(`
INSERT INTO p_00000000000000000000000000000001.chat_message_items (id, item_type, order_index, meta, message_group_id, created_at)
VALUES
(gen_random_uuid(), 'text_message', 0, jsonb_build_object('runtime_stream_provisional', true, 'runtime_stream_execution_id', 'paused-execution', 'runtime_stream_generation', '1'), $1, now() AT TIME ZONE 'UTC'),
(gen_random_uuid(), 'text_message', 1, jsonb_build_object('runtime_stream_provisional', true, 'runtime_stream_execution_id', $2::text, 'runtime_stream_generation', '1'), $1, now() AT TIME ZONE 'UTC'),
(gen_random_uuid(), 'text_message', 2, '{}'::jsonb, $1, now() AT TIME ZONE 'UTC')`), groupID, admitted.ExecutionID)
			if err != nil {
				t.Fatal(err)
			}
			projects, err := newPostgresProjectStore(pool)
			if err != nil {
				t.Fatal(err)
			}
			err = projects.WithinProjectTx(t.Context(), objectids.ProjectIDFromTestNumber(1),
				pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite},
				func(tx sqlExecutor) error {
					return tx.(currentAgentTerminalWriter).DeleteCurrentAgentProvisionalText(t.Context(), sqlcgen.DeleteCurrentAgentProvisionalTextParams{
						MessageGroupID: objectids.PG(groupID), ExecutionID: admitted.ExecutionID, Generation: 1,
						ReplacePipelineProvisional: pipeline,
					})
				})
			if err != nil {
				t.Fatal(err)
			}
			var total, committed int
			err = pool.QueryRow(t.Context(), tq(`SELECT count(*), count(*) FILTER (WHERE meta = '{}'::jsonb) FROM p_00000000000000000000000000000001.chat_message_items WHERE message_group_id=$1`), groupID).Scan(&total, &committed)
			if err != nil {
				t.Fatal(err)
			}
			expected := 2
			if pipeline {
				expected = 1
			}
			if total != expected || committed != 1 {
				t.Fatalf("rows=%d committed=%d", total, committed)
			}
		})
	}
}
