package admin

import (
	"fmt"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// The webhook limit fields of the approvals section (ADR-0069 decision 11,
// issue 4557). They are LIVE: a webhook call reads them when it is admitted.
// The check reads the transcript of the runs and is not a lock.

// webhookLimitFields are the defaults and the ceilings of the limits of the
// runs that inbound webhooks start.
func webhookLimitFields(section string) []map[string]any {
	whole := func(key, title, description string, fallback, high int) map[string]any {
		return map[string]any{
			"key": key, "type": "integer", "title": title, "description": description,
			"section": section, "default": fallback,
			"minimum": platformconfig.MinWebhookLimit, "maximum": high,
		}
	}
	return []map[string]any{
		whole(platformconfig.KeyWebhookMaxInFlight, "Webhooks: Runs in Flight per Webhook",
			"The most runs of one webhook that are still running. A call over the limit is answered 429 with "+
				"Retry-After. A run that waits for an approval does not count. Default 4. A project administrator "+
				"can change it for one webhook, up to the ceiling below.",
			platformconfig.DefaultWebhookMaxInFlight, platformconfig.MaxWebhookInFlightBound),
		whole(platformconfig.KeyWebhookMaxInFlightCeiling, "Webhooks: Runs in Flight Ceiling",
			"The largest value a webhook can be set to for runs in flight. Default 20.",
			platformconfig.DefaultWebhookMaxInFlightCeiling, platformconfig.MaxWebhookInFlightBound),
		whole(platformconfig.KeyWebhookMaxPerWindow, "Webhooks: Runs Started in 10 Minutes",
			"The most runs one webhook starts in 10 minutes. A call over the limit is answered 429 with "+
				"Retry-After. Default 30.",
			platformconfig.DefaultWebhookMaxPerWindow, platformconfig.MaxWebhookPerWindowBound),
		whole(platformconfig.KeyWebhookMaxPerWindowCeiling, "Webhooks: Runs Started Ceiling",
			"The largest value a webhook can be set to for runs started in 10 minutes. Default 300.",
			platformconfig.DefaultWebhookMaxPerWindowCeiling, platformconfig.MaxWebhookPerWindowBound),
		whole(platformconfig.KeyWebhookMaxInFlightPerProject, "Webhooks: Runs in Flight per Project",
			"The most runs still running that all the webhooks of one project start together. Default 10.",
			platformconfig.DefaultWebhookMaxPerProject, platformconfig.MaxWebhookPerProjectBound),
		whole(platformconfig.KeyWebhookMaxWaitingApproval, "Webhooks: Runs Waiting for Approval",
			"The most runs of one webhook that wait for an approval at the same time. The next run that "+
				"would wait ends as failed, with a message that says why. Default 10.",
			platformconfig.DefaultWebhookMaxWaiting, platformconfig.MaxWebhookWaitingBound),
		whole(platformconfig.KeyWebhookMaxWaitingApprovalCeiling, "Webhooks: Runs Waiting Ceiling",
			"The largest value a webhook can be set to for runs that wait for an approval. Default 100.",
			platformconfig.DefaultWebhookMaxWaitingCeiling, platformconfig.MaxWebhookWaitingBound),
	}
}

// validateWebhookLimitValues checks the webhook limit fields of a save.
func validateWebhookLimitValues(values map[string]any) string {
	type bound struct {
		key  string
		high float64
	}
	for _, check := range []bound{
		{platformconfig.KeyWebhookMaxInFlight, platformconfig.MaxWebhookInFlightBound},
		{platformconfig.KeyWebhookMaxInFlightCeiling, platformconfig.MaxWebhookInFlightBound},
		{platformconfig.KeyWebhookMaxPerWindow, platformconfig.MaxWebhookPerWindowBound},
		{platformconfig.KeyWebhookMaxPerWindowCeiling, platformconfig.MaxWebhookPerWindowBound},
		{platformconfig.KeyWebhookMaxInFlightPerProject, platformconfig.MaxWebhookPerProjectBound},
		{platformconfig.KeyWebhookMaxWaitingApproval, platformconfig.MaxWebhookWaitingBound},
		{platformconfig.KeyWebhookMaxWaitingApprovalCeiling, platformconfig.MaxWebhookWaitingBound},
	} {
		if raw, present := values[check.key]; present &&
			!platformconfig.ValidWholeInRange(raw, platformconfig.MinWebhookLimit, check.high) {
			return fmt.Sprintf("%q must be a whole number from %d to %.0f", check.key,
				platformconfig.MinWebhookLimit, check.high)
		}
	}
	return ""
}
