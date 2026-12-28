// Package plans is the plan store of agentic administration (ADR-0064 section
// 5 "Plan, then apply", "Rate limits" and "Plan retention"; section 11
// "Partial applies"; story M1.1, issue 3820).
//
// Every change an agent prepares for an administrator is a plan first, and is
// applied once. The admin handlers own their transactions and some call
// outside systems, so a plan is a SEQUENCE of steps, not one transaction. The
// store makes that safe in five ways, and each is enforced by the database,
// not by a read followed by a write:
//
//   - One apply at a time: a lease on the plan row. A lease that ran out (a
//     crash, a lost connection) is taken over by the next apply.
//   - No step twice: a step writes a `started` receipt under the lease before
//     it runs (the primary key admits one per step), and finishes it after.
//     The next apply skips a step with a `committed` receipt. A `started`
//     receipt that nobody finished is an outcome nobody knows: the step ran,
//     or did not, and the receipt that would say which was not written. The
//     plan then stops as `partially_applied` and the step does not run
//     again. This is the safe choice: at most once. A person who finds the
//     change missing makes a new plan from the current state.
//   - No rights that are gone: the hash of the person's standing set and of
//     the OAuth grant, recorded with the plan, is recomputed at show, at
//     apply and before each step. A difference expires the plan. The state
//     hash of each step is checked the same way against the live state.
//   - Bounded: 20 open plans per person and 500 per deployment, 30 plans and
//     10 applies per hour per person and client, counted on the plan table
//     under a transaction lock, so two servers share one count.
//   - Nothing secret at rest: the inputs of a plan live in their own table and
//     are deleted when the plan is applied, fails, expires or is discarded.
//     What stays is a redacted record (steps, entries, dangers, redacted diff,
//     fingerprints, receipts, outcome). A diff never holds the value of a
//     field marked secret, and an error of a step is never stored: only a
//     registered code.
package plans

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/planexpiry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// State is where a plan is in its life.
type State string

// The states of a plan. `pending_slots` is a plan that waits for a value that
// only its person can enter (story M1.4); the others are as the ADR names
// them.
const (
	StatePendingSlots     State = "pending_slots"
	StateReady            State = "ready"
	StateApplying         State = "applying"
	StateApplied          State = "applied"
	StatePartiallyApplied State = "partially_applied"
	StateFailed           State = "failed"
	StateDiscarded        State = "discarded"
	StateExpired          State = "expired"
)

// Open reports whether the plan can still be applied or discarded.
func (s State) Open() bool {
	return s == StatePendingSlots || s == StateReady || s == StateApplying
}

// Level is the confirmation a plan needs (ADR-0064 section 5, "Confirmation"):
// the highest danger of its steps, raised by the access and outside-endpoint
// rule.
type Level string

// The levels.
const (
	// LevelNone: the plan applies after it is made, behind the client's own
	// prompt.
	LevelNone Level = "none"
	// LevelAccess: a step grants access or adds an outside endpoint. Confirmed
	// on the plan page of Main, whatever its danger.
	LevelAccess Level = "access"
	// LevelDangerous: confirmed in the client, or in the console.
	LevelDangerous Level = "dangerous"
	// LevelCritical: approved in the console (M1) or, from M3, in the client
	// after a fresh sign-in.
	LevelCritical Level = "critical"
)

// The lifetimes. A plan lives 30 minutes before it is applied; a lease lasts a
// minute and is renewed while a step runs.
const (
	TTL      = 30 * time.Minute
	LeaseTTL = time.Minute
	// StuckAfter is how long after its lease ran out an applying plan that no
	// apply took over is closed: the person retries within the confirmation, or
	// not at all.
	StuckAfter = TTL
)

// The limits that are not settings. The plan tools are the only writers, so a
// plan holds a bounded number of steps.
const (
	MaxSteps       = 50
	maxSummaryLen  = 2000
	maxTargetLen   = 200
	maxDiffEntries = 500
)

// The closed words of an outcome code that are not registered fault codes.
const (
	CodePlanExpired       = "plan_expired"
	CodeDiscarded         = "discarded"
	CodeKillSwitch        = "agentic_administration_off"
	CodeApplyInterrupted  = "apply_interrupted"
	CodeStaleStandingSet  = "standing_set_changed"
	CodeStaleGrant        = "grant_changed"
	CodeStaleState        = "state_changed"
	CodeWritesSwitchedOff = "writes_switched_off"
	// CodePersonSuspended closes the open plans of a person whose account was
	// suspended or removed.
	CodePersonSuspended = planexpiry.PersonSuspended
)

