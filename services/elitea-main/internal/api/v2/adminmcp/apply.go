package adminmcp

// apply_plan (ADR-0064 section 5, "Confirmation"; issues 3820, 3821 and 3823).
//
// It branches the same way every time:
//
//  1. a token without the write scope of a step's area: 403 insufficient_scope,
//     naming the scopes;
//  2. level none: apply. A plan of any level whose step waits for a secret first
//     sends the person to the page of its slot, by the three means of rule 3;
//  3. a plan that grants access or adds an outside endpoint: the person confirms
//     it on its page of Main. 2026-07-28 gets a URL elicitation, 2025-11-25 the
//     error -32042 that names the page, 2025-06-18 the console link;
//  4. a dangerous plan with nothing of rule 3: a form elicitation on 2026-07-28,
//     for a client that shows forms; the console link for every other;
//  5. a critical plan with no `console_only` step, while `critical_in_client` is
//     on, and an approval the person gave on its page: apply. The approval is
//     consumed by the apply itself, in the transaction that takes the lease of
//     the plan (plans.Apply), never here;
//  6. the same plan with no approval: the page of Main by the three means of
//     rule 3, where the person signs in again and approves it. The client calls
//     apply_plan again. A plan whose content changed after its approval is
//     here again;
//  7. any other critical plan (a `console_only` step, or `critical_in_client`
//     off) or a plan with a step only the console does: its page by the three
//     means of rule 3. The person applies it there, and no call of a client
//     ever does.
//
// What the client says is never the decision. In URL mode `accept` means that
// the person agreed to open the page: the plan is applied only when the page
// recorded their confirmation. A form is answered by the client, so its content
// is held to the same rules as the page (the server compares the typed name and
// the reason), and it counts for rule 4 only.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/elicitation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// ElicitationStore is what apply_plan uses of elicitation.Store.
type ElicitationStore interface {
	Open(ctx context.Context, b elicitation.Binding, mode elicitation.Mode, planDigest string) (string, error)
	Answer(ctx context.Context, reference string, b elicitation.Binding, decision elicitation.Decision) (elicitation.State, error)
}

// The fields of the confirmation form. None asks for a secret, and none may: a
// form is shown and answered by the client.
const (
	formTarget     = "target_name"
	formReasonCode = "reason_code"
	formReason     = "reason"
)

// formReasonLimit is the length the form allows the reason; the server's own
// limit is adminaccess.MaxReasonBodyBytes.
const formReasonLimit = 500

// ReasonStateInvalid is the reason of access.agent_admin_refused for a
// requestState that matches no open elicitation of this plan and caller.
const ReasonStateInvalid = "request_state_invalid"

// applyOutcome is what the gate of apply_plan decided.
type applyOutcome struct {
	// proceed: the plan may be applied now.
	proceed bool
	// waiting is the plan that waits for its person.
	waiting *plans.Plan
}

