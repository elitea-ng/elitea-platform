// Package retention is the retention policy per data class and the legal hold
// of ADR-0042 decision 4 (issue #1495).
//
// A PLATFORM policy per data class sets the bounds: MinAgeDays is the shortest
// maximum a project override may choose, MaxAgeDays is the platform's maximum
// age and the ceiling of every override (nil = keep forever). A PROJECT
// override sets only its own MaxAgeDays, inside those bounds, and only for a
// class whose platform row allows overrides.
//
// The rules spanning two rows live here, not in a database CHECK: the
// elitea_runtime.retention_policy table (shared 0195) holds what one row can
// state on its own.
//
// What enforces each class:
//
//   - conversation: elitea-main's conversation retention routine
//     (internal/application/conversationretention), by last message time.
//   - attachment: no separate sweep. Attachments are deleted with their
//     conversation. A non-null attachment maximum is refused until a sweep
//     enforces it, so the admin page cannot show a limit nothing applies.
//   - gateway_request_log: the LLM gateway's hourly prune reads the platform
//     row (services/elitea-llm-gateway/internal/requestlog).
//   - admin_audit, security_audit: elitea-scheduler's audit sweepers, once an
//     administrator has saved the row.
//   - step_content, step_record: elitea-main's step retention routines
//     (internal/application/runevidence): main.step_content_retention
//     expires and deletes stored step content by its recorded time;
//     main.step_record_retention deletes whole runs by their last step.
//   - security_signal: the security signal ledger, its windows, references and
//     rule counters (ADR-0058 decision 7). Nothing enforces a maximum yet: the
//     epoch sweeper is E0.7a2 (#2631), which marks the class enforced. Until
//     then a non-null maximum is refused, so the page never shows a limit
//     nothing applies.
package retention

