package admin

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// The webhook grant fields of the approvals section (ADR-0069 decision 14,
// issue 4560). They are about the grant an OWNER of an inbound webhook gives so
// that named tools run without a person asking. They are not the fields of the
// grant a person gives when they start a run (approvals.unattended_grants):
// turning one off does not turn the other off.
//
// The switch is LIVE. A webhook delivery reads it before it hands a grant to a
// run, and a save that leaves it off ends every grant (WebhookGrantLapser).

// WebhookGrantLapser ends the grants that a switch no longer allows. The
// pipeline trigger handler is the one that does it.
type WebhookGrantLapser interface {
	SweepWebhookGrants(ctx context.Context) (int, error)
}

// WithWebhookGrantLapser supplies the lapser a save of approvals.webhook_grants
// calls. Nil is ignored.
func WithWebhookGrantLapser(lapser WebhookGrantLapser) Option {
	return func(h *Handler) {
		if lapser != nil {
			h.webhookGrants = lapser
		}
	}
}

// lapseWebhookGrantsAfterSave ends every grant when the stored switch is not
// `allowed`. It runs after the write, and a failure is logged: the delivery
// path checks the switch at every call, so a grant cannot run in the meantime,
// and the sweep job repeats this every five minutes.
func (h *Handler) lapseWebhookGrantsAfterSave(r *http.Request, section string) {
	if section != platformconfig.SectionApprovals || h.webhookGrants == nil {
		return
	}
	// The stored value, not the body: a save writes the keys it names and the
	// others keep what they had.
	stored, err := h.loadSectionValues(r, section)
	if err != nil {
		slog.Error("admin: could not read the approvals section to end webhook grants", "err", err)
		return
	}
	if platformconfig.WebhookGrantSettingsFromValues(platformconfig.Values(stored)).Allowed {
		return
	}
	if _, err := h.webhookGrants.SweepWebhookGrants(r.Context()); err != nil {
		slog.Error("admin: could not end the webhook grants after the switch went off", "err", err)
	}
}

// webhookGrantFields are the fields of the section.
func webhookGrantFields(section string) []map[string]any {
	whole := func(key, title, description string, fallback, low, high int) map[string]any {
		return map[string]any{
			"key": key, "type": "integer", "title": title, "description": description,
			"section": section, "default": fallback, "minimum": low, "maximum": high,
		}
	}
	return []map[string]any{
		{
			"key":   platformconfig.KeyApprovalsWebhookGrants,
			"type":  "string",
			"title": "Webhook Grants",
			"description": "Whether the owner of an inbound webhook may let named tools run without asking. " +
				"forbidden refuses every grant and ends the ones that exist. allowed (the default) lets a project " +
				"turn grants on for itself; a project's own switch is off until it does. This is not the switch for the grants a person gives when they " +
				"start a run.",
			"section": section,
			"default": platformconfig.WebhookGrantsAllowed,
			"enum":    []string{platformconfig.WebhookGrantsForbidden, platformconfig.WebhookGrantsAllowed},
		},
		whole(platformconfig.KeyWebhookGrantMaxRunsPerHour, "Webhook Grants: Runs Started per Hour",
			"The most runs one grant lets start in an hour. An owner may name a lower number. Default 20.",
			platformconfig.DefaultWebhookGrantRunsPerHour, 1, platformconfig.MaxWebhookGrantRunsPerHourBound),
		whole(platformconfig.KeyWebhookGrantMaxUsesPerDay, "Webhook Grants: Tool Uses per Day",
			"The most uses of the named tools one grant allows in a day (UTC). An owner may name a lower number. "+
				"Default 100.",
			platformconfig.DefaultWebhookGrantUsesPerDay, 1, platformconfig.MaxWebhookGrantUsesPerDayBound),
		whole(platformconfig.KeyWebhookGrantSpendMultiplier, "Webhook Grants: Spend Multiplier",
			"The spend per day of a grant is the per-run spend cap of the tier of the agent times this number. "+
				"Default 10.",
			platformconfig.DefaultWebhookGrantSpendMultiplier, 1, platformconfig.MaxWebhookGrantSpendMultiplier),
		whole(platformconfig.KeyWebhookGrantDefaultDays, "Webhook Grants: Default Days",
			"How long a grant lasts when its owner names no time. Default 30.",
			platformconfig.DefaultWebhookGrantDays, 1, platformconfig.MaxWebhookGrantDaysBound),
		whole(platformconfig.KeyWebhookGrantMaxDays, "Webhook Grants: Longest Grant (days)",
			"The longest a grant can last. Default 90.",
			platformconfig.DefaultWebhookGrantMaxDays, 1, platformconfig.MaxWebhookGrantDaysBound),
	}
}

// validateWebhookGrantValues checks the webhook grant fields of a save.
func validateWebhookGrantValues(values map[string]any) string {
	if raw, present := values[platformconfig.KeyApprovalsWebhookGrants]; present {
		mode, _ := raw.(string)
		if mode != platformconfig.WebhookGrantsAllowed && mode != platformconfig.WebhookGrantsForbidden {
			return fmt.Sprintf("%q must be %q or %q", platformconfig.KeyApprovalsWebhookGrants,
				platformconfig.WebhookGrantsAllowed, platformconfig.WebhookGrantsForbidden)
		}
	}
	type bound struct {
		key  string
		high float64
	}
	for _, check := range []bound{
		{platformconfig.KeyWebhookGrantMaxRunsPerHour, platformconfig.MaxWebhookGrantRunsPerHourBound},
		{platformconfig.KeyWebhookGrantMaxUsesPerDay, platformconfig.MaxWebhookGrantUsesPerDayBound},
		{platformconfig.KeyWebhookGrantSpendMultiplier, platformconfig.MaxWebhookGrantSpendMultiplier},
		{platformconfig.KeyWebhookGrantDefaultDays, platformconfig.MaxWebhookGrantDaysBound},
		{platformconfig.KeyWebhookGrantMaxDays, platformconfig.MaxWebhookGrantDaysBound},
	} {
		if raw, present := values[check.key]; present && !platformconfig.ValidWholeInRange(raw, 1, check.high) {
			return fmt.Sprintf("%q must be a whole number from 1 to %.0f", check.key, check.high)
		}
	}
	return ""
}
