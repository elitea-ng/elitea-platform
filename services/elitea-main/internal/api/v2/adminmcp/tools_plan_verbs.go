package adminmcp

// The three plan verbs (ADR-0064 decision 3 and section 5, "Plan, then apply";
// story M1.1, issue 3820): show_plan, discard_plan and apply_plan. The plan
// tools that make a plan (plan_set_budget and the others, M1.5 on) are not
// here; they call plans.Service.Create.
//
// Each verb runs as a step of the step runner, so each is admitted by the one
// admission function, counted and audited, and each audit row carries the plan
// id. Every result carries the plan's console URL.
//
// apply_plan is in apply.go, with the branches that reach the person.
//
// Plan tools are listed only while writes are on, and each refuses its call
// when they are off.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// The plan verbs.
const (
	ToolShowPlan    = "show_plan"
	ToolDiscardPlan = "discard_plan"
	ToolApplyPlan   = "apply_plan"
)

var planIDPattern = regexp.MustCompile(`^pl_[0-9a-f]{32}$`)

// PlanStore is what the verbs use of plans.Service.
type PlanStore interface {
	Show(ctx context.Context, person steprunner.Person, id string) (plans.Plan, error)
	Discard(ctx context.Context, person steprunner.Person, id string) (plans.Plan, error)
	Apply(ctx context.Context, in plans.ApplyInput) (plans.Plan, error)
	Confirm(ctx context.Context, in plans.ConfirmInput) (plans.Plan, error)
	Decline(ctx context.Context, person steprunner.Person, id string) (plans.Plan, error)
	SignalDeclined(ctx context.Context, plan plans.Plan)
}

// PlanDeps are what the verbs use.
type PlanDeps struct {
	Runner *steprunner.Runner
	Plans  PlanStore
	// Elicitations holds the state of the elicitations of 2026-07-28. Nil answers
	// the console link instead: nothing is asked that could not be held to a row.
	Elicitations ElicitationStore
	// Writes answers whether the deployment's writes are on now.
	Writes func(ctx context.Context) bool
}

// PlanVerbTools builds the three verbs.
func PlanVerbTools(deps PlanDeps) []Tool {
	return []Tool{deps.show(), deps.discard(), deps.apply()}
}

const planInputSchema = `{"type":"object","properties":{"plan_id":{"type":"string","pattern":"^pl_[0-9a-f]{32}$",` +
	`"description":"The id a plan tool answered."}},"required":["plan_id"],"additionalProperties":false}`

const planOutputSchema = `{"type":"object","properties":{"plan_id":{"type":"string"},"state":{"type":"string"},` +
	`"status":{"type":"string"},"console_url":{"type":"string"},"level":{"type":"string"},"console_only":{"type":"boolean"},` +
	`"summary":{"type":"string"},"steps":{"type":"array"},"diff":{"type":"array"},"expires_at":{"type":"string"},` +
	`"outcome":{"type":"string"},"outcome_code":{"type":"string"},"message":{"type":"string"},` +
	`"result":{"type":"object"},"receipts":{"type":"array"},"slots":{"type":"array"}},"required":["plan_id","state","console_url"]}`

func (d PlanDeps) show() Tool {
	return Tool{
		Name: ToolShowPlan, Title: "Show a plan", Writes: true, AnyScope: true,
		Description: "Shows a plan you made: its state, its steps with their danger, the diff of what would change, what " +
			"ran so far, and the link to its page in the console. A plan that ran out of time, or that was made before " +
			"your roles or this sign-in changed, is expired when you look at it.",
		InputSchema: json.RawMessage(planInputSchema), OutputSchema: json.RawMessage(planOutputSchema),
		Annotations: &Annotations{ReadOnly: true, Idempotent: true},
		Run: func(ctx context.Context, user auth.User, arguments json.RawMessage) (any, error) {
			return d.run(ctx, user, arguments, ToolShowPlan, steprunner.OpShow, http.MethodGet, false,
				func(ctx context.Context, person steprunner.Person, _ steprunner.Facts, id string) (any, error) {
					plan, err := d.Plans.Show(ctx, person, id)
					if err != nil {
						return nil, planFailureOf(err)
					}
					return viewOf(plan, ""), nil
				})
		},
	}
}

