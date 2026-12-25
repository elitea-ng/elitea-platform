package adminmcp

// plan_set_budget (ADR-0064 decision 3; story M1.5, issue 3822): a project's or
// one member's budget, and the alert thresholds that go with it. It is the first
// write tool and the smallest one: no step grants access, adds an outside
// endpoint or is dangerous, so its plan asks for no confirmation (level none)
// and is applied by apply_plan after the client's own prompt.
//
// Planning validates the input, reads the budget row as it is stored and makes
// a plan. It calls nothing outside the platform's own database. Applying a step
// goes through the SAME functions the REST routes use: budgets.ParseWrite for
// validation and the statement of the PUT (SaveProject, SaveMember), and the
// alert store's own Update, behind the step runner, which runs the same
// admission gates and writes the audit row. There is no second writer.
//
// Each step's state hash covers the stored row it changes, so a budget that
// someone else changed between the plan and the apply makes the plan stale.
//
// The tool's input, in the order of its meaning:
//
//	project_id, user_id    whose budget: the project's, or one member's inside it
//	monthly_limit          USD a month; null removes the ceiling; left out keeps it
//	enabled                false exempts the scope on purpose; left out keeps it
//	soft_alert_pct         the % of the limit at which the soft alert fires
//	alert_defaults         the platform-wide soft-alert switch and default
//	                       threshold, for scopes that name none of their own
//
// A field that is left out keeps what is stored: the REST PUT replaces the whole
// row, so a tool that only meant to move the alert threshold would otherwise
// erase the limit.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/gateway"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/budgets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// ToolPlanSetBudget is the name of the tool.
const ToolPlanSetBudget = "plan_set_budget"

// The step kinds of the tool.
const (
	KindBudgetProject = "budget.set_project"
	KindBudgetMember  = "budget.set_member"
	KindBudgetAlerts  = "budget.set_alert_defaults"
)

// The routes of the tool, as the action table and the surface list them.
const (
	projectBudgetRoute = "/api/v2/elitea_core/project_budget/administration/{projectID}/budget"
	memberBudgetRoute  = "/api/v2/elitea_core/user_budget/administration/{projectID}/user_budget/{userID}"
	budgetAlertsRoute  = "/api/v2/admin/gateway/budget-alerts"
)

// noBudgetOperation is why the budget routes name no contract operation: v2.yaml
// holds the payload schemas of the budgets API and the usage reads, and no path
// of the two PUTs or of the alert route. The tool's own input schema is the
// contract of its arguments.
const noBudgetOperation = "v2.yaml has the budget payload schemas and no path for this route"

// SetBudgetDecl is the declaration of plan_set_budget: the three entries its
// steps can be, none dangerous, none granting access.
var SetBudgetDecl = WriteDecl{
	Tool: ToolPlanSetBudget,
	Entries: []EntryDecl{
		{Method: http.MethodPut, Pattern: projectBudgetRoute, Confirmation: plans.LevelNone, NoOperation: noBudgetOperation},
		{Method: http.MethodPut, Pattern: memberBudgetRoute, Confirmation: plans.LevelNone, NoOperation: noBudgetOperation},
		{Method: http.MethodPut, Pattern: budgetAlertsRoute, Confirmation: plans.LevelNone, NoOperation: noBudgetOperation},
	},
}

func (d WriteDecl) entry(pattern string) EntryDecl {
	entry, _ := d.Entry(http.MethodPut, pattern, "")
	return entry
}

// BudgetStore is what the tool uses of the budgets package: the reads of a
// stored row and the two writes the PUT routes make.
type BudgetStore interface {
	AuthoredProject(ctx context.Context, projectID objectids.ProjectID) (budgets.Authored, error)
	AuthoredMember(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID) (budgets.Authored, error)
	ProjectExists(ctx context.Context, projectID objectids.ProjectID) (bool, error)
	UserExists(ctx context.Context, userID objectids.UserID) (bool, error)
	// SaveProjectIf and SaveMemberIf write only while the stored row is still the
	// one the plan was built from; budgets.ErrChanged otherwise.
	SaveProjectIf(ctx context.Context, projectID objectids.ProjectID, w budgets.Write, same func(budgets.Authored) bool) error
	SaveMemberIf(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID, w budgets.Write, same func(budgets.Authored) bool) error
}

