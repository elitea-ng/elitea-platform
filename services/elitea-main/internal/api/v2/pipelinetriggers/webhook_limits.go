package pipelinetriggers

// The limits of the runs an inbound webhook starts (ADR-0069 decision 11,
// issue 4557).
//
//   - runs in flight, per webhook (default 4);
//   - runs started in ten minutes, per webhook (default 30), answered 429 with
//     Retry-After;
//   - runs in flight, per project, over all its webhooks (default 10);
//   - runs that wait for an approval, per webhook (default 10), which is
//     checked where a run pauses (internal/infra/db/repos), not here.
//
// The platform sets each default and a ceiling (the approvals section). A
// project administrator may change the first, the second and the last for one
// webhook, up to the ceiling. Pipeline webhooks have the limits too: only an
// agent trigger had them before.
//
// THE CHECK IS NOT A LOCK. It counts the transcripts of the runs, as the limit
// of an agent trigger does, so no counter has to be kept in step with the
// runtime. Deliveries that arrive in the same instant can each pass it. What
// holds is "about the limit plus the senders' own concurrency", not
// "unbounded". The gateway budget, the run caps and the breaker still apply to
// every run that is admitted.
//
// A run that waits for an approval does not count as running: its response
// holds the open pause, and it is counted by the waiting limit instead.

import (
	"context"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// The limit that refused a call. The text goes to the audit row and to the
// sender, who has shown the right secret.
const (
	runLimitWindow    = "webhook runs started in 10 minutes"
	runLimitInFlight  = "webhook runs in flight"
	runLimitInProject = "webhook runs in flight in the project"
)

// runLimitError is ErrRunLimited with the limit that was reached.
type runLimitError struct{ limit string }

func (e runLimitError) Error() string {
	return "pipelinetriggers: the limit of " + e.limit + " is reached"
}

// Is makes the error match ErrRunLimited.
func (e runLimitError) Is(target error) bool { return target == ErrRunLimited }

// runLimitOf reads the limit out of an error, and reports whether the error
// is one of a webhook.
func runLimitOf(err error) (runLimitError, bool) {
	var limit runLimitError
	ok := errors.As(err, &limit)
	return limit, ok
}

// runLimitSenderText is the sentence a refused sender reads.
func runLimitSenderText(err error) string {
	limit, ok := runLimitOf(err)
	switch {
	case ok && limit.limit == runLimitInProject:
		return "the webhooks of this project have too many runs going; retry later"
	case ok:
		return "this webhook has started too many runs recently, or too many are still running; retry later"
	default:
		return "this trigger has started too many agent runs recently, or too many are still running; retry later"
	}
}

// runLimitAuditText is the reason in the audit row.
func runLimitAuditText(err error) string {
	if limit, ok := runLimitOf(err); ok {
		return "the limit of " + limit.limit + " is reached"
	}
	return "the agent run limit for this trigger is reached"
}

// webhookRunCounts is what the transcript says about one webhook and its
// project.
type webhookRunCounts struct {
	// Recent are the runs of this webhook started inside the window.
	Recent int
	// InFlight are the runs of this webhook that still run.
	InFlight int
	// ProjectInFlight are the runs of every webhook of the project that still run.
	ProjectInFlight int
}

// webhookRunCountsSQL names the source as a literal for the partial index
// chat_conversations_pipeline_trigger_idx (tenant 0286); see previousRunActiveSQL.
const webhookRunCountsSQL = `
WITH runs AS (
    SELECT conversation.meta ->> 'trigger_id' AS webhook_id,
           conversation.created_at,
           EXISTS (
               SELECT 1 FROM %[1]s.chat_message_group AS response
                WHERE response.conversation_id = conversation.id
                  AND response.is_streaming
                  AND NOT (response.meta ? 'hitl_interrupt' OR response.meta ? 'hitl_interrupts')
           ) AS running
      FROM %[1]s.chat_conversations AS conversation
     WHERE conversation.source = 'pipeline_trigger'
       AND conversation.created_at > (now() AT TIME ZONE 'UTC') - GREATEST($2::interval, $3::interval)
       AND conversation.meta ->> 'trigger_id' IN (SELECT id::text FROM %[1]s.inbound_webhooks)
)
SELECT count(*) FILTER (WHERE webhook_id = $1
                          AND created_at > (now() AT TIME ZONE 'UTC') - $2::interval),
       count(*) FILTER (WHERE webhook_id = $1 AND running),
       count(*) FILTER (WHERE running)
  FROM runs`

// webhookRunCountsOf reads the counts. chat_conversations.created_at is a
// `timestamp` without a time zone that holds the UTC wall clock, so the window
// is cut from now() AT TIME ZONE 'UTC', as it is for an agent trigger.
func (h *Handler) webhookRunCountsOf(ctx context.Context, schema, webhookID string) (webhookRunCounts, error) {
	var counts webhookRunCounts
	err := h.pool.QueryRow(ctx, fmt.Sprintf(webhookRunCountsSQL, schema),
		webhookID, agentTriggerWindow, agentTriggerInFlightHorizon,
	).Scan(&counts.Recent, &counts.InFlight, &counts.ProjectInFlight)
	if err != nil {
		return webhookRunCounts{}, fmt.Errorf("pipelinetriggers: read the webhook run counts: %w", err)
	}
	return counts, nil
}

// webhookAdmissible applies the limits of one webhook to a call that is about
// to start a run. It answers a runLimitError (which is ErrRunLimited) for the
// limit that was reached, and another error when the limits or the transcript
// cannot be read: the call is then refused and the sender retries.
func (h *Handler) webhookAdmissible(ctx context.Context, schema string, request runRequest) error {
	platform, err := platformconfig.LoadWebhookLimits(ctx, h.pool)
	if err != nil {
		return fmt.Errorf("pipelinetriggers: read the webhook limits: %w", err)
	}
	limits := platform.Effective(request.WebhookOverrides)
	counts, err := h.webhookRunCountsOf(ctx, schema, request.WebhookID)
	if err != nil {
		return err
	}
	switch {
	case counts.Recent >= limits.PerWindow:
		return runLimitError{limit: runLimitWindow}
	case counts.InFlight >= limits.InFlight:
		return runLimitError{limit: runLimitInFlight}
	case counts.ProjectInFlight >= limits.InFlightPerProject:
		return runLimitError{limit: runLimitInProject}
	}
	return nil
}
