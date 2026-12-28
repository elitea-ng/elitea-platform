package storage

import (
	"context"
	"errors"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The check of a granted call (ADR-0069 decision 14.2a, issue 4588), served on
// the private claim-bound listener like the other runtime routes.
//
// WHAT AUTHORIZES A CALL. The claim. The project and the execution come from
// the claimed run; the request names only the call. The grant, the webhook and
// the owner come from Main's own record of the run's chain, never from the
// request.
//
// WHAT THE ANSWER MEANS. "allowed" says the call may run without asking and
// that its ledger row is written and its place of the day is taken, in one
// step. Anything else (a refusal, an error, a timeout) is "ask": the worker
// pauses the call for a person. The route never stops a run.
const (
	RuntimeWebhookGrantUseSchemaVersion = "elitea.runtime.webhook-grant-use.v1"

	maxRuntimeWebhookGrantUseRequestBytes  = 4 * 1024
	maxRuntimeWebhookGrantUseResponseBytes = 1024

	runtimeContextStageWebhookGrantUse = "webhook_grant_use"
)

// RuntimeWebhookGrantUseRequest is the body of the ask.
type RuntimeWebhookGrantUseRequest struct {
	InterruptID    string `json:"interrupt_id"`
	ToolkitName    string `json:"toolkit_name"`
	ToolkitType    string `json:"toolkit_type"`
	ToolName       string `json:"tool_name"`
	ArgumentDigest string `json:"argument_digest"`
	Target         string `json:"target"`
}

// RuntimeWebhookGrantUseResult is the answer. Its fields are the complete set
// the worker accepts.
type RuntimeWebhookGrantUseResult struct {
	SchemaVersion string `json:"schema_version"`
	Allowed       bool   `json:"allowed"`
	// Reason is empty when the call is allowed.
	Reason string `json:"reason"`
}

// WebhookGrantUseCall is one ask, with the project the claim names.
type WebhookGrantUseCall struct {
	ProjectID   objectids.ProjectID
	ExecutionID string
	RuntimeWebhookGrantUseRequest
}

// WebhookGrantUseSink is the tenant side (repos.WebhookGrantUseSink).
type WebhookGrantUseSink interface {
	// UseWebhookGrant answers the ask in one transaction. A database error is
	// an error, never a yes.
	UseWebhookGrant(ctx context.Context, call WebhookGrantUseCall) (allowed bool, reason string, err error)
}

// RuntimeWebhookGrantService serves the check.
type RuntimeWebhookGrantService struct {
	authorizer AgentRuntimeContextAuthorizer
	sink       WebhookGrantUseSink
}

// NewRuntimeWebhookGrantService builds the service.
func NewRuntimeWebhookGrantService(authorizer AgentRuntimeContextAuthorizer, sink WebhookGrantUseSink) (*RuntimeWebhookGrantService, error) {
	if authorizer == nil || sink == nil {
		return nil, errors.New("runtime webhook grant dependencies are required")
	}
	return &RuntimeWebhookGrantService{authorizer: authorizer, sink: sink}, nil
}

// Use answers one ask of the claimed run.
func (service *RuntimeWebhookGrantService) Use(
	ctx context.Context, claim ContentClaim, request RuntimeWebhookGrantUseRequest,
) (RuntimeWebhookGrantUseResult, error) {
	if service == nil || service.authorizer == nil || service.sink == nil {
		return RuntimeWebhookGrantUseResult{}, runtimeContextUnavailable(runtimeContextStageWebhookGrantUse)
	}
	if strings.TrimSpace(request.InterruptID) == "" || strings.TrimSpace(request.ToolkitName) == "" ||
		strings.TrimSpace(request.ToolName) == "" {
		return RuntimeWebhookGrantUseResult{}, ErrContentRejected
	}
	builders := RuntimeEntityBuilderService{authorizer: service.authorizer}
	authorization, err := builders.authorizeBuilder(ctx, claim)
	if err != nil {
		return RuntimeWebhookGrantUseResult{}, err
	}
	allowed, reason, err := service.sink.UseWebhookGrant(ctx, WebhookGrantUseCall{
		ProjectID: authorization.ResourceProjectID, ExecutionID: claim.ExecutionID,
		RuntimeWebhookGrantUseRequest: request,
	})
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return RuntimeWebhookGrantUseResult{}, contextErr
		}
		if errors.Is(err, ErrContentRejected) || errors.Is(err, ErrContentUnauthorized) {
			return RuntimeWebhookGrantUseResult{}, err
		}
		return RuntimeWebhookGrantUseResult{}, runtimeContextUnavailable(runtimeContextStageWebhookGrantUse)
	}
	if allowed {
		reason = ""
	}
	return RuntimeWebhookGrantUseResult{
		SchemaVersion: RuntimeWebhookGrantUseSchemaVersion, Allowed: allowed, Reason: reason,
	}, nil
}