// AlertStore is the platform-wide soft-alert store the budget-alerts route uses.
type AlertStore interface {
	Get(ctx context.Context) (gateway.BudgetAlertConfig, error)
	UpdateIf(ctx context.Context, req gateway.BudgetAlertUpdateRequest, same func(gateway.BudgetAlertConfig) bool) (gateway.BudgetAlertConfig, error)
}

// PlanMaker stores a plan: plans.Service.Create.
type PlanMaker interface {
	Create(ctx context.Context, in plans.NewPlan) (plans.Plan, bool, error)
}

// BudgetDeps are what plan_set_budget and its step kinds use.
type BudgetDeps struct {
	Runner  *steprunner.Runner
	Plans   PlanMaker
	Budgets BudgetStore
	Alerts  AlertStore
	// Writes answers whether the deployment's writes are on now.
	Writes func(ctx context.Context) bool
}

const budgetInputSchema = `{"type":"object","properties":{` +
	`"project_id":{"type":"string","format":"uuid","description":"The GUID of the project whose budget to set."},` +
	`"user_id":{"type":"integer","minimum":1,"description":"Set the budget of this member inside the project, not the project's own. Needs project_id."},` +
	`"monthly_limit":{"type":["number","null"],"minimum":0,"description":"The ceiling in USD a month, at most two decimals. null removes the ceiling. Left out, the stored limit stays."},` +
	`"enabled":{"type":"boolean","description":"false exempts the scope from its limit on purpose. Left out, the stored value stays."},` +
	`"soft_alert_pct":{"type":"integer","minimum":1,"maximum":100,"description":"The percent of the limit at which the soft alert fires. Left out, the stored value stays."},` +
	`"alert_defaults":{"type":"object","description":"The platform-wide soft-alert switch and default threshold, for scopes that name none of their own.","properties":{` +
	`"enabled":{"type":"boolean"},"threshold_pct":{"type":"integer","minimum":1,"maximum":100}},"additionalProperties":false,"minProperties":1}` +
	`},"additionalProperties":false}`

// BudgetTools builds plan_set_budget.
func BudgetTools(deps BudgetDeps) []Tool {
	decl := SetBudgetDecl
	return []Tool{{
		Name: ToolPlanSetBudget, Title: "Plan a budget change", Writes: true, AnyScope: true, Declaration: &decl,
		Reaches: decl.Reaches(),
		Description: "Plans a change to the monthly budget of a project or of one member of it, and to the soft-alert " +
			"thresholds: the percent at which a scope is warned, and the platform-wide default. Changes nothing yet: it " +
			"reads what is stored, shows the difference and answers a plan id and the console link. A field you leave " +
			"out keeps its stored value. Call apply_plan with the plan id to apply it. The plan is stale if the budget " +
			"changes before you apply it.",
		InputSchema: json.RawMessage(budgetInputSchema), OutputSchema: json.RawMessage(planOutputSchema),
		// A plan tool writes a plan row, never platform state.
		Annotations: &Annotations{Idempotent: true},
		Opens: func(granted []string) bool {
			for _, entry := range decl.Entries {
				row, ok := adminaccess.ActionTable().Lookup(entry.Method, entry.Pattern, entry.Name)
				if ok && adminaccess.AgentScopeOpens(granted, row.Permission, adminaccess.ScopeRead) {
					return true
				}
			}
			return false
		},
		Run: func(ctx context.Context, user auth.User, arguments json.RawMessage) (any, error) {
			return deps.plan(ctx, user, arguments)
		},
	}}
}

