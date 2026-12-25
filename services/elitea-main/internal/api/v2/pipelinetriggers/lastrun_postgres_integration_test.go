package pipelinetriggers_test

// Issue 3552: the settings read of a schedule and of a trigger carries the
// outcome of the run its last fire started, resolved from the run's answer
// row. Before it the schedule said "dispatched" whether the run went on to
// stop at an approval step or to finish.

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// seedRunAnswer writes the answer row the run `executionID` leaves in the
// conversation `conversationUUID`: streaming, or settled with `meta`.
func seedRunAnswer(t *testing.T, h *harness, conversationUUID, executionID string, streaming bool, meta string) {
	t.Helper()
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(`
INSERT INTO %[1]s.chat_message_group (uuid, conversation_id, author_participant_id, is_streaming, meta, task_id, created_at)
SELECT gen_random_uuid(), conversation.id, mapping.participant_id, $2, $3::jsonb, $4, now() AT TIME ZONE 'UTC'
  FROM %[1]s.chat_conversations AS conversation
  JOIN %[1]s.chat_participant_mapping AS mapping ON mapping.conversation_id = conversation.id
 WHERE conversation.id = $1::uuid
 LIMIT 1`, homeSchema), conversationUUID, streaming, meta, executionID); err != nil {
		t.Fatalf("seed the run's answer: %v", err)
	}
}

func (h *harness) setAnswer(t *testing.T, executionID string, streaming bool, meta string) {
	t.Helper()
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
		`UPDATE %s.chat_message_group SET is_streaming = $2, meta = $3::jsonb WHERE task_id = $1`, homeSchema),
		executionID, streaming, meta); err != nil {
		t.Fatalf("settle the run's answer: %v", err)
	}
}

// installExecutionJobs puts the one shared table the stop is told apart with
// into the shape the read uses: two columns. The converted database has the
// full table, whose other columns need a whole admitted run; this private copy
// of the database can lose it.
func (h *harness) installExecutionJobs(t *testing.T, executionID, desiredState string) {
	t.Helper()
	ctx := context.Background()
	if _, err := h.pool.Exec(ctx, `
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns
                WHERE table_schema = 'elitea_runtime' AND table_name = 'execution_jobs' AND column_name = 'generation') THEN
        DROP TABLE elitea_runtime.execution_jobs CASCADE;
    END IF;
END
$$;
CREATE TABLE IF NOT EXISTS elitea_runtime.execution_jobs (execution_id text PRIMARY KEY, desired_state text NOT NULL)`); err != nil {
		t.Fatalf("create execution jobs: %v", err)
	}
	if _, err := h.pool.Exec(ctx, `
INSERT INTO elitea_runtime.execution_jobs (execution_id, desired_state) VALUES ($1, $2)
ON CONFLICT (execution_id) DO UPDATE SET desired_state = EXCLUDED.desired_state`, executionID, desiredState); err != nil {
		t.Fatalf("seed the execution job: %v", err)
	}
}

func lastRunFields(view map[string]any) [3]any {
	return [3]any{view["last_run_status"], view["last_run_error_code"], view["last_run_conversation_uuid"]}
}