// applyPlan is apply_plan: the gate (one audited step: the scope of each step's
// area, the answer of an elicitation, then the level), and the apply.
func (d PlanDeps) applyPlan(ctx context.Context, user auth.User, arguments json.RawMessage) (any, error) {
	person, err := steprunner.PersonOf(user)
	if err != nil {
		return nil, err
	}
	id, valid := planArguments(arguments)
	gate := steprunner.Step{
		Tool: ToolApplyPlan, View: "plan", Route: nativeauth.AdminMCPPath, Method: http.MethodPost, Plan: true,
		Entries:   []adminaccess.Action{{Method: http.MethodPost, Pattern: nativeauth.AdminMCPPath}},
		Arguments: arguments,
	}
	if !valid {
		return d.Runner.Run(ctx, person, gate, func(context.Context, steprunner.Facts) (steprunner.Outcome, error) {
			return steprunner.Outcome{}, &ArgumentError{}
		})
	}
	gate.Ref = &steprunner.PlanRef{ID: id, Op: steprunner.OpApply}
	var decided applyOutcome
	answer, err := d.Runner.Run(ctx, person, gate, func(ctx context.Context, facts steprunner.Facts) (steprunner.Outcome, error) {
		value, err := d.applyGate(ctx, person, facts, id, &decided)
		if err != nil {
			return steprunner.Outcome{}, err
		}
		return steprunner.Outcome{Value: value, Count: 1}, nil
	})
	if err != nil {
		return nil, err
	}
	if decided.waiting != nil {
		return d.ask(ctx, person, *decided.waiting, answer)
	}
	if !decided.proceed {
		return answer, nil
	}
	plan, err := d.Plans.Apply(ctx, plans.ApplyInput{Person: person, PlanID: id})
	if err != nil {
		return nil, planFailureOf(err)
	}
	if plan.State != plans.StateApplied {
		// The apply ended early: the plan says where, and the answer is an error
		// the model reads, with the plan.
		return nil, endedFailure(plan)
	}
	return viewOf(plan, ""), nil
}

// applyGate decides what an apply_plan call does, and does none of the plan.
func (d PlanDeps) applyGate(
	ctx context.Context, person steprunner.Person, facts steprunner.Facts, id string, decided *applyOutcome,
) (any, error) {
	if !d.writes(ctx) {
		return nil, writesOff()
	}
	plan, err := d.Plans.Show(ctx, person, id)
	if err != nil {
		return nil, planFailureOf(err)
	}
	// Branch 1: the write scope of every step's area.
	if missing := missingWriteScopes(facts.User.CredentialScopes, plan); len(missing) > 0 {
		return nil, &steprunner.Refused{
			Code: string(faults.AdminScopeMissing), Message: faults.AdminScopeMissing.Sentence() + " " + joinScopes(missing),
			Reason: steprunner.ReasonOf(string(faults.AdminScopeMissing)), Status: http.StatusForbidden, Scopes: missing,
		}
	}
	switch {
	case plan.State == plans.StateApplied:
		return viewOf(plan, ""), nil
	case plan.State == plans.StateExpired:
		// Before the open check: an expired plan is not open, and a plan whose
		// state moved since it was made is shown as expired, so the stale
		// answer must come first or it is never given.
		return nil, planFailureOf(plans.ErrStale)
	case !plan.State.Open():
		return nil, planFailureOf(plans.ErrTerminal)
	}
	plan, err = d.answered(ctx, person, plan)
	if err != nil {
		return nil, err
	}
	switch {
	case plan.State == plans.StateDiscarded:
		return viewOf(plan, ""), nil
	case plan.State == plans.StatePendingSlots:
		// A secret is missing, whatever the level is: the page of its slot first.
		decided.waiting = &plan
		return viewOf(plan, string(faults.AdminMcpPlanNotReady)), nil
	case plan.ConsoleApply() && approvable(plan) && plan.Approval.Status == plans.ApprovalApproved:
		// Branch 5. Whether the approval counts is decided by the lease.
	case plan.ConsoleApply() && approvable(plan):
		decided.waiting = &plan
		return viewOf(plan, string(faults.AdminMcpPlanApprovalRequired)), nil
	case plan.ConsoleApply() || plan.NeedsConfirmation() && plan.Confirmation == nil:
		decided.waiting = &plan
		return viewOf(plan, string(faults.AdminMcpPlanConfirmationRequired)), nil
	}
	decided.proceed = true
	return nil, nil
}

/* ── the answer of an elicitation ───────────────────────────────────────── */

// formAnswer is the content of an accepted confirmation form.
type formAnswer struct {
	Target     string `json:"target_name"`
	ReasonCode string `json:"reason_code"`
	Reason     string `json:"reason"`
}

// elicitResult is one entry of `inputResponses`.
type elicitResult struct {
	Action  elicitation.Decision `json:"action"`
	Content json.RawMessage      `json:"content"`
}

