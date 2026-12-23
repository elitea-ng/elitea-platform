package repos

import (
	"context"
	"encoding/json"
	"fmt"

	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
)

// The typed outcome of an agent run that a new suspension cancelled while
// it ran (ADR-0041 decision 1, ADR-0058 decision 10, story E6.9 issue
// 2681).
//
// The suspension cancels the run with cancel_reason execution_suspended
// (execution_suspensions.go, shared 0384). As for a run cancelled at a run
// cap (cap_reached_presentation.go), the durable outcome stays CANCELLED and
// only the presentation changes: the replay event the browser reads is the
// terminal failure frame EXECUTION_SUSPENDED with the `suspended` blocked
// notice, and the agent's response is marked as an error with the same code
// and text instead of a quiet stop.
//
// The frame and the response name no scope, no suspension and no reason:
// the person learns only that an administrator stopped the run, the same
// rule as the refused start's notice (safety.SuspendedError.BodyWithNotice).

// SuspendedRunCode is the code of the frame and the response.
const SuspendedRunCode = "EXECUTION_SUSPENDED"

// suspendedRunMessage is the caller-safe sentence, the same whatever the
// suspension's scope.
const suspendedRunMessage = "An administrator stopped this run. The task may be incomplete."

// suspendedBrowserData is the replay event of a run a suspension stopped:
// the failure frame with the `suspended` notice, whose `reported` reads the
// security_signals section on the projection's transaction (the read never
// fails the projection).
func suspendedBrowserData(ctx context.Context, tx sqlExecutor) ([]byte, error) {
	settings := securityNoticeSettingsTx(ctx, tx)
	return json.Marshal(outputapp.FailureBrowserData{
		Code:        SuspendedRunCode,
		SafeMessage: suspendedRunMessage,
		ResponseMetadata: &outputapp.FailureResponseMetadata{
			BlockedNotice: &outputapp.BlockedNotice{Kind: outputapp.NoticeKindSuspended, Reported: settings.Reported},
		},
	})
}

// presentSuspendedAgentResponse marks the agent response of a run a
// suspension stopped: streaming ends, and the response is an error with the
// code and text. A run with no response group left updates nothing.
func presentSuspendedAgentResponse(ctx context.Context, tx sqlExecutor, record outputRecord) error {
	if err := presentTypedCancelResponse(ctx, tx, record, suspendedRunMessage, SuspendedRunCode); err != nil {
		return fmt.Errorf("mark the agent response stopped by a suspension: %w", err)
	}
	return nil
}

// presentTypedCancelResponse ends the streaming of the run's response and marks
// it as an error with the code and text of a typed cancel.
func presentTypedCancelResponse(ctx context.Context, tx sqlExecutor, record outputRecord, message, code string) error {
	schema, err := currentProjectSchema(record.ProjectionProjectID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s AS message_group
SET is_streaming = FALSE,
    meta = message_group.meta || jsonb_build_object(
        'is_error', TRUE,
        'error', $3::text,
        'error_code', $4::text
    ),
    updated_at = (clock_timestamp() AT TIME ZONE 'UTC')
FROM elitea_runtime.agent_execution_jobs AS agent,
     %s AS conversation
WHERE agent.execution_id = $1
  AND agent.generation = $2
  AND message_group.uuid::text = agent.client_message_id
  AND conversation.id = message_group.conversation_id
  AND conversation.uuid::text = agent.client_stream_id
  AND message_group.task_id = agent.execution_id
  AND message_group.meta->>'execution_generation' =
      agent.client_execution_generation`,
		schema+".chat_message_group",
		schema+".chat_conversations",
	), record.ExecutionID, int64(record.Generation), message, code)
	return err
}
