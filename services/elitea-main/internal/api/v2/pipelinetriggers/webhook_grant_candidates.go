package pipelinetriggers

// What a screen needs to offer "run without asking" for a webhook (ADR-0069
// decision 14.4, issue 4589): the tools of the bound version that would stop an
// unattended run, each judged by the SAME rules the create route applies to a
// named tool, so the browser never decides which tool is allowed. A tool that
// cannot be named says why, with the reason the create route would give.

import (
	"context"
	"net/http"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkitaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkittargets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/webhookgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// grantCandidateView is one tool that would stop an unattended run.
type grantCandidateView struct {
	ToolkitName  string   `json:"toolkit_name"`
	ToolName     string   `json:"tool_name"`
	Category     string   `json:"category"`
	StopsBecause []string `json:"stops_because"`
	CanBeNamed   bool     `json:"can_be_named"`
	// Reason is why the tool cannot be named; empty when it can.
	Reason string `json:"reason,omitempty"`
	// HasTargetList is the toolkit being of a family with a list of allowed
	// targets, and Targets is that list.
	HasTargetList bool     `json:"has_target_list"`
	Targets       []string `json:"targets"`
	// AnyTarget is a tool whose toolkit has no list: the owner confirms that it
	// reaches every target its credential reaches.
	AnyTarget bool `json:"any_target"`
}

// grantLimitsView is what a new grant may ask for.
type grantLimitsView struct {
	DefaultDays    int     `json:"default_days"`
	MaxDays        int     `json:"max_days"`
	MaxRunsPerHour int     `json:"max_runs_per_hour"`
	MaxUsesPerDay  int     `json:"max_uses_per_day"`
	MaxSpendPerDay float64 `json:"max_spend_per_day"`
}

// grantCandidatesView is the answer.
type grantCandidatesView struct {
	// CanGrant is whether the webhook could take a grant now. When it is false,
	// BlockedBy says why, in the reasons of the create route.
	CanGrant bool `json:"can_grant"`
	// CallerIsOwner is the caller being the owner of the webhook. Only the owner
	// makes a grant: for anyone else CanGrant is false and BlockedBy says so.
	CallerIsOwner bool   `json:"caller_is_owner"`
	BlockedBy     string `json:"blocked_by,omitempty"`
	Tier          string `json:"tier"`
	// Governed is credential governance being on: a tool with no list of
	// allowed targets cannot be named.
	Governed bool `json:"governed"`
	MaxTools int  `json:"max_tools"`
	// NotListed names the toolkits whose tools are not known here (no list of
	// selected tools and no declaration), so the screen can say so.
	NotListed []string             `json:"not_listed"`
	Limits    grantLimitsView      `json:"limits"`
	Tools     []grantCandidateView `json:"tools"`
}

// The reasons a webhook cannot take a grant at all, besides the reasons of the
// create route (webhook_grant_routes.go): the codes the create route answers
// for a switch that is off, an existing grant, and a caller who is not the
// owner. They come from the registry, as the create route's do.
var (
	blockedForbidden  = codeGrantForbidden
	blockedProjectOff = codeGrantProjectOff
	blockedExists     = codeGrantExists
	blockedNotOwner   = codeNotOwner
)

// GetWebhookGrantCandidates lists what a grant of this webhook could name. The
// owner and a holder of ManagePermission read it; nothing in it is a secret.
func (h *Handler) GetWebhookGrantCandidates(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	caller, ok := h.seesWebhook(w, r, route, hook)
	if !ok {
		return
	}
	if h.grantStore == nil {
		writeError(w, http.StatusServiceUnavailable, "grants are not available on this deployment")
		return
	}
	ctx := r.Context()
	fail := func(err error, what string) {
		h.log().Error("pipelinetriggers: "+what, "err", err)
		writeError(w, http.StatusInternalServerError, "the tools could not be read")
	}
	platform, err := h.grantStore.PlatformSettings(ctx)
	if err != nil {
		fail(err, "read the webhook grant settings")
		return
	}
	tier, err := h.agentTier(ctx, route.projectID, hook.ApplicationID)
	if err != nil {
		fail(err, "read the tier of an agent for the grant tools")
		return
	}
	view := grantCandidatesView{
		Tier: string(tier), Governed: h.governed != nil, MaxTools: platformconfigMaxTools,
		NotListed: []string{}, Tools: []grantCandidateView{},
		Limits: grantLimitsView{
			DefaultDays: platform.DefaultDays, MaxDays: platform.MaxDays, MaxRunsPerHour: platform.MaxRunsPerHour,
			MaxUsesPerDay: platform.MaxUsesPerDay, MaxSpendPerDay: h.defaultGrantSpend(ctx, route.projectID, hook.ApplicationID, platform),
		},
	}
	blocked, err := h.grantBlocker(ctx, route, hook, platform)
	if err != nil {
		fail(err, "read what blocks a grant")
		return
	}
	view.CallerIsOwner = caller.isOwner(hook)
	if blocked == "" && !view.CallerIsOwner {
		blocked = blockedNotOwner
	}
	view.BlockedBy, view.CanGrant = blocked, blocked == ""
	rules, err := h.grantRules(ctx)
	if err != nil {
		fail(err, "read the rules of the platform for the grant tools")
		return
	}
	guardrails, err := platformconfig.LoadGuardrails(ctx, h.pool)
	if err != nil {
		// The tools the administrators marked are not known: say what is known,
		// the policy decides the rest, and the create route reads them again.
		h.log().Warn("pipelinetriggers: read the sensitive tools for the grant tools", "err", err)
	}
	toolkits, err := h.versionGrantToolkits(ctx, route.schema, hook.VersionID)
	if err != nil {
		fail(err, "read the toolkits of a version for the grant tools")
		return
	}
	var tools []webhookgrant.Tool
	for _, toolkit := range toolkits {
		names, listed := grantToolNames(toolkit)
		if !listed {
			view.NotListed = append(view.NotListed, toolkit.Name)
			continue
		}
		for _, name := range names {
			if toolkitaccess.Withholds(toolkit.Type, toolkit.Settings, name) {
				continue // the agent does not have the tool
			}
			_, category, _ := resolveGrantTool([]grantToolkit{toolkit}, toolkit.Name, name)
			_, sensitive := guardrails.SensitiveMatch(name, toolkit.Type, toolkit.Name)
			family := toolkittargets.HasTargets(toolkit.Type)
			var targets []string
			if family {
				targets, _ = toolkittargets.Parse(toolkit.Type, toolkit.Settings)
			}
			tools = append(tools, webhookgrant.Tool{
				Toolkit: toolkit.Name, Name: name, Category: category, Sensitive: sensitive,
				AlwaysAsks: toolkitaccess.AlwaysAsks(toolkit.Type, name), HasTargets: family, Targets: targets,
			})
		}
	}
	for _, candidate := range rules.Candidates(tier, h.governed != nil, tools) {
		targets := candidate.Targets
		if targets == nil {
			targets = []string{}
		}
		view.Tools = append(view.Tools, grantCandidateView{
			ToolkitName: candidate.Toolkit, ToolName: candidate.Name, Category: string(candidate.Category),
			StopsBecause: candidate.StopsBecause, CanBeNamed: candidate.CanBeNamed, Reason: candidate.Reason,
			HasTargetList: candidate.HasTargets, Targets: targets, AnyTarget: candidate.AnyTarget,
		})
	}
	writeJSON(w, http.StatusOK, view)
}

// grantToolNames lists the tools of a toolkit that a grant could name: the
// selected tools, or every tool the contract declares for its type. A toolkit
// with neither is not listed.
func grantToolNames(toolkit grantToolkit) ([]string, bool) {
	if len(toolkit.Selected) > 0 {
		return toolkit.Selected, true
	}
	names := toolcategory.DeclaredTools(toolkit.Type)
	return names, len(names) > 0
}

// grantBlocker is the first reason the webhook cannot take a grant at all, in
// the order planGrant checks them, or "". It reads the same facts; a test holds
// the two in step.
func (h *Handler) grantBlocker(
	ctx context.Context, route webhookRoute, hook webhookRow, platform platformconfig.WebhookGrantSettings,
) (string, error) {
	switch {
	case hook.State != webhookStateActive:
		return grantRefusedNotActive, nil
	case !webhookKindRunsVersion(hook.TargetKind):
		return grantRefusedNotAnAgent, nil
	case !webhookgrant.SignedMode(hook.AuthMode):
		return grantRefusedUnsignedMode, nil
	}
	target, err := h.resolveRunTarget(ctx, route.schema, hook.VersionID, pipelinesAndAgents)
	if err != nil {
		return "", err
	}
	if target.IsPipeline {
		return grantRefusedNotAnAgent, nil
	}
	var versionName string
	if err := h.pool.QueryRow(ctx, "SELECT name FROM "+route.schema+".application_versions WHERE id = $1", hook.VersionID).Scan(&versionName); err != nil {
		return "", err
	}
	if versionName == "base" {
		return grantRefusedBaseVersion, nil
	}
	if !platform.Allowed {
		return blockedForbidden, nil
	}
	on, err := h.grantStore.ProjectSwitch(ctx, route.projectID)
	if err != nil {
		return "", err
	}
	if !on {
		return blockedProjectOff, nil
	}
	if _, err := h.grantStore.Active(ctx, route.projectID, hook.ID); err == nil {
		return blockedExists, nil
	}
	if nested, err := h.versionIsAmbiguous(ctx, route.schema, hook.VersionID); err != nil {
		return "", err
	} else if nested {
		return grantRefusedNestedAgent, nil
	}
	if h.governed != nil {
		active, _, err := h.mandateStanding(ctx, hook)
		if err != nil {
			return "", err
		}
		if !active {
			return grantRefusedMandate, nil
		}
	}
	return "", nil
}
