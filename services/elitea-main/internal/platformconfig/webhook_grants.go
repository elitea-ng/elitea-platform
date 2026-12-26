package platformconfig

import (
	"context"
	"math"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The settings of "run without asking" for an inbound webhook (ADR-0069
// decision 14.2, issue 4560). The keys live in SectionApprovals beside the
// other limits of unattended runs.
//
// This is NOT the switch approvals.unattended_grants. That switch is for the
// grant a person gives when they start a run; turning one off must not turn
// the other off. A webhook grant can exist only when this switch says
// `allowed` AND the project's own switch is on (the tenant table
// inbound_webhook_project_settings). The platform default is `allowed`; the
// project switch is off until a project turns it on, so a fresh installation
// makes no grant until a project does. An administrator can set `forbidden`.
const (
	// KeyApprovalsWebhookGrants is `allowed` or `forbidden`. Default allowed (the project switch is off).
	KeyApprovalsWebhookGrants = "webhook_grants"
	// KeyWebhookGrantMaxRunsPerHour is the most runs one grant lets start in
	// an hour. Default 20. An owner may name a lower number.
	KeyWebhookGrantMaxRunsPerHour = "webhook_grant_max_runs_per_hour"
	// KeyWebhookGrantMaxUsesPerDay is the most uses of named tools one grant
	// may make in a day (UTC). Default 100. An owner may name a lower number.
	KeyWebhookGrantMaxUsesPerDay = "webhook_grant_max_uses_per_day"
	// KeyWebhookGrantSpendMultiplier makes the spend per day: the per-run
	// spend cap of the agent's tier times this number. Default 10.
	KeyWebhookGrantSpendMultiplier = "webhook_grant_spend_multiplier"
	// KeyWebhookGrantDefaultDays is how long a grant lasts when its owner
	// names no time. Default 30.
	KeyWebhookGrantDefaultDays = "webhook_grant_default_days"
	// KeyWebhookGrantMaxDays is the longest a grant can last. Default 90.
	KeyWebhookGrantMaxDays = "webhook_grant_max_days"
)

// The values of KeyApprovalsWebhookGrants.
const (
	WebhookGrantsAllowed   = "allowed"
	WebhookGrantsForbidden = "forbidden"
)

// The defaults and the bounds of the keys above.
const (
	DefaultWebhookGrantRunsPerHour     = 20
	DefaultWebhookGrantUsesPerDay      = 100
	DefaultWebhookGrantSpendMultiplier = 10
	DefaultWebhookGrantDays            = 30
	DefaultWebhookGrantMaxDays         = 90
	MaxWebhookGrantRunsPerHourBound    = 1_000
	MaxWebhookGrantUsesPerDayBound     = 10_000
	MaxWebhookGrantSpendMultiplier     = 1_000
	MaxWebhookGrantDaysBound           = 365
	// MaxWebhookGrantTools is the most tools one grant names. It is fixed and
	// not a setting: a webhook is reachable from the network, so the first
	// release is smaller than the grant a person gives (64).
	MaxWebhookGrantTools = 16
)

// WebhookGrantSettings is the webhook grant part of SectionApprovals.
type WebhookGrantSettings struct {
	// Allowed is approvals.webhook_grants being `allowed`.
	Allowed bool
	// MaxRunsPerHour and MaxUsesPerDay are the largest limits a grant can
	// name, and the ones it takes when it names none.
	MaxRunsPerHour int
	MaxUsesPerDay  int
	// SpendMultiplier times the per-run spend cap of the agent's tier is the
	// spend per day of a grant.
	SpendMultiplier float64
	// DefaultDays and MaxDays bound the life of a grant.
	DefaultDays int
	MaxDays     int
}

// DefaultWebhookGrantSettings is what a store with no reader of the settings
// uses. It forbids every grant, so that a missing reader is never a yes. A
// deployment that never saved the keys is read by WebhookGrantSettingsFromValues,
// which allows them.
func DefaultWebhookGrantSettings() WebhookGrantSettings {
	return WebhookGrantSettings{
		Allowed:         false,
		MaxRunsPerHour:  DefaultWebhookGrantRunsPerHour,
		MaxUsesPerDay:   DefaultWebhookGrantUsesPerDay,
		SpendMultiplier: DefaultWebhookGrantSpendMultiplier,
		DefaultDays:     DefaultWebhookGrantDays,
		MaxDays:         DefaultWebhookGrantMaxDays,
	}
}

// WebhookGrantSettingsFromValues is the overlay of SectionApprovals. A key that
// was never saved means `allowed`; any saved value but the text `allowed`
// forbids the grants. A value of the wrong type
// keeps the default, a value out of range is clamped, and a default above its
// maximum is lowered to it.
func WebhookGrantSettingsFromValues(values Values) WebhookGrantSettings {
	settings := DefaultWebhookGrantSettings()
	settings.Allowed = true
	if _, saved := values[KeyApprovalsWebhookGrants]; saved {
		settings.Allowed = values.String(KeyApprovalsWebhookGrants, WebhookGrantsForbidden) == WebhookGrantsAllowed
	}
	settings.MaxRunsPerHour = int(wholeInRange(values, KeyWebhookGrantMaxRunsPerHour,
		DefaultWebhookGrantRunsPerHour, 1, MaxWebhookGrantRunsPerHourBound))
	settings.MaxUsesPerDay = int(wholeInRange(values, KeyWebhookGrantMaxUsesPerDay,
		DefaultWebhookGrantUsesPerDay, 1, MaxWebhookGrantUsesPerDayBound))
	settings.SpendMultiplier = wholeInRange(values, KeyWebhookGrantSpendMultiplier,
		DefaultWebhookGrantSpendMultiplier, 1, MaxWebhookGrantSpendMultiplier)
	settings.MaxDays = int(wholeInRange(values, KeyWebhookGrantMaxDays,
		DefaultWebhookGrantMaxDays, 1, MaxWebhookGrantDaysBound))
	settings.DefaultDays = min(int(wholeInRange(values, KeyWebhookGrantDefaultDays,
		DefaultWebhookGrantDays, 1, MaxWebhookGrantDaysBound)), settings.MaxDays)
	return settings
}

// SpendPerDay is the spend limit per day of a grant on an agent whose tier has
// the per-run spend cap perRunUSD. 0 is no limit: a tier with no per-run cap
// gives no default spend limit, as for the chain of a person's grant.
func (s WebhookGrantSettings) SpendPerDay(perRunUSD float64) float64 {
	if perRunUSD <= 0 || math.IsNaN(perRunUSD) || math.IsInf(perRunUSD, 0) {
		return 0
	}
	return math.Round(perRunUSD*s.SpendMultiplier*10000) / 10000
}

// LoadWebhookGrantSettings reads the webhook grant settings. A database
// without the table never saved them and answers the defaults: forbidden.
func LoadWebhookGrantSettings(ctx context.Context, pool *pgxpool.Pool) (WebhookGrantSettings, error) {
	if pool == nil {
		// No database is no answer, and no answer is never a yes.
		return DefaultWebhookGrantSettings(), nil
	}
	values, err := Load(ctx, pool, SectionApprovals)
	if UndefinedTable(err) {
		return DefaultWebhookGrantSettings(), nil
	}
	if err != nil {
		return DefaultWebhookGrantSettings(), err
	}
	return WebhookGrantSettingsFromValues(values), nil
}

// WebhookGrantSettingsSource reads the settings on every call: the approvals
// section is live and nothing caches it.
type WebhookGrantSettingsSource struct {
	Pool *pgxpool.Pool
}

// Get reads the settings.
func (s WebhookGrantSettingsSource) Get(ctx context.Context) (WebhookGrantSettings, error) {
	return LoadWebhookGrantSettings(ctx, s.Pool)
}