func (d PlanDeps) discard() Tool {
	return Tool{
		Name: ToolDiscardPlan, Title: "Discard a plan", Writes: true, AnyScope: true,
		Description: "Throws away a plan you made that has not started to apply. Nothing on the platform changes. " +
			"Its inputs are deleted; a record of the plan stays in the audit trail.",
		InputSchema: json.RawMessage(planInputSchema), OutputSchema: json.RawMessage(planOutputSchema),
		// A plan tool writes or removes a plan row, never platform state.
		Annotations: &Annotations{Idempotent: true},
		Run: func(ctx context.Context, user auth.User, arguments json.RawMessage) (any, error) {
			return d.run(ctx, user, arguments, ToolDiscardPlan, steprunner.OpDiscard, http.MethodPost, true,
				func(ctx context.Context, person steprunner.Person, _ steprunner.Facts, id string) (any, error) {
					plan, err := d.Plans.Discard(ctx, person, id)
					if err != nil {
						return nil, planFailureOf(err)
					}
					return viewOf(plan, ""), nil
				})
		},
	}
}

func (d PlanDeps) apply() Tool {
	return Tool{
		Name: ToolApplyPlan, Title: "Apply a plan", Writes: true, AnyScope: true,
		Description: "Applies a plan you made, once, step by step, as you. A plan that needs your confirmation (it grants " +
			"access, adds an outside endpoint, or is dangerous or critical) answers with the link where you confirm it, and a " +
			"plan that needs a secret with the link where you enter it; call this tool again after you did. " +
			"A plan that already ran answers what it did and changes nothing. A step that fails stops the plan: the steps " +
			"before it stay done, there is no undo, and you make a new plan from the current state.",
		InputSchema: json.RawMessage(planInputSchema), OutputSchema: json.RawMessage(planOutputSchema),
		Annotations: &Annotations{Destructive: true, Idempotent: true},
		Run: func(ctx context.Context, user auth.User, arguments json.RawMessage) (any, error) {
			return d.applyPlan(ctx, user, arguments)
		},
	}
}

// planArguments reads the plan id of a call. An id that does not have the shape
// of one is refused before it reaches a row of the audit trail.
func planArguments(arguments json.RawMessage) (string, bool) {
	var input struct {
		PlanID string `json:"plan_id"`
	}
	dec := json.NewDecoder(bytesReader(arguments))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil || !planIDPattern.MatchString(input.PlanID) {
		return "", false
	}
	return input.PlanID, true
}

// run is the step of a verb that does one thing to one plan.
func (d PlanDeps) run(
	ctx context.Context, user auth.User, arguments json.RawMessage, tool, op, method string, planning bool,
	do func(ctx context.Context, person steprunner.Person, facts steprunner.Facts, id string) (any, error),
) (any, error) {
	person, err := steprunner.PersonOf(user)
	if err != nil {
		return nil, err
	}
	id, valid := planArguments(arguments)
	step := steprunner.Step{
		Tool: tool, View: "plan", Route: nativeauth.AdminMCPPath, Method: method, Plan: planning,
		Entries:   []adminaccess.Action{{Method: method, Pattern: nativeauth.AdminMCPPath}},
		Arguments: arguments,
	}
	if !valid {
		return d.Runner.Run(ctx, person, step, func(context.Context, steprunner.Facts) (steprunner.Outcome, error) {
			return steprunner.Outcome{}, &ArgumentError{}
		})
	}
	step.Ref = &steprunner.PlanRef{ID: id, Op: op}
	return d.Runner.Run(ctx, person, step, func(ctx context.Context, facts steprunner.Facts) (steprunner.Outcome, error) {
		if !d.writes(ctx) {
			return steprunner.Outcome{}, writesOff()
		}
		value, err := do(ctx, person, facts, id)
		if err != nil {
			return steprunner.Outcome{}, err
		}
		return steprunner.Outcome{Value: value, Count: 1}, nil
	})
}

