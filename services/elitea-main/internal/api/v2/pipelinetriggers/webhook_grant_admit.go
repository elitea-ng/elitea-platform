package pipelinetriggers

// The check of the grant of a webhook at every delivery (ADR-0069 decision 14,
// issue 4587).
//
// This is the server's own check, made at run time and not only in the screen.
// Before a run of an agent webhook starts, the stored grant is read again, and
// everything it was made for is compared with the world as it is NOW: the
// switches, the owner, the version, the tool set (by digest), the way the
// webhook is signed, the secret, and the rules of the platform for the tier and
// the categories. If any of them differs, the grant LAPSES (the row ends, the
// audit log gets a row, the owner gets a notice) and the run starts WITHOUT the
// grant: it asks for approval, as every webhook run did before. A failure to
// read any of these is the same as a difference: no grant.
//
// The start admits the grant a second time (agentexecution.admitWebhookGrant),
// with the rules of webhookgrant.Rules and the frozen toolkits of that very
// run, so a change between this check and the start cannot widen what a run
// does.

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/webhookgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// grantRules reads the rules of the platform as they are now.
func (h *Handler) grantRules(ctx context.Context) (webhookgrant.Rules, error) {
	unattendedSettings, err := platformconfig.LoadUnattendedSettings(ctx, h.pool)
	if err != nil {
		return webhookgrant.Rules{}, err
	}
	approval, err := platformconfig.LoadApprovalPolicySettings(ctx, h.pool)
	if err != nil {
		return webhookgrant.Rules{}, err
	}
	controls, err := platformconfig.LoadContentControlsSettings(ctx, h.pool)
	if err != nil {
		return webhookgrant.Rules{}, err
	}
	return webhookgrant.Rules{
		Policy: approval.Policy, Withheld: unattendedSettings.Withholds, UntrustedReadThenAct: controls.UntrustedReadThenAct,
	}, nil
}

// agentTier reads the risk tier of an agent; a tier that is not known reads as
// the lowest, as the start does.
func (h *Handler) agentTier(
	ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID,
) (agentlifecycle.Tier, error) {
	sources, err := repos.NewWorkerEgressSources(h.pool)
	if err != nil {
		return "", err
	}
	raw, err := sources.AgentRiskTier(ctx, projectID, applicationID)
	if err != nil {
		return "", err
	}
	if tier := agentlifecycle.Tier(raw); tier.Valid() {
		return tier, nil
	}
	return agentlifecycle.TierLow, nil
}

// versionToolDigest is the digest of what a version holds and may reach: its
// toolkits and selected tools, the references of their credentials, their
// target lists, the egress hosts and the data classes of the agent. A change
// to any of them is a change of the digest.
func (h *Handler) versionToolDigest(
	ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID,
	versionID objectids.ApplicationVersionID,
) (string, error) {
	sources, err := repos.NewWorkerEgressSources(h.pool)
	if err != nil {
		return "", err
	}
	callees, err := repos.NewDelegationCallees(h.pool, sources)
	if err != nil {
		return "", err
	}
	callee, err := callees.Snapshot(ctx, projectID, applicationID, versionID)
	if err != nil {
		return "", err
	}
	return callee.Set.Digest(), nil
}

