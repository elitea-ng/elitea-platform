package externalwait

import (
	"math"
	"strings"
	"time"
)

// Limits of the administrator's settings (A1.5, owner decision 2026-12-18).
const (
	DefaultMaxMinutes          = 360
	DefaultDefaultMinutes      = 180
	DefaultMaxParkedPerProject = 25
	MinBoundMinutes            = 1
	MaxBoundMinutes            = 2880
	MinParkedPerProject        = 1
	MaxParkedPerProjectBound   = 1000
)

// The two limits on a request to poll now: Check now is once a minute per
// wait (A1.8), and the optional webhook moves a target's next poll to now at
// most once per 30 seconds (A1.7).
const (
	CheckNowInterval = time.Minute
	RecheckInterval  = 30 * time.Second
)

// Settings are the approvals-section keys of A1.5, already bounded by
// platformconfig.
type Settings struct {
	Enabled             bool
	MaxMinutes          int
	DefaultMinutes      int
	MaxParkedPerProject int
	WebhookRecheck      bool
}

// DefaultSettings are the owner's defaults: on, 6 h maximum, 3 h default, 25
// parked runs per project, no webhook accelerator.
func DefaultSettings() Settings {
	return Settings{Enabled: true, MaxMinutes: DefaultMaxMinutes, DefaultMinutes: DefaultDefaultMinutes,
		MaxParkedPerProject: DefaultMaxParkedPerProject}
}

// Timeout is the wait's length in minutes, and whether the tool's own
// timeout_minutes was lowered to the administrator's maximum (the result says
// so). The default never exceeds the maximum.
func (s Settings) Timeout(spec Spec) (minutes int, lowered bool) {
	maximum := s.MaxMinutes
	if maximum < MinBoundMinutes || maximum > MaxBoundMinutes {
		maximum = DefaultMaxMinutes
	}
	if spec.TimeoutMinutes > 0 {
		if spec.TimeoutMinutes > maximum {
			return maximum, true
		}
		return spec.TimeoutMinutes, false
	}
	def := s.DefaultMinutes
	if def < MinBoundMinutes {
		def = DefaultDefaultMinutes
	}
	return min(def, maximum), false
}

// WaitUntil is the deadline of a wait admitted at now: the timeout, but
// never later than the chain's deadline (A1.2). chainDeadline zero means the
// run has no chain. ok is false when the chain's deadline has already passed.
func WaitUntil(now time.Time, minutes int, chainDeadline time.Time) (time.Time, bool) {
	until := now.Add(time.Duration(minutes) * time.Minute)
	if !chainDeadline.IsZero() {
		if !chainDeadline.After(now) {
			return time.Time{}, false
		}
		if chainDeadline.Before(until) {
			until = chainDeadline
		}
	}
	return until, true
}

// The poll schedule (A1.4): after the poll at admission, polls come 1, 2 and
// 5 minutes after admission, then every 5 minutes (10, 15, ...); each
// interval has ±20% jitter. Network errors and 5xx back off to at most 15
// minutes between polls.
var pollSchedule = []time.Duration{time.Minute, time.Minute, 3 * time.Minute}

const (
	// SteadyInterval is the interval after the first three polls.
	SteadyInterval = 5 * time.Minute
	// MaxTransientBackoff bounds the backoff after network errors and 5xx.
	MaxTransientBackoff = 15 * time.Minute
	// Jitter is the ± fraction applied to every interval.
	Jitter = 0.20
	// ErrorStreakLimit ends a wait after the same 401, 403 or 404 this many
	// times in a row.
	ErrorStreakLimit = 3
)

// Jittered applies ±Jitter to d. unit is a uniform draw in [0, 1); tests pass
// a fixed value. The result is never below one second.
func Jittered(d time.Duration, unit float64) time.Duration {
	if unit < 0 || unit >= 1 || math.IsNaN(unit) {
		unit = 0.5
	}
	factor := 1 - Jitter + 2*Jitter*unit
	jittered := time.Duration(float64(d) * factor)
	if jittered < time.Second {
		return time.Second
	}
	return jittered
}

// NextInterval is the gap, before jitter, between the target's pollCount-th
// poll and the next one: pollCount 0 is the poll at admission, so the
// intervals 1, 1, 3, 5, 5 ... minutes put the polls at 1, 2, 5, 10, 15 ...
// minutes after admission.
func NextInterval(pollCount int) time.Duration {
	if pollCount >= 0 && pollCount < len(pollSchedule) {
		return pollSchedule[pollCount]
	}
	return SteadyInterval
}