func (d PlanDeps) writes(ctx context.Context) bool { return d.Writes != nil && d.Writes(ctx) }

// writesOff is the refusal of a plan tool while writes are off: a refusal of the
// step runner, so it is audited and raises access.agent_admin_refused.
func writesOff() error {
	return &steprunner.Refused{
		Code: string(faults.AdminMcpWritesDisabled), Message: faults.AdminMcpWritesDisabled.Sentence(),
		Reason: steprunner.ReasonWritesDisabled, Status: http.StatusForbidden,
	}
}

// missingWriteScopes lists the write scopes of the areas of a plan's steps that
// the token lacks. A step marked console only needs none: no client applies it,
// so the call is answered with the console link whatever scopes the token holds,
// and its permission may be one that no scope opens (identity trust).
func missingWriteScopes(granted []string, plan plans.Plan) []string {
	var missing []string
	for _, step := range plan.Steps {
		if step.ConsoleOnly {
			continue
		}
		for _, permission := range step.Permissions {
			if adminaccess.AgentScopeOpens(granted, permission, adminaccess.ScopeWrite) {
				continue
			}
			scope := permission
			if row, ok := adminaccess.Lookup(permission); ok {
				scope = adminaccess.AgentScopeName(row.Area, adminaccess.ScopeWrite)
			}
			if !slices.Contains(missing, scope) {
				missing = append(missing, scope)
			}
		}
	}
	slices.Sort(missing)
	return missing
}

func joinScopes(scopes []string) string {
	out := ""
	for i, scope := range scopes {
		if i > 0 {
			out += " "
		}
		out += scope
	}
	return out
}

/* ── what a plan looks like to a client ─────────────────────────────────── */

type stepView struct {
	Index        int    `json:"index"`
	Kind         string `json:"kind"`
	Summary      string `json:"summary"`
	Danger       string `json:"danger,omitempty"`
	ConsoleOnly  bool   `json:"console_only,omitempty"`
	GrantsAccess bool   `json:"grants_access,omitempty"`
	Status       string `json:"status"`
	ID           string `json:"id,omitempty"`
}

type planView struct {
	PlanID      string            `json:"plan_id"`
	State       plans.State       `json:"state"`
	Status      string            `json:"status,omitempty"`
	Tool        string            `json:"tool"`
	Level       plans.Level       `json:"level"`
	ConsoleOnly bool              `json:"console_only"`
	Summary     string            `json:"summary,omitempty"`
	Steps       []stepView        `json:"steps"`
	Diff        json.RawMessage   `json:"diff"`
	CreatedAt   time.Time         `json:"created_at"`
	ExpiresAt   time.Time         `json:"expires_at"`
	ConsoleURL  string            `json:"console_url"`
	Outcome     plans.State       `json:"outcome,omitempty"`
	OutcomeCode string            `json:"outcome_code,omitempty"`
	Message     string            `json:"message,omitempty"`
	Result      *plans.Result     `json:"result,omitempty"`
	Receipts    []plans.Receipt   `json:"receipts,omitempty"`
	Fingerprint map[string]string `json:"fingerprints,omitempty"`
	Slots       []slotView        `json:"slots,omitempty"`
}

// slotView is a credential slot as a client reads it: never the value.
type slotView struct {
	Step        int        `json:"step"`
	Label       string     `json:"label"`
	Set         bool       `json:"set"`
	Fingerprint string     `json:"fingerprint,omitempty"`
	ChangedAt   *time.Time `json:"changed_at,omitempty"`
	URL         string     `json:"url"`
}