// webhookGrantFor answers the grant a run of this webhook may run under, or
// nil. It lapses the stored grant when something differs. Every error is a nil
// grant: the run asks.
func (h *Handler) webhookGrantFor(
	ctx context.Context, schema string, request runRequest, target runTarget,
) (*unattended.WebhookGrant, func()) {
	if h.grantStore == nil || request.Origin != OriginWebhook || request.WebhookID == "" || target.IsPipeline {
		return nil, nil
	}
	webhookID, err := uuid.Parse(request.WebhookID)
	if err != nil {
		return nil, nil
	}
	stored, err := h.grantStore.Active(ctx, request.ProjectID, webhookID)
	if errors.Is(err, repos.ErrWebhookGrantNotFound) {
		return nil, nil
	}
	if err != nil {
		h.log().Error("pipelinetriggers: the grant of a webhook could not be read; the run asks", "err", err)
		return nil, nil
	}
	lapse := func(reason string) *unattended.WebhookGrant {
		if err := h.VoidWebhookGrants(ctx, request.ProjectID, webhookID, reason); err != nil {
			h.log().Error("pipelinetriggers: the grant of a webhook could not be lapsed", "reason", reason, "err", err)
		}
		return nil
	}
	reason, differs := h.grantLapseReason(ctx, schema, request.ProjectID, webhookID, stored)
	if !differs && reason == "" && target.VersionID != stored.VersionID {
		reason, differs = repos.WebhookGrantLapseVersionMoved, true
	}
	if differs {
		return lapse(reason), nil
	}
	if reason != "" {
		// The check could not be made. The run asks, and the grant stays for
		// the next delivery to judge.
		return nil, nil
	}
	// The limits. One conditional increment in the database counts the run, so
	// deliveries that arrive together cannot both take the last place. At a
	// limit the grant stops for the period, the owner is told once, and the
	// run asks.
	admission, err := h.grantStore.AdmitRun(ctx, request.ProjectID, stored)
	if err != nil {
		h.log().Error("pipelinetriggers: the limits of a webhook grant could not be checked; the run asks", "err", err)
		return nil, nil
	}
	if !admission.Allowed {
		if admission.NotifyOwner {
			h.notifyGrantLimit(ctx, schema, request.ProjectID, stored, admission.Limit)
		}
		return nil, nil
	}
	tools := make([]unattended.Tool, 0, len(stored.Tools))
	toolkitIDs := make([]string, 0, len(stored.Tools))
	for _, tool := range stored.Tools {
		tools = append(tools, unattended.Tool{ToolkitName: tool.ToolkitName, ToolName: tool.ToolName})
		toolkitIDs = append(toolkitIDs, tool.ToolkitID)
	}
	undo := func() {
		if err := h.grantStore.UndoRun(context.WithoutCancel(ctx), request.ProjectID, stored.ID, admission.HourStart); err != nil {
			h.log().Warn("pipelinetriggers: could not give back the place of a run that did not start", "err", err)
		}
	}
	return &unattended.WebhookGrant{
		WebhookID: webhookID.String(), GrantID: stored.ID.String(), VersionID: stored.VersionID, Tools: tools, ToolkitIDs: toolkitIDs,
		MaxSpendUSD: admission.SpendLeftUSD,
	}, undo
}

// errCheckFailed is the reason string of a check that could not be made.
const errCheckFailed = "check_failed"