// budgetInput is the arguments of the tool, read in the way that tells a field
// that was left out from one that is null.
type budgetInput struct {
	ProjectID     *objectids.ProjectID `json:"project_id"`
	UserID        *objectids.UserID    `json:"user_id"`
	MonthlyLimit  json.RawMessage      `json:"monthly_limit"`
	Enabled       *bool                `json:"enabled"`
	SoftAlertPct  *int                 `json:"soft_alert_pct"`
	AlertDefaults *struct {
		Enabled      *bool `json:"enabled"`
		ThresholdPct *int  `json:"threshold_pct"`
	} `json:"alert_defaults"`
}

var limitPattern = regexp.MustCompile(`^[0-9]{1,10}(\.[0-9]{1,2})?$`)

const maxID = 2147483647

// badProjectID says that project_id is given and is not the GUID of a project:
// a number, other text, the nil GUID. The decoder refuses all of them, and the
// refusal names the argument instead of the whole call.
func badProjectID(arguments json.RawMessage) bool {
	var probe struct {
		ProjectID json.RawMessage `json:"project_id"`
	}
	if json.Unmarshal(arguments, &probe) != nil {
		return false
	}
	given := bytes.TrimSpace(probe.ProjectID)
	if len(given) == 0 || string(given) == "null" {
		return false
	}
	var id objectids.ProjectID
	return json.Unmarshal(given, &id) != nil
}

// parseBudgetInput reads and checks the arguments. The error names the argument
// that is refused, from a closed set, never a value.
func parseBudgetInput(arguments json.RawMessage) (budgetInput, error) {
	var in budgetInput
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		if badProjectID(arguments) {
			return in, &ArgumentError{Argument: "project_id"}
		}
		return in, &ArgumentError{}
	}
	switch {
	case in.UserID != nil && (!in.UserID.Valid() || in.ProjectID == nil):
		return in, &ArgumentError{Argument: "user_id"}
	case in.SoftAlertPct != nil && (*in.SoftAlertPct < 1 || *in.SoftAlertPct > 100):
		return in, &ArgumentError{Argument: "soft_alert_pct"}
	}
	if in.MonthlyLimit != nil && string(bytes.TrimSpace(in.MonthlyLimit)) != "null" &&
		!limitPattern.Match(bytes.TrimSpace(in.MonthlyLimit)) {
		return in, &ArgumentError{Argument: "monthly_limit"}
	}
	hasBudgetField := in.MonthlyLimit != nil || in.Enabled != nil || in.SoftAlertPct != nil
	switch {
	case in.ProjectID == nil && hasBudgetField:
		return in, &ArgumentError{Argument: "project_id"}
	case in.ProjectID != nil && !hasBudgetField && in.AlertDefaults != nil:
		// The platform alert default is not a project's: project_id has nothing to
		// set here.
		return in, &ArgumentError{Argument: "project_id"}
	case in.ProjectID != nil && !hasBudgetField:
		return in, &ArgumentError{Argument: "change"}
	}
	if alerts := in.AlertDefaults; alerts != nil {
		if alerts.Enabled == nil && alerts.ThresholdPct == nil ||
			alerts.ThresholdPct != nil && (*alerts.ThresholdPct < 1 || *alerts.ThresholdPct > 100) {
			return in, &ArgumentError{Argument: "alert_defaults"}
		}
	}
	if in.ProjectID == nil && in.AlertDefaults == nil {
		return in, &ArgumentError{Argument: "change"}
	}
	return in, nil
}

// normalLimit writes a limit as numeric(12,2) stores it: two decimals.
func normalLimit(text string) string {
	whole, fraction, _ := strings.Cut(strings.TrimSpace(text), ".")
	return whole + "." + (fraction + "00")[:2]
}

func (d BudgetDeps) writes(ctx context.Context) bool { return d.Writes != nil && d.Writes(ctx) }