// viewOf is the plan as a client reads it. status is "confirmation_required"
// for the answer of an apply that waits for the person; the sentence says what
// to do.
func viewOf(plan plans.Plan, code string) planView {
	view := planView{
		PlanID: plan.ID, State: plan.State, Tool: plan.Tool, Level: plan.Level, ConsoleOnly: plan.ConsoleOnly,
		Summary: plan.Summary, Diff: plan.Diff, CreatedAt: plan.CreatedAt, ExpiresAt: plan.ExpiresAt, ConsoleURL: plan.ConsoleURL,
		Outcome: plan.Outcome, OutcomeCode: plan.OutcomeCode, Result: plan.Result, Receipts: plan.Receipts, Fingerprint: plan.Fingerprints,
	}
	if len(view.Diff) == 0 {
		view.Diff = json.RawMessage(`[]`)
	}
	byStep := map[int]plans.Receipt{}
	for _, receipt := range plan.Receipts {
		byStep[receipt.Step] = receipt
	}
	for _, step := range plan.Steps {
		item := stepView{
			Index: step.Index, Kind: step.Kind, Summary: step.Summary, Danger: string(step.Danger),
			ConsoleOnly: step.ConsoleOnly, GrantsAccess: step.GrantsAccess, Status: plans.StepNotRun,
		}
		if receipt, ok := byStep[step.Index]; ok {
			item.ID = receipt.ID
			item.Status = plans.StepStatus(receipt.Status)
		}
		view.Steps = append(view.Steps, item)
	}
	for _, slot := range plan.Slots {
		view.Slots = append(view.Slots, slotView{
			Step: slot.Step, Label: slot.Label, Set: slot.Filled, Fingerprint: slot.Fingerprint, ChangedAt: slot.ChangedAt, URL: slot.URL,
		})
	}
	if view.Steps == nil {
		view.Steps = []stepView{}
	}
	if note := leftBehind(plan); note != "" && code == "" {
		view.Message = note
	}
	if code != "" {
		view.Status = "confirmation_required"
		if faults.Code(code) == faults.AdminMcpPlanNotReady {
			view.Status = "value_required"
		}
		view.Message = faults.Code(code).Sentence()
	}
	return view
}

// leftBehind says, for a plan that ended before its last step, which steps were
// applied and stay applied, so that the person is not left to guess what exists.
// It names the kinds and the ids the receipts hold, never the text of a refusal.
func leftBehind(plan plans.Plan) string {
	if plan.State != plans.StateFailed && plan.State != plans.StateExpired {
		return ""
	}
	var done []string
	for _, receipt := range plan.Receipts {
		if receipt.Status == plans.ReceiptCommitted && receipt.Step >= 0 && receipt.Step < len(plan.Steps) {
			done = append(done, fmt.Sprintf("step %d (%s) %s", receipt.Step+1, plan.Steps[receipt.Step].Kind, receipt.ID))
		}
	}
	if len(done) == 0 {
		return ""
	}
	return fmt.Sprintf("The plan stopped. %d of %d steps were applied and stay applied: %s. A new plan can do the rest; a plan for a provider of the same name and type goes on with the provider that exists.",
		len(done), len(plan.Steps), strings.Join(done, "; "))
}

/* ── failures ───────────────────────────────────────────────────────────── */

// PlanFailure is a plan verb that ended in an error the model reads: the
// registered code and its sentence, never the text of a cause. It carries the
// plan when the plan has something to say (an apply that ended early).
type PlanFailure struct {
	Code       faults.Code
	Status     int
	RetryAfter time.Duration
	Plan       *planView
}

func (f *PlanFailure) Error() string { return string(f.Code) }

// HTTPStatus is the status of the audit row of the call.
func (f *PlanFailure) HTTPStatus() int { return f.Status }