// grantLapseReason compares the stored grant with the world. It returns
// (reason, true) for a difference that lapses the grant, ("check_failed",
// false) when it could not read something, and ("", false) when the grant
// holds.
func (h *Handler) grantLapseReason(
	ctx context.Context, schema string, projectID objectids.ProjectID, webhookID uuid.UUID, stored repos.WebhookGrant,
) (string, bool) {
	failed := func(err error) (string, bool) {
		h.log().Error("pipelinetriggers: a check of the grant of a webhook failed; the run asks", "err", err)
		return errCheckFailed, false
	}
	now := time.Now()
	if !stored.Active(now) {
		return repos.WebhookGrantLapseExpired, true
	}
	platform, err := h.grantStore.PlatformSettings(ctx)
	if err != nil {
		return failed(err)
	}
	if !platform.Allowed {
		return repos.WebhookGrantLapsePlatformOff, true
	}
	on, err := h.grantStore.ProjectSwitch(ctx, projectID)
	if err != nil {
		return failed(err)
	}
	if !on {
		return repos.WebhookGrantLapseProjectOff, true
	}
	hook, err := h.webhookByID(ctx, schema, webhookID)
	if err != nil {
		return failed(err)
	}
	switch {
	case hook.State == webhookStateRevoked:
		return repos.WebhookGrantLapseRevoked, true
	case hook.State == webhookStateSuspended:
		return repos.WebhookGrantLapseSuspended, true
	case hook.OwnerID != stored.OwnerID:
		return repos.WebhookGrantLapseOwnerChange, true
	case hook.VersionID != stored.VersionID:
		return repos.WebhookGrantLapseVersionMoved, true
	case !webhookgrant.SignedMode(hook.AuthMode):
		return repos.WebhookGrantLapseAuthMode, true
	case hook.RotatedAt == nil || !hook.RotatedAt.Equal(stored.SecretRotatedAt):
		return repos.WebhookGrantLapseSecretChanged, true
	}
	digest, err := h.versionToolDigest(ctx, projectID, hook.ApplicationID, hook.VersionID)
	if err != nil {
		return failed(err)
	}
	if digest != stored.ToolSetDigest {
		return repos.WebhookGrantLapseToolsChanged, true
	}
	// GOVERNED CREDENTIALS (ADR-0069 decision 14, rule 11). A grant lives inside
	// the mandate of the webhook: a mandate that is gone, suspended, revoked or
	// expired ends it. A tool with no list of allowed targets is not allowed
	// under this profile, so a profile switched on later ends a grant that was
	// made without one.
	if h.governed != nil {
		active, _, err := h.mandateStanding(ctx, hook)
		if err != nil {
			return failed(err)
		}
		if !active {
			return repos.WebhookGrantLapseMandateEnded, true
		}
		for _, tool := range stored.Tools {
			if len(tool.Targets) == 0 {
				return repos.WebhookGrantLapsePolicyChanged, true
			}
		}
	}
	// The grant is bound to toolkits by id, not by name: a toolkit renamed, or
	// another one given its name, ends it. A version that now calls another
	// agent, or has two toolkits with one name, cannot hold it.
	toolkits, err := h.versionGrantToolkits(ctx, schema, hook.VersionID)
	if err != nil {
		return failed(err)
	}
	ambiguous, err := h.versionIsAmbiguous(ctx, schema, hook.VersionID)
	if err != nil {
		return failed(err)
	}
	if ambiguous {
		return repos.WebhookGrantLapseToolsChanged, true
	}
	for _, tool := range stored.Tools {
		toolkit, _, found := resolveGrantTool(toolkits, tool.ToolkitName, tool.ToolName)
		if !found || toolkit.ID != tool.ToolkitID {
			return repos.WebhookGrantLapseToolsChanged, true
		}
	}
	rules, err := h.grantRules(ctx)
	if err != nil {
		return failed(err)
	}
	tier, err := h.agentTier(ctx, projectID, hook.ApplicationID)
	if err != nil {
		return failed(err)
	}
	// A tool the administrators marked as sensitive after the grant was made is
	// a guardrail now, and a grant never lifts one. When the marks cannot be
	// read, the run asks.
	guardrails, err := platformconfig.LoadGuardrails(ctx, h.pool)
	if err != nil {
		return failed(err)
	}
	for _, tool := range stored.Tools {
		toolkit, _, _ := resolveGrantTool(toolkits, tool.ToolkitName, tool.ToolName)
		_, sensitive := guardrails.SensitiveMatch(tool.ToolName, toolkit.Type, toolkit.Name)
		if rules.JudgeTool(tier, toolcategory.Category(tool.Category), sensitive) != webhookgrant.Holds {
			return repos.WebhookGrantLapsePolicyChanged, true
		}
	}
	return "", false
}

// grantRefusalLapse maps a refusal of the start to the reason the grant lapses
// for. The start applies the same rules a second time, with the frozen toolkits
// of the run, so a refusal means the world changed since the check above.
func grantRefusalLapse(err error) (string, bool) {
	refusal, ok := unattended.AsRefusal(err)
	if !ok {
		return "", false
	}
	switch refusal.Reason {
	case unattended.RefusedWebhookGrantGone:
		return "", true // it has ended already; nothing to lapse
	case unattended.RefusedWebhookVersion:
		return repos.WebhookGrantLapseVersionMoved, true
	case unattended.RefusedToolNotResolved, unattended.RefusedWebhookNested:
		return repos.WebhookGrantLapseToolsChanged, true
	case unattended.RefusedWebhookSwitchOff:
		return repos.WebhookGrantLapsePlatformOff, true
	}
	return repos.WebhookGrantLapsePolicyChanged, true
}

// mandateStanding reads the mandate of a webhook under governed credentials:
// whether it is active now, and when it ends. A webhook with no mandate has no
// standing.
func (h *Handler) mandateStanding(ctx context.Context, hook webhookRow) (bool, time.Time, error) {
	if h.governed == nil {
		return true, time.Time{}, nil
	}
	if hook.MandateID == nil || strings.TrimSpace(*hook.MandateID) == "" {
		return false, time.Time{}, nil
	}
	return h.governed.Standing(ctx, *hook.MandateID)
}