// plan is the call of the tool: one audited step of the step runner, with the
// read scope of the area enough to plan, and the plan stored inside it.
func (d BudgetDeps) plan(ctx context.Context, user auth.User, arguments json.RawMessage) (any, error) {
	person, err := steprunner.PersonOf(user)
	if err != nil {
		return nil, err
	}
	in, invalid := parseBudgetInput(arguments)
	if invalid != nil {
		return d.Runner.Run(ctx, person, steprunner.Step{
			Tool: ToolPlanSetBudget, View: "arguments", Route: projectBudgetRoute, Method: http.MethodPut, Plan: true,
			Entries: planEntries(in)[:1], Arguments: arguments, ProjectID: projectArg(in),
		}, func(context.Context, steprunner.Facts) (steprunner.Outcome, error) {
			return steprunner.Outcome{}, invalid
		})
	}
	entries := planEntries(in)
	ref := &steprunner.PlanRef{Op: steprunner.OpCreate}
	// The admission function decides on one entry at a time (a request is one
	// action), so the runner admits the first entry and the others are admitted
	// by the same function inside the step, before anything is read.
	return d.Runner.Run(ctx, person, steprunner.Step{
		Tool: ToolPlanSetBudget, View: "plan", Route: entries[0].Pattern, Method: http.MethodPut, Plan: true,
		Entries: entries[:1], Arguments: arguments, Ref: ref, ProjectID: projectArg(in),
	}, func(ctx context.Context, facts steprunner.Facts) (steprunner.Outcome, error) {
		if !d.writes(ctx) {
			return steprunner.Outcome{}, writesOff()
		}
		for _, entry := range entries[1:] {
			if refusal := admitPlanEntry(ctx, facts, entry); refusal != nil {
				return steprunner.Outcome{}, refusal
			}
		}
		plan, err := d.makePlan(ctx, person, in, arguments)
		if err != nil {
			return steprunner.Outcome{}, err
		}
		ref.ID = plan.ID
		return steprunner.Outcome{Value: viewOf(plan, ""), Count: 1}, nil
	})
}

// projectArg is the project the call names, for the audit row.
func projectArg(in budgetInput) objectids.ProjectID {
	if in.ProjectID == nil {
		return objectids.ProjectID{}
	}
	return *in.ProjectID
}

// admitPlanEntry runs the admission function, as a plan of the entry, for an
// entry beyond the first of the call: the scope, the token rule, the elevation
// and the route permission decide again on that entry. A refusal is the same as
// the runner answers for the first.
func admitPlanEntry(ctx context.Context, facts steprunner.Facts, entry adminaccess.Action) *steprunner.Refused {
	refusal := adminaccess.Admit(ctx, adminaccess.AdmissionRequest{
		Method: entry.Method, Pattern: entry.Pattern, Entries: []adminaccess.Action{entry},
		Principal: facts.User, Resolution: &facts.Resolution, Plan: true,
		ElevationActive: func(context.Context) (bool, error) { return facts.Elevated, nil },
	})
	if refusal == nil {
		return nil
	}
	return &steprunner.Refused{
		Code: refusal.Code, Message: refusal.Message, Reason: steprunner.ReasonOf(refusal.Code), Status: refusal.HTTPStatus(),
	}
}

// planEntries are the action-table entries the input's steps will be, which the
// admission function decides on. A call whose input is not valid still names
// the project entry, so its refusal is audited on a route of the tool.
func planEntries(in budgetInput) []adminaccess.Action {
	table := adminaccess.ActionTable()
	var entries []adminaccess.Action
	add := func(pattern string) {
		if row, ok := table.Lookup(http.MethodPut, pattern, ""); ok {
			entries = append(entries, row)
		}
	}
	switch {
	case in.ProjectID != nil && in.UserID != nil:
		add(memberBudgetRoute)
	case in.ProjectID != nil:
		add(projectBudgetRoute)
	}
	if in.AlertDefaults != nil {
		add(budgetAlertsRoute)
	}
	if len(entries) == 0 {
		add(projectBudgetRoute)
	}
	return entries
}

// budgetParams is what a step keeps while its plan is open: the target and the
// body the PUT will be given, which names no secret.
type budgetParams struct {
	ProjectID objectids.ProjectID `json:"project_id,omitzero"`
	UserID    objectids.UserID    `json:"user_id,omitzero"`
	Body      json.RawMessage     `json:"body,omitempty"`
	// Base is the state hash of the row the plan was built from (the row the
	// body was merged over). It holds no secret. The plan's own hash is pinned
	// to it when the plan is stored, and the write is conditional on it.
	Base   string                            `json:"base,omitempty"`
	Alerts *gateway.BudgetAlertUpdateRequest `json:"alerts,omitempty"`
}