func TestScheduleReadCarriesTheOutcomeOfItsLastRun(t *testing.T) {
	h := newHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly cleanup", ownerUserID)
	h.saveSchedule(t, versionID, "*/5 * * * *", true)

	// Before any fire: no run, no outcome.
	if fields := lastRunFields(h.readSchedule(t, versionID)); fields != [3]any{nil, nil, nil} {
		t.Fatalf("a schedule that never fired reports a run: %v", fields)
	}

	now := time.Now().UTC().Truncate(time.Minute).Add(5 * time.Second)
	if _, err := h.handler.RunDueSchedules(context.Background(), now); err != nil {
		t.Fatalf("tick: %v", err)
	}
	request, _ := h.start.last()
	conversation := request.ConversationUUID

	// Dispatched, and the answer row is not written yet: the fire result alone.
	if fields := lastRunFields(h.readSchedule(t, versionID)); fields != [3]any{nil, nil, nil} {
		t.Fatalf("an outcome was reported before the run wrote its answer: %v", fields)
	}

	seedRunAnswer(t, h, conversation, "execution-1", true, `{}`)
	cases := []struct {
		name      string
		streaming bool
		meta      string
		cancelled bool
		want      [3]any
	}{
		{"running", true, `{}`, false, [3]any{"running", nil, conversation}},
		{"waiting at a static pipeline pause", false,
			`{"pipeline_static_v1": {"node": "Gate"}}`, false,
			[3]any{"awaiting_approval", nil, conversation}},
		{"waiting at an approval step (notify_and_wait)", false,
			`{"hitl_interrupts": [{"guardrail_type": "sensitive_tool", "interrupt_id": "int-1"}]}`, false,
			[3]any{"awaiting_approval", nil, conversation}},
		{"the stop at an approval step", false,
			`{"is_error": true, "error": "The run stopped", "error_code": "approval_required_unattended"}`, false,
			[3]any{"failed", "approval_required_unattended", conversation}},
		{"waiting for node recovery", false,
			`{"node_recovery_required_v1": {"node": "Fetch"}}`, false,
			[3]any{"awaiting_approval", nil, conversation}},
		{"waiting at an output limit", false,
			`{"output_limit_reached": true}`, false,
			[3]any{"awaiting_approval", nil, conversation}},
		{"finished", false, `{"is_error": false}`, false, [3]any{"succeeded", nil, conversation}},
		{"stopped by a person", false, `{"is_error": false}`, true, [3]any{"stopped", nil, conversation}},
	}
	for _, tc := range cases {
		h.setAnswer(t, "execution-1", tc.streaming, tc.meta)
		if tc.cancelled {
			h.installExecutionJobs(t, "execution-1", "CANCELLED")
		}
		view := h.readSchedule(t, versionID)
		if got := lastRunFields(view); got != tc.want {
			t.Fatalf("%s: last run = %v, want %v", tc.name, got, tc.want)
		}
		if view["last_result"] != "dispatched" {
			t.Fatalf("%s: last_result = %v — the fire result is unchanged", tc.name, view["last_result"])
		}
	}
}

func TestTriggerReadCarriesTheOutcomeOfItsLastRun(t *testing.T) {
	h := newHarness(t)
	versionID, tokenID, secret := h.mintTrigger(t, homeProject, homeSchema, "On push", ownerUserID)
	fired := h.do(t, http.MethodPost, inboundTarget(homeProject, tokenID), `{"input":"go"}`,
		map[string]string{"Authorization": "Bearer " + secret})
	if fired.Code != http.StatusAccepted {
		t.Fatalf("inbound call: status = %d, body = %s", fired.Code, fired.Body.String())
	}
	request, _ := h.start.last()
	seedRunAnswer(t, h, request.ConversationUUID, "execution-1", false,
		`{"is_error": true, "error": "The run stopped", "error_code": "approval_required_unattended"}`)

	view := decode(t, h.do(t, http.MethodGet,
		fmt.Sprintf("/api/v2/pipeline_triggers/prompt_lib/%s/%s", homeProject, versionID), "", nil))
	want := [3]any{"failed", "approval_required_unattended", request.ConversationUUID}
	if got := lastRunFields(view); got != want {
		t.Fatalf("trigger last run = %v, want %v", got, want)
	}
}

// TestAnotherScheduleRunIsNotThisOutcome: the read is scoped to this
// schedule's conversations, so an answer with the same task id elsewhere in
// the project is not read as this schedule's run.
func TestAnotherScheduleRunIsNotThisOutcome(t *testing.T) {
	h := newHarness(t)
	first := seedPipeline(t, h.pool, homeSchema, "First", ownerUserID)
	second := seedPipeline(t, h.pool, homeSchema, "Second", ownerUserID)
	h.saveSchedule(t, first, "*/5 * * * *", true)
	now := time.Now().UTC().Truncate(time.Minute).Add(5 * time.Second)
	if _, err := h.handler.RunDueSchedules(context.Background(), now); err != nil {
		t.Fatalf("tick: %v", err)
	}
	request, _ := h.start.last()
	seedRunAnswer(t, h, request.ConversationUUID, "execution-1", false, `{"is_error": false}`)

	h.saveSchedule(t, second, "0 0 1 1 *", true)
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
		`UPDATE %s.pipeline_schedules SET last_execution_id = 'execution-1' WHERE version_id = $1`, homeSchema), second); err != nil {
		t.Fatalf("point the second schedule at the first run: %v", err)
	}
	if fields := lastRunFields(h.readSchedule(t, second)); fields != [3]any{nil, nil, nil} {
		t.Fatalf("the second schedule read the first schedule's run: %v", fields)
	}
}