// EntryRef names one action-table entry: "METHOD pattern [name]".
type EntryRef struct {
	Method  string `json:"method"`
	Pattern string `json:"pattern"`
	Name    string `json:"name,omitempty"`
}

// Key is the entry's key in the action table.
func (e EntryRef) Key() string {
	if e.Name == "" {
		return e.Method + " " + e.Pattern
	}
	return e.Method + " " + e.Pattern + " " + e.Name
}

// StepInfo is what the redacted record says of a step. It holds no input.
type StepInfo struct {
	Index   int        `json:"index"`
	Kind    string     `json:"kind"`
	Summary string     `json:"summary"`
	Entries []EntryRef `json:"entries"`
	// Danger is the highest danger of the step's entries.
	Danger      adminaccess.Danger `json:"danger,omitempty"`
	ConsoleOnly bool               `json:"console_only,omitempty"`
	// GrantsAccess marks a step that grants a person access or adds an outside
	// endpoint (the rule of section 5, "Confirmation").
	GrantsAccess bool `json:"grants_access,omitempty"`
	// Slot is the credential slot of the step, nil for none.
	Slot *SlotInfo `json:"slot,omitempty"`
	// Permissions are the permissions of the entries, for the scopes check of
	// an apply.
	Permissions []string `json:"permissions,omitempty"`
}