// mergedBody is the body of the PUT: the stored values with the change laid
// over them. The limit is always written (null is "no ceiling"), and the
// threshold only when the call named one, so the statement keeps the stored one.
type mergedBody struct {
	MonthlyLimit json.RawMessage `json:"monthly_limit"`
	Enabled      bool            `json:"enabled"`
	SoftAlertPct *int            `json:"soft_alert_pct,omitempty"`
}

func (d BudgetDeps) makePlan(ctx context.Context, person steprunner.Person, in budgetInput, arguments json.RawMessage) (plans.Plan, error) {
	var (
		steps   []plans.StepSpec
		diff    []plans.DiffField
		summary []string
	)
	if in.ProjectID != nil {
		step, fields, sentence, err := d.budgetStep(ctx, in)
		if err != nil {
			return plans.Plan{}, err
		}
		if step != nil {
			for i := range fields {
				fields[i].Step = len(steps)
			}
			steps, diff, summary = append(steps, *step), append(diff, fields...), append(summary, sentence)
		}
	}
	if in.AlertDefaults != nil {
		step, fields, sentence, err := d.alertStep(ctx, in)
		if err != nil {
			return plans.Plan{}, err
		}
		if step != nil {
			for i := range fields {
				fields[i].Step = len(steps)
			}
			steps, diff, summary = append(steps, *step), append(diff, fields...), append(summary, sentence)
		}
	}
	if len(steps) == 0 {
		// Everything asked for is stored already: there is nothing to plan.
		return plans.Plan{}, &ArgumentError{Argument: "change"}
	}
	plan, _, err := d.Plans.Create(pinned(ctx), plans.NewPlan{
		Person: person, Tool: ToolPlanSetBudget, Input: canonicalJSON(arguments),
		Summary: strings.Join(summary, " "), Steps: steps, Diff: diff, Target: budgetTarget(in),
	})
	if err != nil {
		return plans.Plan{}, planFailureOf(err)
	}
	return plan, nil
}

// budgetTarget is what the plan changes, for its page. The platform-wide alert
// defaults reach projects nobody counted: their number stays unknown.
func budgetTarget(in budgetInput) plans.Target {
	if in.ProjectID == nil {
		return plans.Target{Name: "budget alert defaults"}
	}
	target := plans.Target{Name: fmt.Sprintf("project %s", *in.ProjectID)}
	if in.AlertDefaults == nil {
		one := 1
		target.Projects = &one
		if in.UserID != nil {
			target.People = &one
		}
	}
	return target
}

func canonicalJSON(raw json.RawMessage) json.RawMessage {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return json.RawMessage(`{}`)
	}
	encoded, _ := json.Marshal(value)
	return encoded
}

func rawNumber(text *string) json.RawMessage {
	if text == nil {
		return json.RawMessage("null")
	}
	return json.RawMessage(normalLimit(*text))
}

func jsonOf(value any) json.RawMessage {
	encoded, _ := json.Marshal(value)
	return encoded
}

