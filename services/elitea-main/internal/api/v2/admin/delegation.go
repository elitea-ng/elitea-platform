package admin

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

// The delegation policy section (ADR-0044 decision 3, #1501). It is LIVE:
// Main reads it through a per-replica cache (platformconfig.CachedSection)
// every time it prepares an agent execution command, and a save on this
// replica drops the cache at once; other replicas see a save within
// platformconfig.DefaultSectionTTL.

// WithDelegationCache supplies the cache a delegation save drops.
func WithDelegationCache(cache SectionInvalidator) Option {
	return func(h *Handler) {
		if cache != nil {
			h.delegation = cache
		}
	}
}

func (h *Handler) invalidateDelegation(section string) {
	if section == platformconfig.SectionDelegation && h.delegation != nil {
		h.delegation.Invalidate()
	}
}

// delegationSection bounds what a delegated agent may do. It uses the
// permission of the other runtime governance sections (worker egress, run
// caps, configuration.governance), so no migration seeds a new one.
func delegationSection() map[string]any {
	const section = platformconfig.SectionDelegation
	defaults := platformconfig.DefaultDelegationSettings()
	return map[string]any{
		"id":     section,
		"access": agentGovernanceAccess(),
		"title":  "Delegation",
		"description": "Limits on delegation. When an agent calls a saved agent or pipeline, a pipeline node runs " +
			"one, or an agent starts a sub-agent, the delegated agent runs with only the toolkits, tools, " +
			"credentials, data classes and egress hosts that both it and its caller hold. A delegation that " +
			"needs more stops with DELEGATION_GRANT_MISSING, and one deeper than the maximum depth stops with " +
			"DELEGATION_DEPTH_EXCEEDED. The model reads the refusal, and the run's evidence records it. " +
			"An agent that attaches another agent gets a delegation grant for that edge, approved by an editor " +
			"of the caller: the callee may use what its caller holds and what the grant lists. The delegations " +
			"the migration of existing compositions left for review are on the Delegations awaiting review page.",
		"order":          6,
		"icon":           "account_tree",
		"always_visible": true,
		"fields": []map[string]any{
			{
				"key":   platformconfig.KeyDelegationMaxDepth,
				"type":  "integer",
				"title": "Maximum Delegation Depth",
				"description": fmt.Sprintf("How many delegations deep a run may go. The root agent is depth 0, "+
					"and saved agents, pipelines and sub-agents count together. From %d to %d; the default is %d.",
					platformconfig.MinDelegationMaxDepth, platformconfig.MaxDelegationMaxDepth,
					platformconfig.DefaultDelegationMaxDepth),
				"section": section,
				"default": defaults.MaxDepth,
				"minimum": platformconfig.MinDelegationMaxDepth,
				"maximum": platformconfig.MaxDelegationMaxDepth,
			},
			{
				"key":   platformconfig.KeyDelegationMode,
				"type":  "string",
				"title": "Mode",
				"description": "enforce (the default) refuses a delegation that needs a grant its caller does " +
					"not hold, and an installation that never saved a mode enforces. report records the missing " +
					"grant on the delegation step and lets the delegated agent run: use it as a migration " +
					"window (recommended 14 days) while the owners of the calling agents review the delegations " +
					"that await review, then return to enforce. The run principal bound and the depth are " +
					"enforced in both modes. Runs under the governed credential profile always enforce.",
				"section": section,
				"default": string(defaults.Mode),
				"enum":    []string{string(platformconfig.DelegationEnforce), string(platformconfig.DelegationReport)},
			},
			{
				"key":   platformconfig.KeyDelegationPrincipalBound,
				"type":  "boolean",
				"title": "Bound Delegation By The Run's Principal",
				"description": "On by default. A delegated agent never exceeds what the person who started the " +
					"run (or the mandate and project of an unattended run) may use: a toolkit hidden from that " +
					"person, a credential reference they may not use, or a tool outside their access stops the " +
					"delegation with DELEGATION_GRANT_MISSING and reason principal, in both modes, and report " +
					"mode never relaxes it. This also bounds an ad hoc conversation's toolkits. Turn it off only " +
					"while a worker from an earlier release still runs (it rejects the bound), then turn it on " +
					"again. A composition that reaches something its principal may not use stops working " +
					"while it is on.",
				"section": section,
				"default": defaults.PrincipalBound,
			},
			{
				"key":   platformconfig.KeyDelegationRequireSecondApprover,
				"type":  "boolean",
				"title": "Require A Second Approver For Delegation Grants",
				"description": "Off by default: an editor of the calling agent may approve the delegation grant " +
					"they proposed. When on, a person other than the proposer must approve it, the Approve " +
					"button is disabled for the proposer with the reason, and the server refuses the proposer's " +
					"approval on every path that approves a grant. A grant proposed while this is on keeps the " +
					"requirement if you turn it off later. Turn it on only when each project has at least two " +
					"people who can approve grants: a project with one such person cannot approve the grants " +
					"it proposes. A personal project, which has one member, is exempt unless the governed " +
					"credential profile is on. The governed profile always requires a second approver. Turning " +
					"this off is recorded in the audit and raises a security signal.",
				"section": section,
				"default": defaults.RequireSecondApprover,
			},
		},
	}
}

