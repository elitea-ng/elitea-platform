package repos

// The limit of runs of one webhook that wait for an approval at the same time
// (ADR-0069 decision 11, issue 4557). The platform sets a default and a
// ceiling in the approvals section, and a project administrator may set a
// lower or higher value for one webhook up to the ceiling
// (inbound_webhooks.max_waiting_approval).
//
// It is checked where an unattended run pauses and would wait
// (notify_and_wait): when the webhook already has that many runs waiting,
// this run ends as failed, with a message that says why, and no intent row is
// written. Like the other webhook limits it reads rows and is not a lock.

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// approvalWaitLimitMessage is what the response says when the cap ended it.
const approvalWaitLimitMessage = "The run stopped: a step needs an approval, and this webhook already has the " +
	"most runs that may wait for an approval at the same time. Answer or cancel a waiting run, then start " +
	"this one again. (" + ApprovalRequiredUnattendedCode + ")"

// webhookWaitCapReached reports whether the webhook that started this run
// already has as many runs waiting as it may. A run that did not start from a
// webhook, and a database without the webhook table, are never at the cap.
func webhookWaitCapReached(
	ctx context.Context, tx sqlExecutor, projectID objectids.ProjectID, executionID, conversationUUID string,
) (bool, error) {
	if _, err := uuid.Parse(conversationUUID); err != nil || !projectID.Valid() {
		return false, nil
	}
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return false, err
	}
	var present bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, schema+".inbound_webhooks").
		Scan(&present); err != nil || !present {
		return false, err
	}
	var webhookID string
	var own *int
	err = tx.QueryRow(ctx, fmt.Sprintf(`
SELECT webhook.id::text, webhook.max_waiting_approval
  FROM %[1]s.chat_conversations AS conversation
  JOIN %[1]s.inbound_webhooks AS webhook ON webhook.id::text = conversation.meta ->> 'trigger_id'
 WHERE conversation.id = $1::uuid`, schema), conversationUUID).Scan(&webhookID, &own)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the webhook of a waiting run: %w", err)
	}
	limits, err := loadWebhookLimitsTx(ctx, tx)
	if err != nil {
		return false, err
	}
	allowed := limits.Effective(platformconfig.WebhookOverrides{WaitingApproval: own}).WaitingApproval
	var waiting int
	if err := tx.QueryRow(ctx, fmt.Sprintf(`
SELECT count(DISTINCT intent.execution_id)
  FROM elitea_runtime.unattended_approval_actions AS intent
  JOIN %[1]s.chat_conversations AS conversation ON conversation.id = intent.conversation_uuid
 WHERE intent.project_id = $1
   AND intent.state = 'WAITING'
   AND intent.execution_id <> $2
   AND conversation.meta ->> 'trigger_id' = $3`, schema), projectID, executionID, webhookID).Scan(&waiting); err != nil {
		return false, fmt.Errorf("count the runs of a webhook that wait for an approval: %w", err)
	}
	return waiting >= allowed, nil
}

// loadWebhookLimitsTx reads the webhook limits on the caller's transaction.
func loadWebhookLimitsTx(ctx context.Context, tx sqlExecutor) (platformconfig.WebhookLimits, error) {
	var present bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('centry.platform_config') IS NOT NULL`).Scan(&present); err != nil {
		return platformconfig.DefaultWebhookLimits(), fmt.Errorf("read the webhook limits: %w", err)
	}
	if !present {
		return platformconfig.DefaultWebhookLimits(), nil
	}
	values, err := platformconfig.LoadVia(ctx,
		func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
			return tx.Query(ctx, sql, args...)
		}, platformconfig.SectionApprovals)
	if err != nil {
		return platformconfig.DefaultWebhookLimits(), fmt.Errorf("read the webhook limits: %w", err)
	}
	return platformconfig.WebhookLimitsFromValues(values), nil
}
