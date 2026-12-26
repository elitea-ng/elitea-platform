package repos

// The world a granted call is judged against (ADR-0069 decision 14.2a, issue
// 4588).
//
// A grant is checked with the world as it is when the run STARTS, and again
// before every delivery. A run that is already going needs the same judgement
// at each granted call, because four things can change under it without any
// route of the webhook being touched: an administrator marks the tool as
// sensitive, the approval policy changes what the tier asks for, the owner
// loses access to the project, and the agent (or its project, or the toolkit
// type, or the platform) is suspended. The check of a call reads each of them
// NOW, before the transaction (a read of the pool inside a transaction waits
// for a connection that parallel asks hold), and any difference or any failure
// to read is a "no": the worker asks a person at that call.
//
// A "no" here does not end the grant. The next delivery compares the same
// things (pipelinetriggers.grantLapseReason), ends the grant with its reason,
// and tells the owner. Until then each call of the run in flight asks.

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/webhookgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// The reasons the world refuses a granted call.
const (
	// WebhookGrantUseWebhookStopped: the webhook is revoked or suspended.
	WebhookGrantUseWebhookStopped = "webhook_not_running"
	// WebhookGrantUseSuspended: a kill switch covers the platform, the project,
	// the agent or the toolkit type.
	WebhookGrantUseSuspended = "suspended"
	// WebhookGrantUseOwnerAccess: the owner no longer holds the run permission.
	WebhookGrantUseOwnerAccess = "owner_access_lost"
	// WebhookGrantUsePolicy: the tool is marked as sensitive, or the rules of
	// the platform no longer let a grant name it.
	WebhookGrantUsePolicy = "policy_changed"
)

// WebhookGrantWorld judges a granted call against the world as it is now.
type WebhookGrantWorld interface {
	// Judge returns "" when the grant still holds for the call, or the reason
	// it does not. An error is a failure to read and is never a yes.
	Judge(ctx context.Context, call WebhookGrantCall, grant WebhookGrant) (string, error)
}

// WebhookOfGrant is what the judgement reads of the webhook row.
type WebhookOfGrant struct {
	ApplicationID objectids.ApplicationID
	State         string
}

// WebhookGrantWorldReads are the reads of the world. Every one is required.
type WebhookGrantWorldReads struct {
	// Rules is the approval policy, the withheld categories and the rule for an
	// untrusted read, as they are now.
	Rules func(ctx context.Context) (webhookgrant.Rules, error)
	// Marks is the sensitive tools of the administrators' guardrails.
	Marks func(ctx context.Context) (guardrails.Policy, error)
	// Webhook is the row of the webhook of the grant.
	Webhook func(ctx context.Context, projectID objectids.ProjectID, webhookID uuid.UUID) (WebhookOfGrant, error)
	// Tier is the risk tier of the agent.
	Tier func(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) (agentlifecycle.Tier, error)
	// OwnerMayRun reports whether the owner holds the run permission now.
	OwnerMayRun func(ctx context.Context, projectID objectids.ProjectID, owner objectids.UserID) (bool, error)
	// Suspended reports whether a kill switch covers the call.
	Suspended func(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, toolkitType string) (bool, error)
}

type webhookGrantWorld struct{ reads WebhookGrantWorldReads }

// NewWebhookGrantWorld builds the judge over the given reads.
func NewWebhookGrantWorld(reads WebhookGrantWorldReads) (WebhookGrantWorld, error) {
	if reads.Rules == nil || reads.Marks == nil || reads.Webhook == nil || reads.Tier == nil ||
		reads.OwnerMayRun == nil || reads.Suspended == nil {
		return nil, errors.New("repos: every read of the world of a webhook grant is required")
	}
	return webhookGrantWorld{reads: reads}, nil
}