// planFailureOf maps what the plan store refused to a registered code.
func planFailureOf(err error) error {
	var capErr *plans.CapError
	var rate *plans.RateError
	var approval *plans.ApprovalError
	switch {
	case errors.As(err, &approval):
		return &PlanFailure{Code: approval.Code, Status: approval.Status}
	case errors.Is(err, plans.ErrNotFound):
		return &PlanFailure{Code: faults.AdminMcpPlanNotFound, Status: http.StatusNotFound}
	case errors.Is(err, plans.ErrStale):
		return &PlanFailure{Code: faults.AdminMcpPlanStale, Status: http.StatusConflict}
	case errors.Is(err, plans.ErrTerminal):
		return &PlanFailure{Code: faults.AdminMcpPlanTerminal, Status: http.StatusConflict}
	case errors.Is(err, plans.ErrApplying):
		return &PlanFailure{Code: faults.AdminMcpPlanApplying, Status: http.StatusConflict}
	case errors.Is(err, plans.ErrNotReady):
		return &PlanFailure{Code: faults.AdminMcpPlanNotReady, Status: http.StatusConflict}
	case errors.Is(err, plans.ErrOtherClient):
		return &PlanFailure{Code: faults.AdminMcpPlanOtherClient, Status: http.StatusForbidden}
	case errors.Is(err, plans.ErrWritesDisabled):
		return &PlanFailure{Code: faults.AdminMcpWritesDisabled, Status: http.StatusForbidden}
	case errors.Is(err, plans.ErrConfirmationRequired):
		return &PlanFailure{Code: faults.AdminMcpPlanConfirmationRequired, Status: http.StatusConflict}
	case errors.Is(err, plans.ErrNoAccess):
		return &PlanFailure{Code: faults.AdminPermissionNotHeld, Status: http.StatusForbidden}
	case errors.Is(err, plans.ErrSlotsUnavailable):
		return &PlanFailure{Code: faults.AdminMcpSlotsUnavailable, Status: http.StatusServiceUnavailable}
	case errors.Is(err, plans.ErrNameMismatch):
		return &PlanFailure{Code: faults.AdminMcpPlanNameMismatch, Status: http.StatusBadRequest}
	case errors.Is(err, plans.ErrChanged):
		return &PlanFailure{Code: faults.AdminMcpPlanChanged, Status: http.StatusConflict}
	case errors.Is(err, plans.ErrNotConfirmable):
		return &PlanFailure{Code: faults.AdminMcpPlanNotConfirmable, Status: http.StatusConflict}
	case errors.Is(err, plans.ErrInvalid):
		return &PlanFailure{Code: faults.AdminMcpArgumentsInvalid, Status: http.StatusBadRequest}
	case errors.As(err, &capErr):
		return &PlanFailure{Code: faults.AdminMcpPlanCapReached, Status: http.StatusTooManyRequests}
	case errors.As(err, &rate):
		return &PlanFailure{Code: faults.AdminMcpPlanRateLimited, Status: http.StatusTooManyRequests, RetryAfter: rate.RetryAfter}
	}
	return err
}

// endedFailure is the answer of an apply that did not apply every step.
func endedFailure(plan plans.Plan) error {
	view := viewOf(plan, "")
	code := faults.AdminMcpPlanStepFailed
	switch plan.OutcomeCode {
	case string(faults.AdminMcpPlanOutcomeUnknown):
		code = faults.AdminMcpPlanOutcomeUnknown
	case plans.CodeStaleStandingSet, plans.CodeStaleGrant, plans.CodeStaleState, plans.CodePlanExpired, plans.CodePersonSuspended:
		code = faults.AdminMcpPlanStale
	case plans.CodeWritesSwitchedOff, plans.CodeKillSwitch:
		code = faults.AdminMcpWritesDisabled
	}
	return &PlanFailure{Code: code, Status: http.StatusConflict, Plan: &view}
}

// planFailureResult is the tool result of a PlanFailure.
func planFailureResult(failure *PlanFailure) map[string]any {
	data := map[string]any{"code": string(failure.Code), "message": failure.Code.Sentence()}
	if failure.RetryAfter > 0 {
		data["retry_after_seconds"] = int(failure.RetryAfter.Round(time.Second).Seconds())
	}
	if failure.Plan != nil {
		data["plan"] = failure.Plan
	}
	return structuredResult(data, true)
}

func bytesReader(raw json.RawMessage) *bytes.Reader { return bytes.NewReader(raw) }