// TransientInterval is the backoff after streak network errors or 5xx in a
// row (1-based): 2, 4, 8, then 15 minutes, before jitter; the jittered value
// is capped at MaxTransientBackoff.
func TransientInterval(streak int) time.Duration {
	if streak < 1 {
		streak = 1
	}
	d := time.Minute << min(streak, 4)
	return min(d, MaxTransientBackoff)
}

// CapTransient applies the 15-minute ceiling after jitter.
func CapTransient(d time.Duration) time.Duration { return min(d, MaxTransientBackoff) }

// Rate budget (A1.4): the poller uses at most PollShare of a credential's
// hourly limit and polls nothing with it while less than ReserveShare of the
// limit remains, so the agents' own calls keep the rest.
const (
	PollShare    = 0.10
	ReserveShare = 0.20
	// UnknownLimit is the hourly limit assumed before GitHub has answered.
	UnknownLimit = 5000
	BudgetWindow = time.Hour
)

// Budget is one credential's rate state (external_condition_rate_budgets).
type Budget struct {
	WindowStartedAt time.Time
	WindowResetAt   time.Time
	Limit           int
	Remaining       int
	PollsUsed       int
	BlockedUntil    time.Time
	// Known is false before the first answer with rate-limit headers.
	Known bool
}

// Admit reports whether one poll with this credential may run at now, and
// otherwise when to try again. A rate limit only delays a wait, never fails
// one.
func (b Budget) Admit(now time.Time) (bool, time.Time) {
	if !b.BlockedUntil.IsZero() && now.Before(b.BlockedUntil) {
		return false, b.BlockedUntil
	}
	limit := b.Limit
	if limit <= 0 {
		limit = UnknownLimit
	}
	windowOpen := !b.WindowStartedAt.IsZero() && now.Before(b.WindowStartedAt.Add(BudgetWindow))
	if windowOpen {
		share := int(math.Floor(float64(limit) * PollShare))
		if share < 1 {
			share = 1
		}
		if b.PollsUsed >= share {
			return false, b.WindowStartedAt.Add(BudgetWindow)
		}
	}
	if b.Known && !b.WindowResetAt.IsZero() && now.Before(b.WindowResetAt) &&
		float64(b.Remaining) < float64(limit)*ReserveShare {
		return false, b.WindowResetAt
	}
	return true, time.Time{}
}

// Blocked reports a rate-limit or abuse block still in force and when it
// ends. Check now respects it and nothing else of the budget (A1.8): a person
// is not held to the poller's share, but a rate-limited credential still
// waits.
func (b Budget) Blocked(now time.Time) (bool, time.Time) {
	if !b.BlockedUntil.IsZero() && now.Before(b.BlockedUntil) {
		return true, b.BlockedUntil
	}
	return false, time.Time{}
}

// Charge records one poll at now (a new hour window starts when the last
// one is over).
func (b Budget) Charge(now time.Time) Budget {
	if b.WindowStartedAt.IsZero() || !now.Before(b.WindowStartedAt.Add(BudgetWindow)) {
		b.WindowStartedAt, b.PollsUsed = now, 0
	}
	b.PollsUsed++
	return b
}

// Observe records GitHub's rate-limit headers from one answer.
func (b Budget) Observe(limit, remaining int, reset time.Time) Budget {
	if limit > 0 {
		b.Limit, b.Remaining, b.Known = limit, max(remaining, 0), true
		if !reset.IsZero() {
			b.WindowResetAt = reset
		}
	}
	return b
}

// Block holds every poll with this credential until until (a 403 or 429
// primary or secondary limit: Retry-After or the reset, plus jitter).
func (b Budget) Block(until time.Time) Budget {
	if until.After(b.BlockedUntil) {
		b.BlockedUntil = until
	}
	return b
}

// runKeyMarker separates a governed target's own run from the credential in
// its key.
const runKeyMarker = ":run:"

// BudgetKey is the key of the hourly rate share a target draws on: the
// credential's key without the run. A governed target is keyed by its run
// too (A1.6: a governed target is never shared), but GitHub's hourly limit
// belongs to the credential, so every run that uses one credential reads and
// charges the same budget.
func BudgetKey(credentialKey string) string {
	key, _, _ := strings.Cut(credentialKey, runKeyMarker)
	return key
}
