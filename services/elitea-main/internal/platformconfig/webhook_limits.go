package platformconfig

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The limits of the runs that inbound webhooks start (ADR-0069 decision 11,
// issue 4557). The keys live in SectionApprovals next to the other limits of
// unattended runs.
//
// Three of the four limits have a default and a ceiling. A project
// administrator may change the limit of one webhook, and the value of a
// webhook never passes its ceiling. The fourth, the runs in flight of a whole
// project, is one value and has no per-webhook override.
//
// The check reads the transcript of the runs and is not a lock: deliveries
// that arrive in the same instant can each pass it.
const (
	// KeyWebhookMaxInFlight is the runs of one webhook that are still
	// running. Default 4.
	KeyWebhookMaxInFlight = "webhook_max_in_flight"
	// KeyWebhookMaxInFlightCeiling is the most a webhook may be set to.
	KeyWebhookMaxInFlightCeiling = "webhook_max_in_flight_ceiling"
	// KeyWebhookMaxPerWindow is the runs one webhook starts in ten minutes.
	// Default 30. A call over it is answered 429 with Retry-After.
	KeyWebhookMaxPerWindow = "webhook_max_per_window"
	// KeyWebhookMaxPerWindowCeiling is the most a webhook may be set to.
	KeyWebhookMaxPerWindowCeiling = "webhook_max_per_window_ceiling"
	// KeyWebhookMaxInFlightPerProject is the runs in flight of all the
	// webhooks of one project together. Default 10.
	KeyWebhookMaxInFlightPerProject = "webhook_max_in_flight_per_project"
	// KeyWebhookMaxWaitingApproval is the runs of one webhook that may wait
	// for an approval at the same time. Default 10. The next run that would
	// wait ends as failed, with a message that says why.
	KeyWebhookMaxWaitingApproval = "webhook_max_waiting_approval"
	// KeyWebhookMaxWaitingApprovalCeiling is the most a webhook may be set to.
	KeyWebhookMaxWaitingApprovalCeiling = "webhook_max_waiting_approval_ceiling"
)

// The defaults and the bounds of the keys above.
const (
	DefaultWebhookMaxInFlight         = 4
	DefaultWebhookMaxInFlightCeiling  = 20
	DefaultWebhookMaxPerWindow        = 30
	DefaultWebhookMaxPerWindowCeiling = 300
	DefaultWebhookMaxPerProject       = 10
	DefaultWebhookMaxWaiting          = 10
	DefaultWebhookMaxWaitingCeiling   = 100
	MaxWebhookInFlightBound           = 1_000
	MaxWebhookPerWindowBound          = 10_000
	MaxWebhookPerProjectBound         = 10_000
	MaxWebhookWaitingBound            = 1_000
	MinWebhookLimit                   = 1
)

// WebhookLimits is the part of SectionApprovals that limits webhook runs.
// Each default is at most its ceiling.
type WebhookLimits struct {
	InFlight, InFlightCeiling       int
	PerWindow, PerWindowCeiling     int
	InFlightPerProject              int
	WaitingApproval, WaitingCeiling int
}

// DefaultWebhookLimits is a deployment that never saved the keys.
func DefaultWebhookLimits() WebhookLimits {
	return WebhookLimits{
		InFlight: DefaultWebhookMaxInFlight, InFlightCeiling: DefaultWebhookMaxInFlightCeiling,
		PerWindow: DefaultWebhookMaxPerWindow, PerWindowCeiling: DefaultWebhookMaxPerWindowCeiling,
		InFlightPerProject: DefaultWebhookMaxPerProject,
		WaitingApproval:    DefaultWebhookMaxWaiting, WaitingCeiling: DefaultWebhookMaxWaitingCeiling,
	}
}

// WebhookLimitsFromValues is the overlay of SectionApprovals. A value of the
// wrong type keeps the default, a value out of range is clamped, and a default
// above its ceiling is lowered to it.
func WebhookLimitsFromValues(values Values) WebhookLimits {
	limits := DefaultWebhookLimits()
	limits.InFlightCeiling = int(wholeInRange(values, KeyWebhookMaxInFlightCeiling,
		DefaultWebhookMaxInFlightCeiling, MinWebhookLimit, MaxWebhookInFlightBound))
	limits.InFlight = min(int(wholeInRange(values, KeyWebhookMaxInFlight,
		DefaultWebhookMaxInFlight, MinWebhookLimit, MaxWebhookInFlightBound)), limits.InFlightCeiling)
	limits.PerWindowCeiling = int(wholeInRange(values, KeyWebhookMaxPerWindowCeiling,
		DefaultWebhookMaxPerWindowCeiling, MinWebhookLimit, MaxWebhookPerWindowBound))
	limits.PerWindow = min(int(wholeInRange(values, KeyWebhookMaxPerWindow,
		DefaultWebhookMaxPerWindow, MinWebhookLimit, MaxWebhookPerWindowBound)), limits.PerWindowCeiling)
	limits.InFlightPerProject = int(wholeInRange(values, KeyWebhookMaxInFlightPerProject,
		DefaultWebhookMaxPerProject, MinWebhookLimit, MaxWebhookPerProjectBound))
	limits.WaitingCeiling = int(wholeInRange(values, KeyWebhookMaxWaitingApprovalCeiling,
		DefaultWebhookMaxWaitingCeiling, MinWebhookLimit, MaxWebhookWaitingBound))
	limits.WaitingApproval = min(int(wholeInRange(values, KeyWebhookMaxWaitingApproval,
		DefaultWebhookMaxWaiting, MinWebhookLimit, MaxWebhookWaitingBound)), limits.WaitingCeiling)
	return limits
}

// LoadWebhookLimits reads the webhook limits. A database without the table
// never saved them and answers the defaults.
func LoadWebhookLimits(ctx context.Context, pool *pgxpool.Pool) (WebhookLimits, error) {
	values, err := Load(ctx, pool, SectionApprovals)
	if UndefinedTable(err) {
		return DefaultWebhookLimits(), nil
	}
	if err != nil {
		return DefaultWebhookLimits(), err
	}
	return WebhookLimitsFromValues(values), nil
}

// WebhookOverrides are the limits one webhook sets for itself. A nil field
// takes the platform default.
type WebhookOverrides struct {
	InFlight, PerWindow, WaitingApproval *int
}

// Effective is the limits a webhook runs under: its own value when it has
// one, else the platform default, and never more than the ceiling.
func (l WebhookLimits) Effective(own WebhookOverrides) WebhookLimits {
	pick := func(override *int, fallback, ceiling int) int {
		if override != nil {
			return min(max(*override, MinWebhookLimit), ceiling)
		}
		return min(fallback, ceiling)
	}
	l.InFlight = pick(own.InFlight, l.InFlight, l.InFlightCeiling)
	l.PerWindow = pick(own.PerWindow, l.PerWindow, l.PerWindowCeiling)
	l.WaitingApproval = pick(own.WaitingApproval, l.WaitingApproval, l.WaitingCeiling)
	return l
}
