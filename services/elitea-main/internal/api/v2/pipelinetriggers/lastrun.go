package pipelinetriggers

// The outcome of the run the last fire started (issue 3552).
//
// `last_result` records the FIRE: `dispatched` says a run started and nothing
// more, and nothing writes the row again when that run ends. A schedule whose
// run stopped at an approval step therefore read "The last run started." for
// good, the same line a run that succeeded shows.
//
// The outcome is resolved when the settings tab reads the schedule or the
// trigger, from the run's own answer row in the chat projection: the row whose
// `task_id` is `last_execution_id`. It is the record the run ends on for every
// ending, including a failure, which is why the overlap check reads it as well
// (previousRunActive). The read is scoped to the conversations this package
// creates for the schedule or the trigger, so it stays on the conversation
// index rather than scanning every answer of the project. Nothing is written,
// so no new write path can disagree with the row.
//
// A stopped answer is settled with `is_error: false`, as a finished one is
// (agent_cancel.sql). What tells them apart is the run's execution job, asked
// to cancel. That table is shared and optional for this package (a database
// with the tenant corpus only has none), so it is read only when present.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The `last_run_status` values.
const (
	lastRunRunning   = "running"
	lastRunSucceeded = "succeeded"
	lastRunFailed    = "failed"
	lastRunStopped   = "stopped"
	// lastRunAwaitingApproval: the run is parked at a step that needs a
	// person (a review node, a sensitive tool, an MCP sign-in): it is not
	// running, and it has not ended. A `notify_and_wait` run waits here.
	lastRunAwaitingApproval = "awaiting_approval"
)

// lastRunView is the resolved outcome, as both views carry it.
type lastRunView struct {
	LastRunStatus           string `json:"last_run_status,omitempty"`
	LastRunErrorCode        string `json:"last_run_error_code,omitempty"`
	LastRunConversationUUID string `json:"last_run_conversation_uuid,omitempty"`
}

// lastRunOwner names the conversations of one schedule or one trigger.
type lastRunOwner struct {
	metaKey string
	id      objectids.ObjectID
}

func scheduleRunOwner(scheduleID objectids.ObjectID) lastRunOwner {
	return lastRunOwner{metaKey: "schedule_id", id: scheduleID}
}

func triggerRunOwner(triggerID objectids.ObjectID) lastRunOwner {
	return lastRunOwner{metaKey: "trigger_id", id: triggerID}
}

// lastRunAnswer is the answer row the outcome is read from.
type lastRunAnswer struct {
	streaming bool
	// parked: the answer holds a pause a person owes an answer to: the keys
	// of the tenant chat_group_meta_paused set (0161), plus the static tool
	// pause.
	parked           bool
	isError          *bool
	errorCode        string
	conversationUUID string
	cancelled        bool
}

// lastRunStatusOf maps an answer row to `last_run_status`. A row with no
// `is_error` that is not streaming and not parked has not settled yet:
// running. A pause wins over streaming: a parallel pause keeps the stream
// open while one card waits.
func lastRunStatusOf(answer lastRunAnswer) string {
	switch {
	case answer.parked && answer.errorCode == "" && (answer.isError == nil || !*answer.isError) && !answer.cancelled:
		return lastRunAwaitingApproval
	case answer.streaming:
		return lastRunRunning
	case answer.errorCode != "", answer.isError != nil && *answer.isError:
		return lastRunFailed
	case answer.cancelled:
		return lastRunStopped
	case answer.isError == nil:
		return lastRunRunning
	default:
		return lastRunSucceeded
	}
}