// answered applies the answer that the call carries, and answers the plan as it
// is after it. A call without one changes nothing. A state is checked whole, and
// used once, before what came with it is looked at.
func (d PlanDeps) answered(ctx context.Context, person steprunner.Person, plan plans.Plan) (plans.Plan, error) {
	request := elicitedRequest(ctx)
	if request.state == "" && len(request.responses) == 0 {
		return plan, nil
	}
	var answer elicitResult
	raw, present := request.responses[plan.ID]
	if !present || len(request.responses) != 1 || json.Unmarshal(raw, &answer) != nil || d.Elicitations == nil {
		return plans.Plan{}, stateInvalid()
	}
	state, err := d.Elicitations.Answer(ctx, request.state, request.binding(person, plan), answer.Action)
	if errors.Is(err, elicitation.ErrInvalid) {
		return plans.Plan{}, stateInvalid()
	}
	if err != nil {
		return plans.Plan{}, fmt.Errorf("read the state of the elicitation: %w", err)
	}
	switch {
	case answer.Action == elicitation.Decline:
		declined, err := d.Plans.Decline(ctx, person, plan.ID)
		return declined, planFailureOf(err)
	case answer.Action == elicitation.Cancel:
		// The person closed the question and did not say no: the plan stays.
		d.Plans.SignalDeclined(ctx, plan)
		return plan, nil
	case state.Mode != elicitation.ModeForm:
		// `accept` of a URL is only the consent to open it. Whether the person
		// confirmed is what the page recorded.
		return plan, nil
	}
	var content formAnswer
	if json.Unmarshal(answer.Content, &content) != nil {
		return plans.Plan{}, &ArgumentError{Argument: "inputResponses"}
	}
	confirmed, err := d.Plans.Confirm(ctx, plans.ConfirmInput{
		Person: person, PlanID: plan.ID, Method: plans.ConfirmedInForm, Digest: state.PlanDigest, TypedName: content.Target,
		Reason: adminaccess.CheckedReason(content.ReasonCode, content.Reason),
	})
	return confirmed, planFailureOf(err)
}

// stateInvalid is the refusal of a retry whose state does not match. It is a
// refusal of the step runner, so it is audited and raises a signal, and it does
// not say which part did not match.
func stateInvalid() error {
	return &steprunner.Refused{
		Code: string(faults.AdminMcpRequestStateInvalid), Message: faults.AdminMcpRequestStateInvalid.Sentence(),
		Reason: ReasonStateInvalid, Status: http.StatusForbidden,
	}
}

/* ── the question ───────────────────────────────────────────────────────── */

// ask sends the person to the plan's page, or asks them in a form, in the way
// the client's version has. link is the answer with the console link, which every
// client can show.
func (d PlanDeps) ask(ctx context.Context, person steprunner.Person, plan plans.Plan, link any) (any, error) {
	request := elicitedRequest(ctx)
	structured, err := json.Marshal(link)
	if err != nil {
		return nil, err
	}
	step := PersonStep{ID: plan.ID, URL: plan.ConsoleURL, Message: pageMessage(plan), Link: structured}
	mode := elicitation.ModeURL
	slot, empty := plan.OpenSlot()
	if empty {
		// Never a form: a client shows and answers a form, so it asks for no secret.
		step.URL, step.Message = slot.URL, slotMessage(plan, slot)
	}
	if !empty && plan.Level == plans.LevelDangerous && !plan.ConsoleApply() {
		// Branch 4: a form, or the link. Never the page by -32042.
		if request.version != Version20260728 || !declaresFormElicitation(request.capabilities) {
			return link, nil
		}
		mode, step.Message, step.Form = elicitation.ModeForm, formMessage(plan), confirmationForm()
	}
	if request.version == Version20260728 {
		if mode == elicitation.ModeURL && !declaresURLElicitation(request.capabilities) || d.Elicitations == nil {
			return link, nil
		}
		step.State, err = d.Elicitations.Open(ctx, request.binding(person, plan), mode, plan.Digest)
		if errors.Is(err, elicitation.ErrInvalid) {
			// The plan closed in the meantime.
			return nil, planFailureOf(plans.ErrStale)
		}
		if err != nil {
			return nil, fmt.Errorf("store the state of the elicitation: %w", err)
		}
	}
	return nil, &StepRequired{Step: step}
}

