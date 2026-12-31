package repos

// The cloud half of a grant approval (ADR-0045 decision 2, #1436). The
// worker approves a granted sensitive call in-line and reports it in one
// agent_unattended_approval node event. Main checks the event against the
// stored grant and writes the ledger decision row in the transaction that
// accepts the frame.

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
)

const (
	unattendedApprovalEventType   = "agent_unattended_approval"
	unattendedApprovalMetadataKey = "unattended_approval_v1"
)

// sqlRowQueryer adapts a sqlExecutor to the chain helpers' rowQueryer.
type sqlRowQueryer struct{ executor sqlExecutor }

func (q sqlRowQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.executor.QueryRow(ctx, sql, args...)
}

type unattendedApprovalMetadata struct {
	GrantID        string `json:"grant_id"`
	InterruptID    string `json:"interrupt_id"`
	ToolkitName    string `json:"toolkit_name"`
	ToolkitType    string `json:"toolkit_type"`
	ToolName       string `json:"tool_name"`
	ArgumentDigest string `json:"argument_digest"`
	// Target is what the call acted on (a repository, a project), for a tool
	// that has a target. Optional: the worker sends it when it knows it.
	Target string `json:"target,omitempty"`
}

// projectUnattendedApproval writes the ledger row of one grant approval. A
// frame of another type is not its business. A grant approval that the
// stored grant does not cover is invalid output: the frame is refused.
func projectUnattendedApproval(ctx context.Context, tx sqlExecutor, projectID objectids.ProjectID, frame outputapp.NodeEventFrame) error {
	// Another frame type is not this projector's business; the frame's shared
	// decode says so without a second one. A frame that decode cannot read goes
	// through the projector's own, narrower, decode below as before.
	if envelope, err := frame.Envelope(); err == nil && envelope.Type != unattendedApprovalEventType {
		return nil
	}
	var event struct {
		Type             string                     `json:"type"`
		StreamID         string                     `json:"stream_id"`
		MessageID        string                     `json:"message_id"`
		ResponseMetadata map[string]json.RawMessage `json:"response_metadata"`
	}
	if json.Unmarshal(frame.BrowserData, &event) != nil {
		return outputapp.ErrInvalidNodeEventOutput
	}
	if event.Type != unattendedApprovalEventType {
		return nil
	}
	raw, ok := event.ResponseMetadata[unattendedApprovalMetadataKey]
	if !ok {
		return outputapp.ErrInvalidNodeEventOutput
	}
	var approval unattendedApprovalMetadata
	if json.Unmarshal(raw, &approval) != nil || approval.InterruptID == "" ||
		(approval.ArgumentDigest != "" && !argumentDigestShape.MatchString(approval.ArgumentDigest)) {
		return outputapp.ErrInvalidNodeEventOutput
	}
	chain, found, err := readRunChainLink(ctx, sqlRowQueryer{executor: tx}, frame.Fence.ExecutionID)
	if err != nil {
		return err
	}
	// The run must carry this grant, and the grant must name the pair.
	if !found || chain.ProjectID != projectID || chain.GrantID != approval.GrantID ||
		!chain.Grant.HasTool(approval.ToolkitName, approval.ToolName) {
		return outputapp.ErrInvalidNodeEventOutput
	}
	entry := approvalEntry{
		ProjectID: projectID, ExecutionID: frame.Fence.ExecutionID, ResponseMessageID: event.MessageID,
		ConversationUUID: chain.ConversationUUID, InterruptID: approval.InterruptID, Path: approvalPathRoot,
		Phase: approvalPhaseDecision, Outcome: ApprovalOutcomeApproved, Action: "approve",
		ActorUserID: chain.OwnerUserID, TriggerOrigin: chain.TriggerOrigin,
		Reason: unattended.ReasonUnattendedGrant, GrantID: chain.GrantID,
		Call: approvalCall{
			GuardrailType: "sensitive_tool", ToolName: approval.ToolName, ToolkitName: approval.ToolkitName,
			ToolkitType: approval.ToolkitType, ArgumentDigest: approval.ArgumentDigest,
		},
	}
	if entry.ResponseMessageID == "" {
		entry.ResponseMessageID = chain.ResponseMessageID
	}
	// The grant of an inbound webhook: the row is the one of the webhook
	// grant, names the webhook and the target of the call, and each use is
	// counted in the same transaction.
	webhookGrantID := chain.Grant.WebhookGrantID
	if webhookGrantID != "" {
		entry.Reason, entry.GrantID = unattended.ReasonWebhookGrant, webhookGrantID
		entry.WebhookID, entry.CallTarget = chain.Grant.WebhookID, approval.Target
	}
	inserted, err := recordApproval(ctx, tx, entry)
	if err != nil {
		return fmt.Errorf("record the grant approval: %w", err)
	}
	if webhookGrantID == "" || !inserted {
		return nil
	}
	reached, err := recordWebhookGrantUse(ctx, tx, projectID, webhookGrantID, time.Now())
	if err != nil {
		return fmt.Errorf("count the use of a webhook grant: %w", err)
	}
	if reached {
		// The limit of the day is reached: the runs that carry the grant stop,
		// and the next delivery asks (WebhookGrantStore.AdmitRun).
		if _, err := tx.Exec(ctx, stopWebhookGrantRunsSQL, []string{webhookGrantID}); err != nil {
			return fmt.Errorf("stop the runs of a webhook grant at its limit: %w", err)
		}
	}
	return nil
}