// Judge implements WebhookGrantWorld.
func (w webhookGrantWorld) Judge(ctx context.Context, call WebhookGrantCall, grant WebhookGrant) (string, error) {
	hook, err := w.reads.Webhook(ctx, call.ProjectID, grant.WebhookID)
	if err != nil {
		return "", fmt.Errorf("read the webhook of a grant: %w", err)
	}
	if hook.State == "revoked" || hook.State == "suspended" {
		return WebhookGrantUseWebhookStopped, nil
	}
	suspended, err := w.reads.Suspended(ctx, call.ProjectID, hook.ApplicationID, call.ToolkitType)
	if err != nil {
		return "", fmt.Errorf("read the suspensions: %w", err)
	}
	if suspended {
		return WebhookGrantUseSuspended, nil
	}
	mayRun, err := w.reads.OwnerMayRun(ctx, call.ProjectID, grant.OwnerID)
	if err != nil {
		return "", fmt.Errorf("read the access of the owner of a grant: %w", err)
	}
	if !mayRun {
		return WebhookGrantUseOwnerAccess, nil
	}
	category, named := "", false
	for _, tool := range grant.Tools {
		if tool.ToolkitName == call.ToolkitName && tool.ToolName == call.ToolName {
			category, named = tool.Category, true
			break
		}
	}
	if !named {
		return WebhookGrantUseToolNotGranted, nil
	}
	rules, err := w.reads.Rules(ctx)
	if err != nil {
		return "", fmt.Errorf("read the rules of the platform: %w", err)
	}
	tier, err := w.reads.Tier(ctx, call.ProjectID, hook.ApplicationID)
	if err != nil {
		return "", fmt.Errorf("read the risk tier of the agent: %w", err)
	}
	marks, err := w.reads.Marks(ctx)
	if err != nil {
		return "", fmt.Errorf("read the sensitive tools: %w", err)
	}
	_, sensitive := marks.SensitiveMatch(call.ToolName, call.ToolkitType, call.ToolkitName)
	if rules.JudgeTool(tier, toolcategory.Category(category), sensitive) != webhookgrant.Holds {
		return WebhookGrantUsePolicy, nil
	}
	return "", nil
}

// NewPostgresWebhookGrantWorld judges against the database. `ownerMayRun`
// answers whether a user holds the run permission of a project (the permission
// resolver lives above this package).
func NewPostgresWebhookGrantWorld(
	pool *pgxpool.Pool,
	ownerMayRun func(ctx context.Context, projectID objectids.ProjectID, owner objectids.UserID) (bool, error),
) (WebhookGrantWorld, error) {
	if pool == nil {
		return nil, errors.New("repos: a database is required to judge a webhook grant")
	}
	suspensions, err := NewExecutionSuspensionRepository(pool)
	if err != nil {
		return nil, err
	}
	sources, err := NewWorkerEgressSources(pool)
	if err != nil {
		return nil, err
	}
	return NewWebhookGrantWorld(WebhookGrantWorldReads{
		Rules: func(ctx context.Context) (webhookgrant.Rules, error) {
			settings, err := platformconfig.LoadUnattendedSettings(ctx, pool)
			if err != nil {
				return webhookgrant.Rules{}, err
			}
			approval, err := platformconfig.LoadApprovalPolicySettings(ctx, pool)
			if err != nil {
				return webhookgrant.Rules{}, err
			}
			controls, err := platformconfig.LoadContentControlsSettings(ctx, pool)
			if err != nil {
				return webhookgrant.Rules{}, err
			}
			return webhookgrant.Rules{
				Policy: approval.Policy, Withheld: settings.Withholds, UntrustedReadThenAct: controls.UntrustedReadThenAct,
			}, nil
		},
		Marks: func(ctx context.Context) (guardrails.Policy, error) { return platformconfig.LoadGuardrails(ctx, pool) },
		Webhook: func(ctx context.Context, projectID objectids.ProjectID, webhookID uuid.UUID) (WebhookOfGrant, error) {
			schema, err := currentProjectSchema(projectID)
			if err != nil {
				return WebhookOfGrant{}, err
			}
			var hook WebhookOfGrant
			err = pool.QueryRow(ctx, fmt.Sprintf(
				`SELECT application_id, state FROM %s.inbound_webhooks WHERE id = $1`, schema), webhookID).
				Scan(&hook.ApplicationID, &hook.State)
			return hook, err
		},
		Tier: func(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) (agentlifecycle.Tier, error) {
			raw, err := sources.AgentRiskTier(ctx, projectID, applicationID)
			if err != nil {
				return "", err
			}
			if tier := agentlifecycle.Tier(raw); tier.Valid() {
				return tier, nil
			}
			return agentlifecycle.TierLow, nil
		},
		OwnerMayRun: ownerMayRun,
		Suspended: func(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, toolkitType string) (bool, error) {
			targets := []safety.Target{
				{Scope: safety.ScopePlatform},
				{Scope: safety.ScopeProject, ProjectID: projectID},
				{Scope: safety.ScopeAgent, ProjectID: projectID, ApplicationID: applicationID},
			}
			if toolkitType != "" {
				targets = append(targets, safety.Target{Scope: safety.ScopeToolkitType, ToolkitType: toolkitType})
			}
			for _, target := range targets {
				normal, err := target.Normalize()
				if err != nil {
					return false, err
				}
				_, err = suspensions.activeFor(ctx, pool, normal)
				if errors.Is(err, safety.ErrNotFound) {
					continue
				}
				if err != nil {
					return false, err
				}
				return true, nil
			}
			return false, nil
		},
	})
}