import (
	"errors"
	"fmt"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// DataClass names one kind of retained data.
type DataClass string

// The data classes. The order of Classes is the admin page's order.
const (
	ClassConversation      DataClass = "conversation"
	ClassAttachment        DataClass = "attachment"
	ClassStepContent       DataClass = "step_content"
	ClassStepRecord        DataClass = "step_record"
	ClassGatewayRequestLog DataClass = "gateway_request_log"
	ClassAdminAudit        DataClass = "admin_audit"
	ClassSecurityAudit     DataClass = "security_audit"
	ClassSecuritySignal    DataClass = "security_signal"
	// ClassMonitoringEvidence is the masked rationale and the references of a
	// monitoring run of real chat turns (ADR-0040 Amendment 1, A1.7).
	ClassMonitoringEvidence DataClass = "monitoring_evidence"
)

// Classes are the data classes a policy can be stored for.
var Classes = []DataClass{
	ClassConversation, ClassAttachment, ClassStepContent, ClassStepRecord,
	ClassGatewayRequestLog, ClassAdminAudit, ClassSecurityAudit, ClassSecuritySignal,
	ClassMonitoringEvidence,
}

// MaxAgeCeilingDays bounds every age at 100 years: a larger number is a typo,
// and it would overflow nothing but would read as "forever" while not being
// NULL.
const MaxAgeCeilingDays = 36500

// classRules is what each class allows beyond the common bounds.
type classRules struct {
	// floorDays is the shortest maximum the enforcing sweeper accepts. Below
	// it the sweeper refuses (the audit sweepers' own floors).
	floorDays int
	// forever reports whether a NULL maximum (keep forever) is allowed.
	forever bool
	// overridable reports whether a project override may exist at all.
	overridable bool
	// enforced reports whether anything enforces a maximum yet.
	enforced bool
}

var rules = map[DataClass]classRules{
	ClassConversation: {floorDays: 1, forever: true, overridable: true, enforced: true},
	ClassAttachment:   {floorDays: 1, forever: true, overridable: false, enforced: false},
	ClassStepContent:  {floorDays: 1, forever: true, overridable: true, enforced: true},
	// A step record is evidence: its floor is the admin audit's.
	ClassStepRecord:        {floorDays: 7, forever: true, overridable: true, enforced: true},
	ClassGatewayRequestLog: {floorDays: 1, forever: false, overridable: false, enforced: true},
	ClassAdminAudit:        {floorDays: 7, forever: true, overridable: false, enforced: true},
	ClassSecurityAudit:     {floorDays: 1, forever: true, overridable: false, enforced: true},
	// ADR-0058: bounds 30 days to keep forever, a platform class only. The
	// elitea-scheduler epoch sweeper (E0.7a2, #2631) deletes whole closed
	// epochs whose newest row is older than the maximum.
	ClassSecuritySignal: {floorDays: 30, forever: true, overridable: false, enforced: true},
	// ADR-0040 A1.7: 180 days by default, a project may only shorten it.
	ClassMonitoringEvidence: {floorDays: 1, forever: false, overridable: true, enforced: true},
}

// Validation errors. ErrInvalid wraps every refusal so a handler can map the
// family to 400 with one check.
var (
	ErrInvalid        = errors.New("invalid retention policy")
	ErrUnknownClass   = fmt.Errorf("%w: unknown data class", ErrInvalid)
	ErrOutOfBounds    = fmt.Errorf("%w: outside the platform bounds", ErrInvalid)
	ErrNoOverride     = fmt.Errorf("%w: this data class takes no project override", ErrInvalid)
	ErrNotEnforced    = fmt.Errorf("%w: no sweep enforces a maximum for this data class yet", ErrInvalid)
	ErrForeverRefused = fmt.Errorf("%w: this data class must have a maximum age", ErrInvalid)
)

// Policy is one row of elitea_runtime.retention_policy.
type Policy struct {
	Class                DataClass
	ProjectID            *objectids.ProjectID // nil on the platform row
	MinAgeDays           int
	MaxAgeDays           *int // nil = keep forever
	AllowProjectOverride bool
	UpdatedBy            *objectids.UserID // nil = seeded, never edited
	UpdatedAt            time.Time
}

// Known reports whether class can carry a stored policy today.
func Known(class DataClass) bool {
	_, ok := rules[class]
	return ok
}

// Overridable reports whether class takes project overrides at all.
func Overridable(class DataClass) bool { return rules[class].overridable }

// FloorDays is the shortest maximum class accepts.
func FloorDays(class DataClass) int { return rules[class].floorDays }

// ValidatePlatform checks a platform row before it is stored.
func ValidatePlatform(p Policy) error {
	r, ok := rules[p.Class]
	if !ok {
		return fmt.Errorf("%w: %q", ErrUnknownClass, p.Class)
	}
	if p.ProjectID != nil {
		return fmt.Errorf("%w: a platform policy has no project", ErrInvalid)
	}
	if p.MinAgeDays < 0 || p.MinAgeDays > MaxAgeCeilingDays {
		return fmt.Errorf("%w: min_age_days must be between 0 and %d", ErrInvalid, MaxAgeCeilingDays)
	}
	if p.AllowProjectOverride && !r.overridable {
		return fmt.Errorf("%w: %s", ErrNoOverride, p.Class)
	}
	if p.MaxAgeDays == nil {
		if !r.forever {
			return fmt.Errorf("%w: %s", ErrForeverRefused, p.Class)
		}
		return nil
	}
	if !r.enforced {
		if p.Class == ClassAttachment {
			return fmt.Errorf("%w: %s (attachments are deleted with their conversation)", ErrNotEnforced, p.Class)
		}
		return fmt.Errorf("%w: %s", ErrNotEnforced, p.Class)
	}
	maxDays := *p.MaxAgeDays
	if maxDays < r.floorDays || maxDays > MaxAgeCeilingDays {
		return fmt.Errorf("%w: max_age_days for %s must be between %d and %d",
			ErrInvalid, p.Class, r.floorDays, MaxAgeCeilingDays)
	}
	if maxDays < p.MinAgeDays {
		return fmt.Errorf("%w: max_age_days is below min_age_days", ErrInvalid)
	}
	return nil
}

// ValidateOverride checks a project override against its platform row.
// override.MaxAgeDays nil means "keep forever", which only fits a platform
// row that also keeps forever.
func ValidateOverride(platform, override Policy) error {
	r, ok := rules[override.Class]
	if !ok {
		return fmt.Errorf("%w: %q", ErrUnknownClass, override.Class)
	}
	if override.ProjectID == nil || !override.ProjectID.Valid() {
		return fmt.Errorf("%w: a project override needs a project", ErrInvalid)
	}
	if platform.Class != override.Class || platform.ProjectID != nil {
		return fmt.Errorf("%w: override checked against the wrong platform row", ErrInvalid)
	}
	if !r.overridable || !platform.AllowProjectOverride {
		return fmt.Errorf("%w: %s", ErrNoOverride, override.Class)
	}
	if override.MaxAgeDays == nil {
		if platform.MaxAgeDays != nil {
			return fmt.Errorf("%w: keep forever exceeds the platform maximum of %d days",
				ErrOutOfBounds, *platform.MaxAgeDays)
		}
		return nil
	}
	maxDays := *override.MaxAgeDays
	floor := max(platform.MinAgeDays, r.floorDays)
	if maxDays < floor {
		return fmt.Errorf("%w: %d days is below the platform minimum of %d", ErrOutOfBounds, maxDays, floor)
	}
	if platform.MaxAgeDays != nil && maxDays > *platform.MaxAgeDays {
		return fmt.Errorf("%w: %d days exceeds the platform maximum of %d", ErrOutOfBounds, maxDays, *platform.MaxAgeDays)
	}
	if maxDays > MaxAgeCeilingDays {
		return fmt.Errorf("%w: max_age_days must be at most %d", ErrInvalid, MaxAgeCeilingDays)
	}
	return nil
}

// Effective is the maximum age that applies to one project: the override when
// one is stored and still inside the platform bounds, else the platform's.
// nil means keep forever.
//
// An override that a later platform edit left outside the bounds is CLAMPED
// to them here rather than trusted: the platform administrator's latest word
// wins, so tightening the platform maximum takes effect for every project
// without editing each override.
func Effective(platform Policy, override *Policy) *int {
	if override == nil || !platform.AllowProjectOverride || !Overridable(platform.Class) {
		return platform.MaxAgeDays
	}
	if override.MaxAgeDays == nil {
		return platform.MaxAgeDays
	}
	days := *override.MaxAgeDays
	floor := max(platform.MinAgeDays, FloorDays(platform.Class))
	if days < floor {
		days = floor
	}
	if platform.MaxAgeDays != nil && days > *platform.MaxAgeDays {
		days = *platform.MaxAgeDays
	}
	return &days
}

// Bounds are what a retention write moves: the minimum and the maximum that
// apply. A nil MaxAgeDays keeps data forever. OverridesApply is set on a
// platform policy whose project overrides take effect: turning it on lets a
// stored override below the platform maximum delete sooner.
type Bounds struct {
	MinAgeDays     int
	MaxAgeDays     *int
	OverridesApply bool
}

// WriteCheck is called by a store with the bounds before and after a write,
// read under the write's own locks, before the write. An error refuses the
// write and is returned by the store as it is. A nil WriteCheck checks
// nothing. The handler classifies with it (ADR-0059 R1.2b: a token may
// lengthen a policy, not shorten it).
type WriteCheck func(before, after Bounds) error

// Run calls the check, when there is one.
func (c WriteCheck) Run(before, after Bounds) error {
	if c == nil {
		return nil
	}
	return c(before, after)
}

// PlatformChange is the move of a platform policy save: the stored row
// (nil when the class has none yet, which keeps data forever with no
// minimum) to the new row.
func PlatformChange(stored *Policy, next Policy) (before, after Bounds) {
	if stored != nil {
		before = Bounds{MinAgeDays: stored.MinAgeDays, MaxAgeDays: stored.MaxAgeDays,
			OverridesApply: overridesApply(*stored)}
	}
	return before, Bounds{MinAgeDays: next.MinAgeDays, MaxAgeDays: next.MaxAgeDays,
		OverridesApply: overridesApply(next)}
}

// overridesApply reports whether a platform policy lets project overrides
// take effect.
func overridesApply(p Policy) bool { return p.AllowProjectOverride && Overridable(p.Class) }

// OverrideChange is the move of a project override save: the maximum that
// applies to the project with the stored override (nil for none) to the
// maximum with the new one. The platform minimum applies on both sides.
func OverrideChange(platform Policy, stored *Policy, next Policy) (before, after Bounds) {
	return Bounds{MinAgeDays: platform.MinAgeDays, MaxAgeDays: Effective(platform, stored)},
		Bounds{MinAgeDays: platform.MinAgeDays, MaxAgeDays: Effective(platform, &next)}
}

// OverrideDelete is the move of an override delete: the maximum the override
// gives the project to the platform maximum it falls back to. Effective caps
// an override at the platform maximum, so a delete never shortens.
func OverrideDelete(platform Policy, stored Policy) (before, after Bounds) {
	return Bounds{MinAgeDays: platform.MinAgeDays, MaxAgeDays: Effective(platform, &stored)},
		Bounds{MinAgeDays: platform.MinAgeDays, MaxAgeDays: platform.MaxAgeDays}
}

// HoldScope is what a legal hold covers.
type HoldScope string

// The hold scopes.
const (
	HoldProject HoldScope = "project"
	HoldAgent   HoldScope = "agent"
	HoldUser    HoldScope = "user"
)

// Hold is one row of elitea_runtime.legal_holds.
type Hold struct {
	ID        int64
	Scope     HoldScope
	ProjectID *objectids.ProjectID
	AgentID   *objectids.ApplicationID
	// ProjectNumber and AgentNumber are the numbers a hold made before the switch
	// had (ADR-0068, decision 10). They stay beside the GUID as part of the
	// evidence: the retention jobs compare them with the older audit rows, which
	// name their project and agent by number. A hold made after the switch has
	// none, and no code sets them on a new hold.
	ProjectNumber *int64
	AgentNumber   *int64
	UserID        *objectids.UserID
	Reason        string
	CreatedBy     objectids.UserID
	CreatedAt     time.Time
	ReleasedBy    *objectids.UserID
	ReleasedAt    *time.Time
	ReleaseReason *string
}

// Active reports whether the hold still suspends deletion.
func (h Hold) Active() bool { return h.ReleasedAt == nil }

// positive reports whether an optional id is set and greater than zero.
func positive[T ~int64](v *T) bool { return v != nil && *v > 0 }

// ValidateHold checks a new hold before it is stored.
func ValidateHold(h Hold) error {
	if len(h.Reason) == 0 || len(h.Reason) > 2000 {
		return fmt.Errorf("%w: a hold needs a reason of 1 to 2000 characters", ErrInvalid)
	}
	// A project or an agent is named by its GUID, not by none. The nil GUID is
	// no object.
	named := func(set, valid bool) (bool, bool) { return set, !set || valid }
	project, projectOK := named(h.ProjectID != nil, h.ProjectID != nil && h.ProjectID.Valid())
	agent, agentOK := named(h.AgentID != nil, h.AgentID != nil && h.AgentID.Valid())
	switch h.Scope {
	case HoldProject:
		if !project || !projectOK || agent || h.UserID != nil {
			return fmt.Errorf("%w: a project hold names project_id only", ErrInvalid)
		}
	case HoldAgent:
		if !project || !projectOK || !agent || !agentOK || h.UserID != nil {
			return fmt.Errorf("%w: an agent hold names project_id and agent_id", ErrInvalid)
		}
	case HoldUser:
		if !positive(h.UserID) || project || agent {
			return fmt.Errorf("%w: a user hold names user_id only", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: hold scope must be project, agent or user", ErrInvalid)
	}
	return nil
}