func slotMessage(plan plans.Plan, slot plans.SlotState) string {
	return fmt.Sprintf("Open this page of the console and enter the secret that step %d needs (%s). Never give a secret to the agent. The plan: %s",
		slot.Step+1, slot.Label, plan.Summary)
}

// approvable is a critical plan that the client may apply once its person approves
// it on its page: `critical_in_client` is on and no step is `console_only`.
func approvable(plan plans.Plan) bool {
	return plan.Level == plans.LevelCritical && plan.Approval != nil && plan.Approval.Available
}

func pageMessage(plan plans.Plan) string {
	if approvable(plan) {
		return "Open the page of this plan in the console, sign in again, read what it changes, and approve it there. Then call apply_plan again: " + plan.Summary
	}
	if plan.ConsoleApply() {
		return "Open the page of this plan in the console, read what it changes, and apply it there: " + plan.Summary
	}
	return "Open the page of this plan in the console, read what it changes, and confirm it there: " + plan.Summary
}

// formMessage is the server's own account of the plan: its summary, how far it
// reaches, and the name to type.
func formMessage(plan plans.Plan) string {
	return fmt.Sprintf("%s People reached: %s. Projects reached: %s. The steps: %s To confirm, type the name %q. The plan is at %s",
		plan.Summary, reachText(plan.Target.People), reachText(plan.Target.Projects), stepText(plan.Steps), plan.Target.Name, plan.ConsoleURL)
}

func reachText(count *int) string {
	if count == nil {
		return "unknown"
	}
	return fmt.Sprint(*count)
}

func stepText(steps []plans.StepInfo) string {
	out := ""
	for i, step := range steps {
		out += fmt.Sprintf("%d. %s ", i+1, step.Summary)
	}
	return out
}

// confirmationForm is the schema of the form: the flat object of strings that an
// elicitation may ask for.
func confirmationForm() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			formTarget: map[string]any{
				"type": "string", "title": "Name", "description": "Type the name of what this plan changes.", "minLength": 1,
			},
			formReasonCode: map[string]any{
				"type": "string", "title": "Reason", "description": "Why you make this change.", "enum": adminaccess.ActionReasonCodes(),
			},
			formReason: map[string]any{
				"type": "string", "title": "Why (recorded in the audit log)", "maxLength": formReasonLimit,
				"description": "Needed for the reason other. Write no secret here.",
			},
		},
		"required": []string{formTarget, formReasonCode},
	}
}

/* ── what the transport knows about the call ────────────────────────────── */

// elicited is the part of a tools/call that apply_plan needs and that is not an
// argument of the tool.
type elicited struct {
	version      string
	capabilities json.RawMessage
	state        string
	responses    map[string]json.RawMessage
	accessToken  string
}

func (e elicited) binding(person steprunner.Person, plan plans.Plan) elicitation.Binding {
	return elicitation.Binding{
		PlanID: plan.ID, PersonID: person.UserID, ClientID: person.ClientID, TokenID: person.TokenID, AccessToken: e.accessToken,
	}
}

type elicitedKey struct{}

func contextWithElicited(ctx context.Context, e elicited) context.Context {
	return context.WithValue(ctx, elicitedKey{}, e)
}

// elicitedRequest is the zero value outside a tools/call: no version, so the
// console link is the only answer.
func elicitedRequest(ctx context.Context) elicited {
	e, _ := ctx.Value(elicitedKey{}).(elicited)
	return e
}