// validateDelegationValues applies the range and the mode the schema cannot
// enforce (JSON numbers arrive as float64, so integrality too).
func validateDelegationValues(section string, values map[string]any) string {
	if section != platformconfig.SectionDelegation {
		return ""
	}
	if raw, present := values[platformconfig.KeyDelegationMaxDepth]; present &&
		!platformconfig.ValidDelegationMaxDepth(raw) {
		return fmt.Sprintf("%q must be a whole number from %d to %d", platformconfig.KeyDelegationMaxDepth,
			platformconfig.MinDelegationMaxDepth, platformconfig.MaxDelegationMaxDepth)
	}
	if raw, present := values[platformconfig.KeyDelegationMode]; present {
		mode, _ := raw.(string)
		switch platformconfig.DelegationMode(mode) {
		case platformconfig.DelegationEnforce, platformconfig.DelegationReport:
		default:
			return fmt.Sprintf("%q must be enforce or report", platformconfig.KeyDelegationMode)
		}
	}
	if raw, present := values[platformconfig.KeyDelegationPrincipalBound]; present {
		if _, isBool := raw.(bool); !isBool {
			return fmt.Sprintf("%q must be true or false", platformconfig.KeyDelegationPrincipalBound)
		}
	}
	if raw, present := values[platformconfig.KeyDelegationRequireSecondApprover]; present {
		if _, isBool := raw.(bool); !isBool {
			return fmt.Sprintf("%q must be true or false", platformconfig.KeyDelegationRequireSecondApprover)
		}
	}
	return ""
}

// readDelegationPriorTx reads the section as stored before a save, under a
// transaction lock, so the audit event measures the change against the values
// the save replaces. nil for every other section.
func readDelegationPriorTx(ctx context.Context, tx pgx.Tx, section string) (platformconfig.Values, error) {
	if section != platformconfig.SectionDelegation {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('centry.platform_config:delegation'))`); err != nil {
		return nil, err
	}
	return platformconfig.LoadVia(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
		return tx.Query(ctx, sql, args...)
	}, section)
}

// recordDelegationTx appends the config.changed event of a save that changes
// the second approver setting; turning it off raises platform.control_disabled
// (change delegation_second_approver_off). Every other save of the section
// keeps its existing behaviour and writes no event here.
func recordDelegationTx(ctx context.Context, tx pgx.Tx, section string, prior platformconfig.Values, values map[string]any, author string) error {
	if section != platformconfig.SectionDelegation {
		return nil
	}
	return signalconfig.RecordDelegationSecondApproverChangeTx(ctx, tx, prior, values, markdownImagesPrincipal(ctx, author))
}
