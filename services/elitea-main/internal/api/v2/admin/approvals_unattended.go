package admin

import (
	"fmt"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// The unattended grant fields of the approvals section (ADR-0045 decisions
// 2 and 4, #1435, #1436). They are LIVE: a start reads them when it admits
// a grant, and a chain check reads the limits the start stored.

// unattendedGrantFields are the grant switch, the withheld categories and
// the chain defaults and maxima.
func unattendedGrantFields(section string) []map[string]any {
	defaults := platformconfig.DefaultUnattendedSettings()
	whole := func(key, title, description string, fallback, low, high int) map[string]any {
		return map[string]any{
			"key": key, "type": "integer", "title": title, "description": description,
			"section": section, "default": fallback, "minimum": low, "maximum": high,
		}
	}
	return []map[string]any{
		{
			"key":   platformconfig.KeyApprovalsUnattendedGrants,
			"type":  "boolean",
			"title": "Unattended Grants",
			"description": "A person who starts a run can give an unattended grant: the answers to the step " +
				"limit, the output limit and named sensitive tools, before the run starts. Each use of a named " +
				"tool is recorded in the audit trail as that person's decision (reason unattended_grant). " +
				"Turn this off to refuse every grant (422 unattended_grant_refused). Schedules and triggers " +
				"never carry a grant.",
			"section": section,
			"default": defaults.Enabled,
		},
		{
			"key":   platformconfig.KeyApprovalsRunBrief,
			"type":  "boolean",
			"title": "Run Brief and Goal Check",
			"description": "When a run to completion starts, a small model writes a brief from the request: " +
				"the goal and the conditions that show the work is done. Before the chain ends as completed, " +
				"the small model checks the conditions against the transcript. A condition that is not met " +
				"starts one more continuation. Each call costs a small amount and counts against the chain's " +
				"spend. Turn this off to end chains as before, with no brief and no check.",
			"section": section,
			"default": defaults.RunBrief,
		},
		{
			"key":   platformconfig.KeyApprovalsWithheldCategories,
			"type":  "array",
			"items": map[string]any{"type": "string", "enum": toolcategory.Strings()},
			"title": "Categories a Grant Cannot Name",
			"description": "A grant that names a tool in one of these categories is refused. The default " +
				"withholds payment.",
			"section":  section,
			"default":  categoryValues(defaults.Withheld),
			"maxItems": len(toolcategory.All),
		},
		whole(platformconfig.KeyApprovalsChainDefaultContinuations, "Chain: Default Continuations",
			"How many automatic continuations a chain gets when its grant names no number. Default 20.",
			platformconfig.DefaultChainContinuations, 0, platformconfig.MaxChainContinuationsBound),
		whole(platformconfig.KeyApprovalsChainMaxContinuations, "Chain: Maximum Continuations",
			"The largest number of continuations a grant can name. A larger number is refused. Default 200.",
			platformconfig.DefaultChainMaxContinuations, 0, platformconfig.MaxChainContinuationsBound),
		whole(platformconfig.KeyApprovalsChainSpendMultiplier, "Chain: Default Spend Multiplier",
			"When a grant names no spend limit, the chain's limit is the per-run spend cap of the agent's "+
				"tier (Run Caps section) times this number. Default 10. No per-run cap means no default limit.",
			platformconfig.DefaultChainSpendMultiplier, 1, platformconfig.MaxChainSpendMultiplier),
		{
			"key":   platformconfig.KeyApprovalsChainMaxSpendUSD,
			"type":  "number",
			"title": "Chain: Maximum Spend (USD)",
			"description": "The largest chain spend a grant can name, in USD. 0 (the default) sets no platform " +
				"maximum. The gateway's period budgets apply to every link of a chain in all cases.",
			"section": section,
			"default": 0,
			"minimum": 0,
			"maximum": platformconfig.MaxChainSpendUSDBound,
		},
		whole(platformconfig.KeyApprovalsChainDefaultDeadlineHours, "Chain: Default Deadline (hours)",
			"How long a chain can run when its grant names no deadline. Default 12.",
			platformconfig.DefaultChainDeadlineHours, platformconfig.MinChainDeadlineHours,
			platformconfig.MaxChainDeadlineHoursBound),
		whole(platformconfig.KeyApprovalsChainMaxDeadlineHours, "Chain: Maximum Deadline (hours)",
			"The longest deadline a grant can name. A longer one is refused. Default 168 (7 days).",
			platformconfig.DefaultChainMaxDeadlineHours, platformconfig.MinChainDeadlineHours,
			platformconfig.MaxChainDeadlineHoursBound),
		{
			"key":   platformconfig.KeyApprovalsExternalWaits,
			"type":  "boolean",
			"title": "Waits for CI",
			"description": "A run can wait for an external condition, such as a pull request's CI checks " +
				"(the GitHub toolkit's wait_for_ci). It holds no worker and no model while it waits: the " +
				"main service polls GitHub with outbound calls only and continues the run in the same " +
				"conversation when CI finishes. Turn this off to refuse new waits (external_waits_disabled); " +
				"open waits run to their end.",
			"section": section,
			"default": true,
		},
		whole(platformconfig.KeyApprovalsExternalWaitMaxMinutes, "Waits for CI: Maximum (minutes)",
			"The longest a run can wait. A longer timeout_minutes is lowered to this, and the result says so. "+
				"Default 360 (6 hours), at most 2880 (48 hours).",
			externalwait.DefaultMaxMinutes, externalwait.MinBoundMinutes, externalwait.MaxBoundMinutes),
		whole(platformconfig.KeyApprovalsExternalWaitDefaultMinutes, "Waits for CI: Default (minutes)",
			"How long a run waits when the tool names no timeout. Default 180 (3 hours). A default above "+
				"the maximum is lowered to the maximum.",
			externalwait.DefaultDefaultMinutes, externalwait.MinBoundMinutes, externalwait.MaxBoundMinutes),
		whole(platformconfig.KeyApprovalsExternalWaitMaxParkedPerProject, "Waits for CI: Open Waits per Project",
			"The most runs of one project that can wait at once. A wait over the limit is refused "+
				"(too_many_waits) and the run goes on. Default 25.",
			externalwait.DefaultMaxParkedPerProject, externalwait.MinParkedPerProject,
			externalwait.MaxParkedPerProjectBound),
		{
			"key":   platformconfig.KeyApprovalsExternalWaitWebhookRecheck,
			"type":  "boolean",
			"title": "Waits for CI: Webhook Re-check",
			"description": "Lets a signed GitHub webhook of a re-check trigger move the next poll of a waiting " +
				"run to now. It only shortens the wait: the poll decides, and a webhook never continues a " +
				"run by itself. Off by default; off, events are accepted and ignored.",
			"section": section,
			"default": false,
		},
	}
}

// validateUnattendedGrantValues checks the grant fields of a save.
func validateUnattendedGrantValues(values map[string]any) string {
	for _, key := range []string{platformconfig.KeyApprovalsUnattendedGrants, platformconfig.KeyApprovalsRunBrief,
		platformconfig.KeyApprovalsExternalWaits, platformconfig.KeyApprovalsExternalWaitWebhookRecheck} {
		if raw, present := values[key]; present {
			if _, ok := raw.(bool); !ok {
				return fmt.Sprintf("%q must be true or false", key)
			}
		}
	}
	if raw, present := values[platformconfig.KeyApprovalsWithheldCategories]; present {
		if _, isList := raw.([]any); !isList {
			return fmt.Sprintf("%q must be a list of categories", platformconfig.KeyApprovalsWithheldCategories)
		}
		for _, entry := range approvalStrings(raw) {
			if entry == nil {
				return fmt.Sprintf("%q must be a list of categories", platformconfig.KeyApprovalsWithheldCategories)
			}
			if _, ok := toolcategory.Parse(*entry); !ok {
				return fmt.Sprintf("%q: %q is not a tool category", platformconfig.KeyApprovalsWithheldCategories, *entry)
			}
		}
	}
	type bound struct {
		key       string
		low, high float64
	}
	for _, check := range []bound{
		{platformconfig.KeyApprovalsChainDefaultContinuations, 0, platformconfig.MaxChainContinuationsBound},
		{platformconfig.KeyApprovalsChainMaxContinuations, 0, platformconfig.MaxChainContinuationsBound},
		{platformconfig.KeyApprovalsChainSpendMultiplier, 1, platformconfig.MaxChainSpendMultiplier},
		{platformconfig.KeyApprovalsChainDefaultDeadlineHours, platformconfig.MinChainDeadlineHours,
			platformconfig.MaxChainDeadlineHoursBound},
		{platformconfig.KeyApprovalsChainMaxDeadlineHours, platformconfig.MinChainDeadlineHours,
			platformconfig.MaxChainDeadlineHoursBound},
		{platformconfig.KeyApprovalsExternalWaitMaxMinutes, externalwait.MinBoundMinutes, externalwait.MaxBoundMinutes},
		{platformconfig.KeyApprovalsExternalWaitDefaultMinutes, externalwait.MinBoundMinutes,
			externalwait.MaxBoundMinutes},
		{platformconfig.KeyApprovalsExternalWaitMaxParkedPerProject, externalwait.MinParkedPerProject,
			externalwait.MaxParkedPerProjectBound},
	} {
		if raw, present := values[check.key]; present && !platformconfig.ValidWholeInRange(raw, check.low, check.high) {
			return fmt.Sprintf("%q must be a whole number from %.0f to %.0f", check.key, check.low, check.high)
		}
	}
	if raw, present := values[platformconfig.KeyApprovalsChainMaxSpendUSD]; present {
		usd, ok := raw.(float64)
		if !ok || usd < 0 || usd > platformconfig.MaxChainSpendUSDBound {
			return fmt.Sprintf("%q must be a USD amount from 0 to %d", platformconfig.KeyApprovalsChainMaxSpendUSD,
				platformconfig.MaxChainSpendUSDBound)
		}
	}
	return ""
}
