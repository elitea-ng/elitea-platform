package agentexecution

// The grant of an inbound webhook at the start (ADR-0069 decision 14, issue
// 4587). It is the SAME grant the worker applies for a person's grant: one chain
// row, one UnattendedGrantV1 on the input, the same approval events. What
// differs is who may give it and what it may name, and every difference is a
// FLOOR checked here, at the one place every run is admitted:
//
//   - only the webhook origin, an agent target and the version the grant was
//     made for (a webhook that now runs another version has no grant);
//   - the platform switch approvals.webhook_grants, read again here, and not the
//     switch of the grants a person gives;
//   - only writes and sends, never at the critical tier, never in a category
//     the platform withholds or a tier that needs a hitl node, and never a tool
//     that asks only after an untrusted read (the worker would ignore the
//     grant for it);
//   - each named tool must resolve in THIS run's own frozen toolkit set;
//   - the chain has no continuation: a webhook run ends at its own end.
//
// A refusal here is a typed error. The caller (pipelinetriggers) has checked the
// same rules before it calls, so a refusal means the world changed between the
// two; it starts the run again with no grant, and the run asks.

import (
	"context"
	"fmt"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/webhookgrant"
)

// admitWebhookGrant admits the grant of an inbound webhook, or refuses it.
func (service *CurrentApplicationStartService) admitWebhookGrant(
	ctx context.Context, target unattendedTarget,
) (*runtimev1.UnattendedGrantV1, *UnattendedAdmission, error) {
	grant := target.webhookGrant
	if target.request != nil || target.continuation != nil || !grant.ValidShape() {
		return nil, nil, ErrInvalidCurrentAgentStart
	}
	if target.triggerOrigin != executiondomain.TriggerOriginWebhook {
		return nil, nil, unattended.Refused("webhook_grant", "", unattended.RefusedOrigin)
	}
	if !target.applicationID.Valid() {
		return nil, nil, unattended.Refused("webhook_grant", "", unattended.RefusedWebhookNotAnAgent)
	}
	if grant.VersionID != target.applicationVersionID {
		return nil, nil, unattended.Refused("webhook_grant", "", unattended.RefusedWebhookVersion)
	}
	policy := service.unattended
	if !policy.complete() || policy.Controls == nil || policy.WebhookGrants == nil || policy.Guardrails == nil {
		return nil, nil, unattended.Refused("webhook_grant", "", unattended.RefusedDisabled)
	}
	platform, err := policy.WebhookGrants.Get(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("read the webhook grant settings: %w", err)
	}
	if !platform.Allowed {
		return nil, nil, unattended.Refused("webhook_grant", "", unattended.RefusedWebhookSwitchOff)
	}
	// The chain settings and the withheld categories are read without the
	// switch approvals.unattended_grants: that switch is for a person's grant.
	settings, err := policy.Settings.Get(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("read the unattended grant settings: %w", err)
	}
	raw, err := policy.Tiers.AgentRiskTier(ctx, target.projectID, target.applicationID)
	if err != nil {
		return nil, nil, fmt.Errorf("read the agent's risk tier: %w", err)
	}
	tier := agentlifecycle.TierLow
	if parsed := agentlifecycle.Tier(raw); parsed.Valid() {
		tier = parsed
	}
	approval, err := policy.Approval.Get(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("read the approval policy: %w", err)
	}
	controls, err := policy.Controls.Get(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("read the content controls: %w", err)
	}
	// The marks of the administrators are read now. A failure to read them is a
	// refusal: the start never guesses that no tool is marked.
	marks, err := policy.Guardrails.Get(ctx)
	if err != nil {
		return nil, nil, unattended.Refused("webhook_grant", "", unattended.RefusedWebhookGuardrail)
	}
	rules := webhookgrant.Rules{
		Policy: approval.Policy, Withheld: settings.Withholds, UntrustedReadThenAct: controls.UntrustedReadThenAct,
	}
	toolkits, err := frozenGrantToolkits(target)
	if err != nil {
		return nil, nil, err
	}
	// The worker matches a granted tool by the name of its toolkit, in the
	// tools of this run AND of any agent it calls. A nested agent, or two
	// toolkits with one name, could take the grant for a tool nobody named, so
	// such a run has no grant.
	seenNames := map[string]bool{}
	for _, toolkit := range toolkits {
		if toolkit.Type == "application" || seenNames[toolkit.ToolkitName] {
			return nil, nil, unattended.Refused("webhook_grant", "", unattended.RefusedWebhookNested)
		}
		seenNames[toolkit.ToolkitName] = true
	}
	for i, tool := range grant.Tools {
		name := tool.ToolkitName + "/" + tool.ToolName
		toolkit, ok := resolvedGrantToolkit(toolkits, tool)
		if !ok || toolkit.idText() != grant.ToolkitIDs[i] {
			return nil, nil, unattended.Refused("sensitive_tools", name, unattended.RefusedToolNotResolved)
		}
		_, sensitive := marks.SensitiveMatch(tool.ToolName, toolkit.Type, toolkit.ToolkitName)
		switch rules.JudgeTool(tier, grantToolCategory(toolkit, tool.ToolName), sensitive) {
		case webhookgrant.Holds:
		case webhookgrant.GuardrailSensitive:
			return nil, nil, unattended.Refused("sensitive_tools", name, unattended.RefusedWebhookGuardrail)
		case webhookgrant.CategoryNotAllowed:
			return nil, nil, unattended.Refused("sensitive_tools", name, unattended.RefusedWebhookCategory)
		case webhookgrant.TierNotAllowed:
			return nil, nil, unattended.Refused("sensitive_tools", name, unattended.RefusedWebhookTier)
		case webhookgrant.CategoryWithheld:
			return nil, nil, unattended.Refused("sensitive_tools", name, unattended.RefusedCategoryWithheld)
		case webhookgrant.TierRequiresHITL:
			return nil, nil, unattended.Refused("sensitive_tools", name, unattended.RefusedTierRequiresHITL)
		default:
			return nil, nil, unattended.Refused("sensitive_tools", name, unattended.RefusedConditional)
		}
	}
	caps, err := policy.RunCaps.Get(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("read the run caps: %w", err)
	}
	// No continuation: a webhook run that stops at a limit stops. The spend
	// the grant has left for the day caps the chain too.
	noContinuations := int64(0)
	chain := unattended.ChainRequest{MaxContinuations: &noContinuations}
	if grant.MaxSpendUSD > 0 {
		spend := grant.MaxSpendUSD
		chain.SpendCapUSD = &spend
	}
	limits, err := unattended.ResolveLimits(settings, chain, caps.For(tier).MaxSpend)
	if err != nil {
		return nil, nil, err
	}
	request := unattended.Request{
		GrantID:        CloudGrantID(target.conversationUUID, target.grantKey),
		SensitiveTools: append([]unattended.Tool(nil), grant.Tools...),
	}
	stored := unattended.GrantOf(request, target.start)
	stored.WebhookID, stored.WebhookGrantID = grant.WebhookID, grant.GrantID
	admission := &UnattendedAdmission{Start: &unattended.ChainStart{
		ProjectID: target.projectID, OwnerUserID: target.actorUserID,
		ConversationUUID: target.conversationUUID, Origin: unattended.OriginCloud,
		TriggerOrigin: string(target.triggerOrigin.Stored()), Grant: stored, Limits: limits,
		ResponseMessageID: target.responseMessageID,
		BriefState:        unattended.BriefNone,
	}}
	return grantProto(stored, target.actorUserID, "", 0, limits, 0), admission, nil
}