// budgetStep reads the stored row and plans the change to it. It answers no step
// when the row already holds everything asked for.
func (d BudgetDeps) budgetStep(ctx context.Context, in budgetInput) (*plans.StepSpec, []plans.DiffField, string, error) {
	projectID := *in.ProjectID
	if found, err := d.Budgets.ProjectExists(ctx, projectID); err != nil {
		return nil, nil, "", err
	} else if !found {
		return nil, nil, "", &ArgumentError{Argument: "project_id"}
	}
	member := in.UserID != nil
	var (
		stored budgets.Authored
		err    error
	)
	if member {
		if found, err := d.Budgets.UserExists(ctx, *in.UserID); err != nil {
			return nil, nil, "", err
		} else if !found {
			return nil, nil, "", &ArgumentError{Argument: "user_id"}
		}
		stored, err = d.Budgets.AuthoredMember(ctx, projectID, *in.UserID)
	} else {
		stored, err = d.Budgets.AuthoredProject(ctx, projectID)
	}
	if err != nil {
		return nil, nil, "", err
	}
	merged := mergedBody{MonthlyLimit: rawNumber(stored.MonthlyLimit), Enabled: stored.Enabled}
	var fields []plans.DiffField
	var changed []string
	if in.MonthlyLimit != nil {
		after := json.RawMessage("null")
		if text := strings.TrimSpace(string(in.MonthlyLimit)); text != "null" {
			after = json.RawMessage(normalLimit(text))
		}
		if !bytes.Equal(after, merged.MonthlyLimit) {
			fields = append(fields, plans.DiffField{Field: "monthly_limit", Before: merged.MonthlyLimit, After: after})
			changed = append(changed, "the monthly limit "+limitWords(after))
		}
		merged.MonthlyLimit = after
	}
	if in.Enabled != nil {
		if *in.Enabled != merged.Enabled {
			fields = append(fields, plans.DiffField{Field: "enabled", Before: jsonOf(merged.Enabled), After: jsonOf(*in.Enabled)})
			changed = append(changed, map[bool]string{true: "enforcement on", false: "enforcement off (exempt)"}[*in.Enabled])
		}
		merged.Enabled = *in.Enabled
	}
	if in.SoftAlertPct != nil {
		before := json.RawMessage("null")
		if stored.SoftAlertPct != nil {
			before = jsonOf(*stored.SoftAlertPct)
		}
		if stored.SoftAlertPct == nil || *stored.SoftAlertPct != *in.SoftAlertPct {
			fields = append(fields, plans.DiffField{Field: "soft_alert_pct", Before: before, After: jsonOf(*in.SoftAlertPct)})
			changed = append(changed, fmt.Sprintf("the soft alert at %d%%", *in.SoftAlertPct))
		}
		merged.SoftAlertPct = in.SoftAlertPct
	}
	if len(fields) == 0 {
		return nil, nil, "", nil
	}
	params := budgetParams{ProjectID: projectID, Body: jsonOf(merged)}
	if member {
		params.Base = memberHash(projectID, *in.UserID, stored)
	} else {
		params.Base = projectHash(projectID, stored)
	}
	// The body is checked by the validation the route runs, now, so that a plan
	// that could not be applied is not made.
	write, err := budgets.ParseWrite(bytes.NewReader(params.Body))
	if err == nil && member {
		params.UserID = *in.UserID
		err = write.ForMember()
	}
	if err != nil {
		return nil, nil, "", &ArgumentError{Argument: "monthly_limit"}
	}
	kind, entry, target := KindBudgetProject, SetBudgetDecl.entry(projectBudgetRoute), fmt.Sprintf("project %s", projectID)
	if member {
		kind, entry, target = KindBudgetMember, SetBudgetDecl.entry(memberBudgetRoute), fmt.Sprintf("member %s of project %s", *in.UserID, projectID)
	}
	sentence := fmt.Sprintf("Set %s of %s.", strings.Join(changed, ", "), target)
	step, err := SetBudgetDecl.Spec(kind, entry, jsonOf(params), sentence)
	if err != nil {
		return nil, nil, "", err
	}
	return &step, fields, sentence, nil
}

func limitWords(raw json.RawMessage) string {
	if string(raw) == "null" {
		return "removed (no ceiling)"
	}
	return "to " + string(raw) + " USD"
}