// lastRunAnswerQuery reads the run's answer row, and follows a resumed review
// to the row the run went on in. Approving a paused `hitl` node settles the
// paused row (it keeps the run's `task_id` and gains
// `pipeline_hitl_resolution.continuation_message_id`) and moves the live work
// to a continuation row in the same conversation. The first row alone would
// read "running" for good, whatever the continuation did; the chain's LAST
// row is the run's current answer. The chain is bounded, as a run can pause
// and resume more than once.
const lastRunAnswerQuery = `
WITH RECURSIVE chain AS (
    (SELECT response.id, response.conversation_id, response.uuid, response.meta,
            response.is_streaming, response.task_id, conversation.id AS conversation_uuid, 0 AS depth
       FROM %[1]s.chat_conversations AS conversation
       JOIN %[1]s.chat_message_group AS response
         ON response.conversation_id = conversation.id
      WHERE conversation.source = $1
        AND conversation.meta ->> $2::text = $3
        AND response.task_id = $4
      ORDER BY response.id
      LIMIT 1)
    UNION ALL
    SELECT next.id, next.conversation_id, next.uuid, next.meta,
           next.is_streaming, next.task_id, chain.conversation_uuid, chain.depth + 1
      FROM chain
      JOIN %[1]s.chat_message_group AS next
        ON next.conversation_id = chain.conversation_id
       AND next.uuid::text = chain.meta -> 'pipeline_hitl_resolution' ->> 'continuation_message_id'
     WHERE chain.depth < 64
)
SELECT response.is_streaming,
       COALESCE(response.meta ? 'hitl_interrupt' OR response.meta ? 'hitl_interrupts'
        OR response.meta ? 'authorization_requests' OR response.meta ? 'fanout_parked_v1'
        OR response.meta ? 'pipeline_static_v1' OR response.meta ? 'pipeline_static_tools_v1'
        OR response.meta ? 'node_recovery_required_v1'
        OR response.meta -> 'output_limit_reached' = 'true'::jsonb, FALSE),
       CASE jsonb_typeof(response.meta -> 'is_error')
            WHEN 'boolean' THEN (response.meta ->> 'is_error')::boolean END,
       COALESCE(response.meta ->> 'error_code', ''),
       response.conversation_uuid::text,
       %[2]s
  FROM chain AS response
 ORDER BY response.depth DESC
 LIMIT 1`

// lastRunCancelledColumn asks the execution job of the chain's last row (a
// resumed review may run under a new execution id) whether a person asked it
// to cancel.
const lastRunCancelledColumn = `EXISTS (
           SELECT 1 FROM elitea_runtime.execution_jobs AS job
            WHERE job.execution_id = response.task_id
              AND job.desired_state = 'CANCELLED')`

// lastRunOwnFire: the run is the one the LATEST fire started. A schedule
// keeps `last_execution_id` across later skipped or failed fires, and a
// trigger across refused calls; the outcome of an older run would then sit
// under a line that says the last fire started nothing.
func lastRunOwnFire(lastResult *string) bool {
	return lastResult == nil || *lastResult == resultDispatched
}

// lastRunOf resolves the outcome of `executionID`. No execution, or no answer
// row for it (a run whose answer was removed), resolves to no outcome: the
// card then shows the fire result as before.
func (h *Handler) lastRunOf(ctx context.Context, schema string, owner lastRunOwner, executionID *string) (lastRunView, error) {
	if h == nil || h.pool == nil || executionID == nil || *executionID == "" {
		return lastRunView{}, nil
	}
	cancelled := "FALSE"
	if h.executionJobsPresent(ctx) {
		cancelled = lastRunCancelledColumn
	}
	var answer lastRunAnswer
	err := h.pool.QueryRow(ctx, fmt.Sprintf(lastRunAnswerQuery, schema, cancelled),
		TriggerConversationSource, owner.metaKey, owner.id.String(), *executionID,
	).Scan(&answer.streaming, &answer.parked, &answer.isError, &answer.errorCode, &answer.conversationUUID, &answer.cancelled)
	if errors.Is(err, pgx.ErrNoRows) {
		return lastRunView{}, nil
	}
	if err != nil {
		return lastRunView{}, fmt.Errorf("pipelinetriggers: read the last run: %w", err)
	}
	view := lastRunView{LastRunStatus: lastRunStatusOf(answer), LastRunConversationUUID: answer.conversationUUID}
	if view.LastRunStatus == lastRunFailed {
		view.LastRunErrorCode = answer.errorCode
	}
	return view, nil
}

// executionJobsPresent reports whether the shared execution jobs table
// exists. A table does not come and go while the process runs, so a found
// table is remembered; an absent one is asked again (a migration may add it).
func (h *Handler) executionJobsPresent(ctx context.Context) bool {
	if h.executionJobsSeen.Load() {
		return true
	}
	var present bool
	if err := h.pool.QueryRow(ctx,
		`SELECT to_regclass('elitea_runtime.execution_jobs') IS NOT NULL`).Scan(&present); err != nil {
		h.log().Warn("pipelinetriggers: probe the execution jobs", "err", err)
		return false
	}
	if present {
		h.executionJobsSeen.Store(true)
	}
	return present
}

// viewLastRun is lastRunOf for a read: a failure leaves the outcome out (the
// card shows the fire result, as before this field) rather than failing the
// whole settings read.
func (h *Handler) viewLastRun(ctx context.Context, schema string, owner lastRunOwner, executionID *string) lastRunView {
	view, err := h.lastRunOf(ctx, schema, owner, executionID)
	if err != nil {
		h.log().Warn("pipelinetriggers: read the last run", "err", err)
	}
	return view
}
