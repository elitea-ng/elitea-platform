package platformconfig

import (
	"context"
	"math"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// SectionDelegation is the platform's delegation policy (ADR-0044 decision 3,
// #1501). When an agent calls a saved agent or pipeline, a pipeline node runs
// one, or an agent starts a sub-agent, the callee runs with the intersection
// of its own grants and its caller's, and no deeper than max_depth. The admin
// Configuration page writes it; Main reads it (through a per-replica cache)
// every time it prepares an agent execution command and puts it in the signed
// command (WorkerCommandV1.delegation_policy).
const SectionDelegation = "delegation"

// Field keys of SectionDelegation.
const (
	KeyDelegationMaxDepth = "max_depth"
	KeyDelegationMode     = "mode"
	// KeyDelegationPrincipalBound is the run principal bound switch
	// (ADR-0044 Amendment 1, #2157): every delegated agent is limited to
	// what the acting user, or the mandate and project, may use. ON by
	// default since the delegation migration (epic #2156, S6) shipped: the
	// bound only ever narrows, and the ADR says it always applies. A saved
	// false turns it off (an escape hatch for the rollout window); report
	// mode never does.
	KeyDelegationPrincipalBound = "principal_bound"
	// KeyDelegationRequireSecondApprover requires a person other than the
	// proposer to approve a delegation grant outside the governed profile
	// (ADR-0039 Amendment 2, A2.9; issue 4134). Off by default: an editor of
	// the calling agent may approve their own grant, as before. The governed
	// profile always requires a second approver, whatever this says.
	KeyDelegationRequireSecondApprover = "require_second_approver"
)

// Bounds of KeyDelegationMaxDepth: the worker's DelegationPolicy bounds.
const (
	DefaultDelegationMaxDepth = 4
	MinDelegationMaxDepth     = 1
	MaxDelegationMaxDepth     = 16
)

// DelegationMode is how a missing grant is treated.
type DelegationMode string

const (
	// DelegationEnforce refuses the delegation (DELEGATION_GRANT_MISSING).
	DelegationEnforce DelegationMode = "enforce"
	// DelegationReport records the missing grant on the delegation step and
	// lets the callee run. The depth is enforced in both modes. A governed
	// run (the credential governance profile) is always enforce.
	DelegationReport DelegationMode = "report"
)

// DelegationSettings is the section.
type DelegationSettings struct {
	MaxDepth int            `json:"max_depth"`
	Mode     DelegationMode `json:"mode"`
	// PrincipalBound is the principal bound switch: true (the default)
	// bounds every delegated agent by what the run's principal may use. Only
	// an explicit saved false turns it off.
	PrincipalBound bool `json:"principal_bound"`
	// RequireSecondApprover is the setting of KeyDelegationRequireSecondApprover.
	// Only an explicit saved true turns it on.
	RequireSecondApprover bool `json:"require_second_approver"`
	// Stored reports that the section has a stored value: an administrator
	// saved it. Only then does Main send the policy (WorkerCommandV1 field
	// 67) and a child's data classes. The chart rolls Main out before the
	// workers, and a worker from an earlier release rejects both, so a
	// deployment that never saved the section sends neither; the new worker
	// then applies its compiled-in defaults (enforce, depth 4, no data class
	// narrowing). An administrator saves the section once every worker runs
	// the release.
	Stored bool `json:"-"`
}

// DefaultDelegationSettings is a deployment that never saved the section:
// enforce, depth 4, and the principal bound on (ADR-0044 Amendment 1, A1.3:
// an installation with no saved mode stays enforce).
func DefaultDelegationSettings() DelegationSettings {
	return DelegationSettings{MaxDepth: DefaultDelegationMaxDepth, Mode: DelegationEnforce, PrincipalBound: true}
}

// DelegationReportWindowDays is the recommended length of the migration
// window in which an administrator keeps the mode at report while the owners
// of the calling agents review their pending delegations (A1.3).
const DelegationReportWindowDays = 14

// DelegationSettingsFromValues is the overlay. A depth out of range is
// clamped into range and an unreadable one is the smallest depth; an unknown
// mode is enforce. A hand-written row can tighten the policy and never
// silently loosen it.
func DelegationSettingsFromValues(values Values) DelegationSettings {
	settings := DefaultDelegationSettings()
	// Stored counts the keys the worker's policy is made of. The second
	// approver setting is Main's own: saving it alone sends the worker no
	// policy it would reject (an older worker rejects a policy field it does
	// not know).
	for _, key := range []string{KeyDelegationMaxDepth, KeyDelegationMode, KeyDelegationPrincipalBound} {
		if _, present := values[key]; present {
			settings.Stored = true
		}
	}
	if on, isBool := values[KeyDelegationRequireSecondApprover].(bool); isBool && on {
		settings.RequireSecondApprover = true
	}
	if raw, present := values[KeyDelegationMaxDepth]; present {
		number, ok := raw.(float64)
		switch {
		case !ok || math.IsNaN(number):
			settings.MaxDepth = MinDelegationMaxDepth
		case number < MinDelegationMaxDepth:
			settings.MaxDepth = MinDelegationMaxDepth
		case number > MaxDelegationMaxDepth:
			settings.MaxDepth = MaxDelegationMaxDepth
		default:
			settings.MaxDepth = int(math.Trunc(number))
		}
	}
	if raw, present := values[KeyDelegationMode]; present {
		mode, _ := raw.(string)
		if DelegationMode(strings.TrimSpace(mode)) == DelegationReport {
			settings.Mode = DelegationReport
		}
	}
	// Only an explicit false turns the bound off: an unreadable value keeps
	// it on, so a hand-written row can tighten the policy and never silently
	// loosen it.
	if on, isBool := values[KeyDelegationPrincipalBound].(bool); isBool && !on {
		settings.PrincipalBound = false
	}
	return settings
}

// ValidDelegationMaxDepth reports whether a saved value is a whole number
// from MinDelegationMaxDepth to MaxDelegationMaxDepth. JSON numbers arrive as
// float64.
func ValidDelegationMaxDepth(raw any) bool {
	number, ok := raw.(float64)
	return ok && !math.IsNaN(number) && number == math.Trunc(number) &&
		number >= MinDelegationMaxDepth && number <= MaxDelegationMaxDepth
}

// LoadDelegationSettings reads the section. A database without the table
// never saved it and answers the defaults.
func LoadDelegationSettings(ctx context.Context, pool *pgxpool.Pool) (DelegationSettings, error) {
	values, err := Load(ctx, pool, SectionDelegation)
	if UndefinedTable(err) {
		return DefaultDelegationSettings(), nil
	}
	if err != nil {
		return DefaultDelegationSettings(), err
	}
	return DelegationSettingsFromValues(values), nil
}