// alertStep plans the platform-wide soft-alert change.
func (d BudgetDeps) alertStep(ctx context.Context, in budgetInput) (*plans.StepSpec, []plans.DiffField, string, error) {
	stored, err := d.Alerts.Get(ctx)
	if err != nil {
		return nil, nil, "", err
	}
	request := gateway.BudgetAlertUpdateRequest{}
	var fields []plans.DiffField
	var changed []string
	if want := in.AlertDefaults.Enabled; want != nil && *want != stored.Enabled {
		request.Enabled = want
		fields = append(fields, plans.DiffField{Field: "alert_defaults.enabled", Before: jsonOf(stored.Enabled), After: jsonOf(*want)})
		changed = append(changed, map[bool]string{true: "soft alerts on", false: "soft alerts off"}[*want])
	}
	if want := in.AlertDefaults.ThresholdPct; want != nil && *want != stored.ThresholdPct {
		request.ThresholdPct = want
		fields = append(fields, plans.DiffField{Field: "alert_defaults.threshold_pct", Before: jsonOf(stored.ThresholdPct), After: jsonOf(*want)})
		changed = append(changed, fmt.Sprintf("the default threshold at %d%%", *want))
	}
	if len(fields) == 0 {
		return nil, nil, "", nil
	}
	if err := request.Validate(); err != nil {
		return nil, nil, "", &ArgumentError{Argument: "alert_defaults"}
	}
	sentence := "Set " + strings.Join(changed, ", ") + " for the whole platform."
	step, err := SetBudgetDecl.Spec(KindBudgetAlerts, SetBudgetDecl.entry(budgetAlertsRoute), jsonOf(budgetParams{Alerts: &request, Base: alertHash(stored)}), sentence)
	if err != nil {
		return nil, nil, "", err
	}
	return &step, fields, sentence, nil
}

/* ── the step kinds ─────────────────────────────────────────────────────── */

// BudgetKinds are the step kinds of plan_set_budget: the state hash that makes a
// plan stale when the row changes, and the function that writes it.
func BudgetKinds(deps BudgetDeps) []plans.Kind {
	return []plans.Kind{
		{Name: KindBudgetProject, State: deps.projectState, Run: deps.runProject, Project: projectOf},
		{Name: KindBudgetMember, State: deps.memberState, Run: deps.runMember, Project: projectOf},
		{Name: KindBudgetAlerts, State: deps.alertState, Run: deps.runAlerts},
	}
}

func readParams(raw json.RawMessage) (budgetParams, error) {
	var params budgetParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return params, fmt.Errorf("the input of a budget step is not valid: %w", err)
	}
	return params, nil
}