// Receipt is the trace a step leaves on its plan.
type Receipt struct {
	Step   int    `json:"step"`
	Status string `json:"status"`
	// ID is what the step created or changed.
	ID string `json:"id,omitempty"`
	// AuditRef is the trace id of the step's audit row.
	AuditRef   string     `json:"audit_ref,omitempty"`
	ErrorCode  string     `json:"error_code,omitempty"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// The statuses of a receipt.
const (
	ReceiptStarted   = "started"
	ReceiptCommitted = "committed"
	ReceiptFailed    = "failed"
)

// StepOutcome is one step in the answer of an apply.
type StepOutcome struct {
	Index  int    `json:"index"`
	Kind   string `json:"kind"`
	Status string `json:"status"`
	ID     string `json:"id,omitempty"`
}

// The statuses of a StepOutcome: a receipt's, and the steps that did not run.
const (
	StepCommitted = "committed"
	StepFailed    = "failed"
	StepUnknown   = "outcome_unknown"
	StepNotRun    = "not_run"
)

// Result is what the first apply of a plan answered. A second apply of an
// `applied` plan returns it again and changes nothing.
type Result struct {
	State State         `json:"state"`
	Code  string        `json:"code,omitempty"`
	Steps []StepOutcome `json:"steps"`
}

// Plan is a plan as the store holds it. It carries no input of a step.
type Plan struct {
	ID       string
	PersonID objectids.UserID
	ClientID string
	// TokenID is the grant the plan was made under, and Scopes the scopes it
	// was granted.
	TokenID        string
	Scopes         []string
	CredentialKind string
	Tool           string
	State          State
	Level          Level
	ConsoleOnly    bool
	Summary        string
	Steps          []StepInfo
	// Diff is the redacted diff: no value of a secret field.
	Diff         json.RawMessage
	Fingerprints map[string]string
	StandingHash string
	GrantHash    string
	CreatedAt    time.Time
	ExpiresAt    time.Time
	ClosedAt     *time.Time
	Outcome      State
	OutcomeCode  string
	Result       *Result
	Receipts     []Receipt
	// ConsoleURL is the plan's page in the console.
	ConsoleURL string
	// Target, Slots, Digest and Confirmation are of an open plan only: they go with its
	// payload.
	Target Target
	// Slots are the credential slots of the steps, with whether each is filled.
	Slots []SlotState
	// Digest covers what a person confirms: the steps with their input, the
	// state they rest on, the diff and the fingerprints of the staged values.
	Digest string
	// Confirmation is the person's confirmation of this content for the plan's
	// grant, nil for none.
	Confirmation *Confirmation
	// Approval is where the approval of a critical plan is, for a ready plan
	// that a client made; nil for any other.
	Approval *ApprovalState

	leaseID       string
	leaseLive     bool
	applyAttempts int
	due           bool
}

// Target is what a plan changes, as its person names it to confirm the plan,
// and how far it reaches.
type Target struct {
	// Name is what the person types. A plan that needs a confirmation has one.
	Name string
	// People and Projects are how many the plan reaches; nil is unknown, never
	// zero.
	People, Projects *int
}

// ConfirmationMethod is where a person confirmed a plan.
type ConfirmationMethod string

// The methods. A form is answered by the client, so it counts for a dangerous
// plan only (ADR-0064 section 5, branch 4); Main's own page counts for an access
// plan too.
const (
	ConfirmedOnPage ConfirmationMethod = "page"
	ConfirmedInForm ConfirmationMethod = "form"
)

// Confirmation is a recorded confirmation.
type Confirmation struct {
	Method ConfirmationMethod
	At     time.Time
}

// NeedsConfirmation reports whether the plan waits for its person before a
// client may apply it: an access, an outside-endpoint or a dangerous plan.
func (p Plan) NeedsConfirmation() bool {
	return !p.ConsoleApply() && (p.Level == LevelAccess || p.Level == LevelDangerous)
}

// ConsoleApply reports whether only a person applies the plan, in the console:
// a critical plan, and one with a `console_only` step.
//
// A plan of the console assistant (a run credential) is applied in the console
// only: the assistant has no client to apply it from, and it never applies.
func (p Plan) ConsoleApply() bool {
	return p.ConsoleOnly || p.Level == LevelCritical || auth.CredentialKind(p.CredentialKind) == auth.CredentialKindRun
}

// The errors of the store. They are the refusals of a call; each is mapped to
// a registered code by the tool that raised the call.
var (
	// ErrNotFound: no plan of this person has the id. A plan of another person
	// answers the same.
	ErrNotFound = errors.New("plans: no such plan")
	// ErrStale: the plan ran out of time, or the person's standing set, the
	// grant or the state it rests on is no longer as it was. The plan was
	// expired.
	ErrStale = errors.New("plans: the plan is stale")
	// ErrTerminal: the plan ended and cannot be applied or discarded again.
	ErrTerminal = errors.New("plans: the plan has ended")
	// ErrApplying: another apply of the plan holds its lease.
	ErrApplying = errors.New("plans: another apply is running")
	// ErrNotReady: the plan waits for a value only its person can enter.
	ErrNotReady = errors.New("plans: the plan is not ready")
	// ErrOtherClient: the plan was made under another grant.
	ErrOtherClient = errors.New("plans: the plan was made under another grant")
	// ErrWritesDisabled: agentic administration or its writes are switched
	// off.
	ErrWritesDisabled = errors.New("plans: writes are switched off")
	// ErrConfirmationRequired: the plan needs a confirmation that the caller
	// cannot give.
	ErrConfirmationRequired = errors.New("plans: the plan needs a confirmation")
	// ErrNameMismatch: the typed name is not the name of the plan's target.
	ErrNameMismatch = errors.New("plans: the typed name does not match")
	// ErrChanged: the plan is not as the person saw it.
	ErrChanged = errors.New("plans: the plan changed since it was shown")
	// ErrNotConfirmable: a confirmation of this kind does not count for the
	// plan, or the plan is not applied in the console.
	ErrNotConfirmable = errors.New("plans: the plan is not confirmed or applied this way")
	// ErrInvalid: a plan that is not well formed.
	ErrInvalid = errors.New("plans: the plan is not valid")
	// ErrNoAccess: the person holds no administration permission the plan
	// needs.
	ErrNoAccess = errors.New("plans: the person lacks a permission the plan needs")
)

// CapError is a plan refused because too many plans are open.
type CapError struct {
	// Deployment is true for the deployment's cap, false for the person's.
	Deployment bool
	Limit      int
}

func (e *CapError) Error() string {
	if e.Deployment {
		return "plans: the deployment holds as many open plans as it may"
	}
	return "plans: the person holds as many open plans as they may"
}

// RateError is a call refused because a limit of the hour was reached.
type RateError struct {
	// Limit is LimitPlans or LimitApplies.
	Limit      string
	RetryAfter time.Duration
}

func (e *RateError) Error() string { return "plans: the " + e.Limit + " limit of the hour was reached" }

// The rate limits.
const (
	LimitPlans   = "plans_per_hour"
	LimitApplies = "applies_per_hour"
)