// TestALaterFireThatStartedNothingHidesTheOlderRun: `last_execution_id`
// survives a later skipped or failed fire, and the outcome of that older run
// must not sit under "The last run could not start."
func TestALaterFireThatStartedNothingHidesTheOlderRun(t *testing.T) {
	h := newHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly cleanup", ownerUserID)
	h.saveSchedule(t, versionID, "*/5 * * * *", true)
	now := time.Now().UTC().Truncate(time.Minute).Add(5 * time.Second)
	if _, err := h.handler.RunDueSchedules(context.Background(), now); err != nil {
		t.Fatalf("tick: %v", err)
	}
	request, _ := h.start.last()
	seedRunAnswer(t, h, request.ConversationUUID, "execution-1", false, `{"is_error": false}`)
	if got := h.readSchedule(t, versionID)["last_run_status"]; got != "succeeded" {
		t.Fatalf("last_run_status = %v, want succeeded", got)
	}
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
		`UPDATE %s.pipeline_schedules SET last_result = 'failed', last_result_detail = 'the run could not be started' WHERE version_id = $1`,
		homeSchema), versionID); err != nil {
		t.Fatalf("record a later failed fire: %v", err)
	}
	view := h.readSchedule(t, versionID)
	if fields := lastRunFields(view); fields != [3]any{nil, nil, nil} {
		t.Fatalf("an older run's outcome is shown under a fire that started nothing: %v", fields)
	}
	if view["last_execution_id"] != "execution-1" {
		t.Fatalf("last_execution_id = %v — the stored link is unchanged", view["last_execution_id"])
	}
}

// TestAResumedReviewReadsTheContinuation: approving a paused `hitl` node
// settles the paused row (no `is_error`, the pause keys gone, a
// `pipeline_hitl_resolution` naming the continuation) and goes on in a
// continuation row. The outcome is the continuation's, not "running" for good.
func TestAResumedReviewReadsTheContinuation(t *testing.T) {
	h := newHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly review", ownerUserID)
	h.saveSchedule(t, versionID, "*/5 * * * *", true)
	now := time.Now().UTC().Truncate(time.Minute).Add(5 * time.Second)
	if _, err := h.handler.RunDueSchedules(context.Background(), now); err != nil {
		t.Fatalf("tick: %v", err)
	}
	request, _ := h.start.last()
	conversation := request.ConversationUUID
	const continuation = "5b0c8e2a-3d4f-4a6b-9c1d-2e3f4a5b6c7d"
	seedRunAnswer(t, h, conversation, "execution-1", false,
		`{"pipeline_hitl_resolution": {"action": "approve", "continuation_message_id": "`+continuation+`"}}`)
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(`
INSERT INTO %[1]s.chat_message_group (uuid, conversation_id, author_participant_id, is_streaming, meta, task_id, created_at)
SELECT $1::uuid, response.conversation_id, response.author_participant_id, TRUE, '{}'::jsonb, 'execution-1', now() AT TIME ZONE 'UTC'
  FROM %[1]s.chat_message_group AS response
 WHERE response.task_id = 'execution-1'
 LIMIT 1`, homeSchema), continuation); err != nil {
		t.Fatalf("seed the continuation: %v", err)
	}
	setContinuation := func(streaming bool, meta string) {
		t.Helper()
		if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(
			`UPDATE %s.chat_message_group SET is_streaming = $2, meta = $3::jsonb WHERE uuid = $1::uuid`, homeSchema),
			continuation, streaming, meta); err != nil {
			t.Fatalf("settle the continuation: %v", err)
		}
	}
	for _, tc := range []struct {
		name      string
		streaming bool
		meta      string
		want      [3]any
	}{
		{"the continuation runs", true, `{}`, [3]any{"running", nil, conversation}},
		{"the continuation finished", false, `{"is_error": false}`, [3]any{"succeeded", nil, conversation}},
		{"the continuation failed", false, `{"is_error": true, "error_code": "cap_reached"}`,
			[3]any{"failed", "cap_reached", conversation}},
	} {
		setContinuation(tc.streaming, tc.meta)
		if got := lastRunFields(h.readSchedule(t, versionID)); got != tc.want {
			t.Fatalf("%s: last run = %v, want %v", tc.name, got, tc.want)
		}
	}
}