// stateHash is a hash of the values a step rests on. It holds no secret: a
// budget is a number.
func stateHash(kind string, parts ...string) string {
	sum := sha256.Sum256([]byte(kind + "\x00" + strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func authoredParts(row budgets.Authored) []string {
	limit, soft, failMode := "none", "inherit", "inherit"
	if row.MonthlyLimit != nil {
		limit = normalLimit(*row.MonthlyLimit)
	}
	if row.SoftAlertPct != nil {
		soft = strconv.Itoa(*row.SoftAlertPct)
	}
	if row.NatsFailMode != nil {
		failMode = *row.NatsFailMode
	}
	return []string{strconv.FormatBool(row.Exists), limit, strconv.FormatBool(row.Enabled), soft, row.BudgetPeriod, failMode}
}

func projectHash(projectID objectids.ProjectID, row budgets.Authored) string {
	return stateHash(KindBudgetProject, append([]string{projectID.String()}, authoredParts(row)...)...)
}

func memberHash(projectID objectids.ProjectID, userID objectids.UserID, row budgets.Authored) string {
	return stateHash(KindBudgetMember, append([]string{projectID.String(), userID.String()}, authoredParts(row)...)...)
}

func alertHash(row gateway.BudgetAlertConfig) string {
	return stateHash(KindBudgetAlerts, strconv.FormatBool(row.Enabled), strconv.Itoa(row.ThresholdPct))
}

// buildingKey marks the context of plans.Create. While a plan is being stored
// its step's state is the row the plan was BUILT from (params.Base), not the row
// as it is now: a change between the two reads is then caught at apply, not
// frozen into the hash and reverted by the write.
type buildingKey struct{}

// pinned is ctx for plans.Create.
func pinned(ctx context.Context) context.Context { return context.WithValue(ctx, buildingKey{}, true) }

func building(ctx context.Context) bool { v, _ := ctx.Value(buildingKey{}).(bool); return v }

func (d BudgetDeps) projectState(ctx context.Context, raw json.RawMessage) (string, error) {
	params, err := readParams(raw)
	if err != nil {
		return "", err
	}
	if building(ctx) {
		return params.Base, nil
	}
	row, err := d.Budgets.AuthoredProject(ctx, params.ProjectID)
	if err != nil {
		return "", err
	}
	return projectHash(params.ProjectID, row), nil
}

func (d BudgetDeps) memberState(ctx context.Context, raw json.RawMessage) (string, error) {
	params, err := readParams(raw)
	if err != nil {
		return "", err
	}
	if building(ctx) {
		return params.Base, nil
	}
	row, err := d.Budgets.AuthoredMember(ctx, params.ProjectID, params.UserID)
	if err != nil {
		return "", err
	}
	return memberHash(params.ProjectID, params.UserID, row), nil
}

func (d BudgetDeps) alertState(ctx context.Context, raw json.RawMessage) (string, error) {
	if building(ctx) {
		params, err := readParams(raw)
		if err != nil {
			return "", err
		}
		return params.Base, nil
	}
	row, err := d.Alerts.Get(ctx)
	if err != nil {
		return "", err
	}
	return alertHash(row), nil
}

// changedMeanwhile is what a step answers when the row is no longer the one its
// plan was built from: the registered stale code.
func changedMeanwhile(err error) error {
	if errors.Is(err, budgets.ErrChanged) || errors.Is(err, gateway.ErrAlertsChanged) {
		return faults.New(faults.AdminMcpPlanStale, err)
	}
	return err
}

// projectOf is the project a step touches, for the audit row.
func projectOf(raw json.RawMessage) objectids.ProjectID {
	params, err := readParams(raw)
	if err != nil {
		return objectids.ProjectID{}
	}
	return params.ProjectID
}

func (d BudgetDeps) runProject(ctx context.Context, _ steprunner.Facts, raw json.RawMessage) (plans.StepResult, error) {
	params, err := readParams(raw)
	if err != nil {
		return plans.StepResult{}, err
	}
	write, err := budgets.ParseWrite(bytes.NewReader(params.Body))
	if err != nil {
		return plans.StepResult{}, err
	}
	same := func(row budgets.Authored) bool { return projectHash(params.ProjectID, row) == params.Base }
	if err := d.Budgets.SaveProjectIf(ctx, params.ProjectID, write, same); err != nil {
		return plans.StepResult{}, changedMeanwhile(err)
	}
	return plans.StepResult{ID: "project:" + params.ProjectID.String()}, nil
}

func (d BudgetDeps) runMember(ctx context.Context, _ steprunner.Facts, raw json.RawMessage) (plans.StepResult, error) {
	params, err := readParams(raw)
	if err != nil {
		return plans.StepResult{}, err
	}
	write, err := budgets.ParseWrite(bytes.NewReader(params.Body))
	if err == nil {
		err = write.ForMember()
	}
	if err != nil {
		return plans.StepResult{}, err
	}
	same := func(row budgets.Authored) bool {
		return memberHash(params.ProjectID, params.UserID, row) == params.Base
	}
	if err := d.Budgets.SaveMemberIf(ctx, params.ProjectID, params.UserID, write, same); err != nil {
		return plans.StepResult{}, changedMeanwhile(err)
	}
	return plans.StepResult{ID: fmt.Sprintf("member:%s:%s", params.ProjectID, params.UserID)}, nil
}

func (d BudgetDeps) runAlerts(ctx context.Context, _ steprunner.Facts, raw json.RawMessage) (plans.StepResult, error) {
	params, err := readParams(raw)
	if err != nil {
		return plans.StepResult{}, err
	}
	if params.Alerts == nil {
		return plans.StepResult{}, errors.New("the input of an alert step names no alert change")
	}
	if err := params.Alerts.Validate(); err != nil {
		return plans.StepResult{}, err
	}
	same := func(row gateway.BudgetAlertConfig) bool { return alertHash(row) == params.Base }
	if _, err := d.Alerts.UpdateIf(ctx, *params.Alerts, same); err != nil {
		return plans.StepResult{}, changedMeanwhile(err)
	}
	return plans.StepResult{ID: "alert_defaults"}, nil
}
