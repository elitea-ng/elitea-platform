package adminmcp

// plan_set_budget over doubles (ADR-0064 decision 3; story M1.5, issue 3822).
// The Postgres-backed tests of the same story are in internal/api
// (admin_mcp_set_budget_postgres_integration_test.go).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/gateway"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/budgets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

var (
	p12 = objectids.ProjectIDFromTestNumber(12)
	p99 = objectids.ProjectIDFromTestNumber(99)
)

// memberKey names a member row of a project.
type memberKey struct {
	project objectids.ProjectID
	user    objectids.UserID
}

// fakeBudgets is the stored budget rows of two scopes, and a record of what was
// written.
type fakeBudgets struct {
	projects map[objectids.ProjectID]budgets.Authored
	members  map[memberKey]budgets.Authored
	users    map[objectids.UserID]bool
	saved    []string
	reads    int
	// afterRead runs once, after the first read of a project row: a change made
	// by someone else between two reads.
	afterRead func()
}

func newFakeBudgets() *fakeBudgets {
	return &fakeBudgets{
		projects: map[objectids.ProjectID]budgets.Authored{p12: {BudgetPeriod: "monthly", Enabled: true}},
		members:  map[memberKey]budgets.Authored{},
		users:    map[objectids.UserID]bool{objectids.UserIDFromTestNumber(34): true},
	}
}

func (f *fakeBudgets) AuthoredProject(_ context.Context, id objectids.ProjectID) (budgets.Authored, error) {
	f.reads++
	row := f.projects[id]
	if hook := f.afterRead; hook != nil {
		f.afterRead = nil
		hook()
	}
	return row, nil
}

func (f *fakeBudgets) AuthoredMember(_ context.Context, project objectids.ProjectID, user objectids.UserID) (budgets.Authored, error) {
	f.reads++
	row, ok := f.members[memberKey{project, user}]
	if !ok {
		row = budgets.Authored{Enabled: true}
	}
	return row, nil
}

func (f *fakeBudgets) ProjectExists(_ context.Context, id objectids.ProjectID) (bool, error) {
	_, ok := f.projects[id]
	return ok, nil
}

func (f *fakeBudgets) UserExists(_ context.Context, id objectids.UserID) (bool, error) {
	return f.users[id], nil
}

func (f *fakeBudgets) SaveProjectIf(_ context.Context, id objectids.ProjectID, _ budgets.Write, same func(budgets.Authored) bool) error {
	if !same(f.projects[id]) {
		return budgets.ErrChanged
	}
	f.saved = append(f.saved, "project")
	return nil
}

func (f *fakeBudgets) SaveMemberIf(_ context.Context, project objectids.ProjectID, user objectids.UserID, _ budgets.Write, same func(budgets.Authored) bool) error {
	row, ok := f.members[memberKey{project, user}]
	if !ok {
		row = budgets.Authored{Enabled: true}
	}
	if !same(row) {
		return budgets.ErrChanged
	}
	f.saved = append(f.saved, "member")
	return nil
}

type fakeAlerts struct {
	config  gateway.BudgetAlertConfig
	updates []gateway.BudgetAlertUpdateRequest
}

func (f *fakeAlerts) Get(context.Context) (gateway.BudgetAlertConfig, error) { return f.config, nil }

func (f *fakeAlerts) UpdateIf(_ context.Context, req gateway.BudgetAlertUpdateRequest, same func(gateway.BudgetAlertConfig) bool) (gateway.BudgetAlertConfig, error) {
	if !same(f.config) {
		return gateway.BudgetAlertConfig{}, gateway.ErrAlertsChanged
	}
	f.updates = append(f.updates, req)
	return f.config, nil
}

type fakeMaker struct {
	made []plans.NewPlan
	err  error
	// stateOf, when set, stores the state hash of each step as plans.Create does:
	// from the kind's State function, with the context Create was given.
	stateOf func(ctx context.Context, kind string, params json.RawMessage) string
	stored  []string
}

func (f *fakeMaker) Create(ctx context.Context, in plans.NewPlan) (plans.Plan, bool, error) {
	if f.err != nil {
		return plans.Plan{}, false, f.err
	}
	if in.Target.Name == "" {
		// Every plan tool names what its plan is about: the person of the console
		// reads it to apply the plan (ADR-0064 section 4).
		panic("the plan of " + in.Tool + " names no target")
	}
	f.made = append(f.made, in)
	if f.stateOf != nil {
		for _, step := range in.Steps {
			f.stored = append(f.stored, f.stateOf(ctx, step.Kind, step.Params))
		}
	}
	level, console := LevelOfSpecs(in.Steps)
	return plans.Plan{
		ID: planID, State: plans.StateReady, Level: level, ConsoleOnly: console, Tool: in.Tool, Summary: in.Summary,
		ConsoleURL: "https://console.test/admin/plans/" + planID, ExpiresAt: time.Now().Add(time.Minute), Diff: json.RawMessage(`[]`),
	}, true, nil
}

// LevelOfSpecs is the level of a plan of these steps.
func LevelOfSpecs(steps []plans.StepSpec) (plans.Level, bool) {
	level, console := plans.LevelNone, false
	for _, step := range steps {
		l, c := plans.LevelFor(step)
		console = console || c
		if l != plans.LevelNone && level == plans.LevelNone {
			level = l
		}
	}
	return level, console
}

type budgetRig struct {
	*handRig
	budgets *fakeBudgets
	alerts  *fakeAlerts
	maker   *fakeMaker
	writes  bool
	tool    Tool
}

func newBudgetRig(t *testing.T) *budgetRig {
	t.Helper()
	r := &budgetRig{handRig: newHandRig(), budgets: newFakeBudgets(), alerts: &fakeAlerts{config: gateway.BudgetAlertConfig{Enabled: true, ThresholdPct: 80}},
		maker: &fakeMaker{}, writes: true}
	r.resolution.Permissions = []string{adminaccess.ModelsAdminProjectBudgetsEdit, adminaccess.LLMAlertsManage}
	r.tool = BudgetTools(BudgetDeps{
		Runner: r.runner, Plans: r.maker, Budgets: r.budgets, Alerts: r.alerts, Writes: func(context.Context) bool { return r.writes },
	})[0]
	return r
}

func readScope(permission string) string {
	row, _ := adminaccess.Lookup(permission)
	return adminaccess.AgentScopeName(row.Area, adminaccess.ScopeRead)
}

func (r *budgetRig) call(t *testing.T, arguments string, scopes ...string) (map[string]any, error) {
	t.Helper()
	if len(scopes) == 0 {
		scopes = []string{readScope(adminaccess.ModelsAdminProjectBudgetsEdit)}
	}
	got, err := r.tool.Run(context.Background(), userWith(scopes), json.RawMessage(arguments))
	if err != nil {
		return nil, err
	}
	encoded, _ := json.Marshal(got)
	var out map[string]any
	_ = json.Unmarshal(encoded, &out)
	return out, nil
}

func argumentOf(err error) string {
	var invalid *ArgumentError
	if errors.As(err, &invalid) {
		return invalid.Argument
	}
	return "<" + errString(err) + ">"
}

func errString(err error) string {
	if err == nil {
		return "no error"
	}
	return err.Error()
}

// A plan that sets a project's limit and alert threshold: one step on the
// project entry, level none, a diff of what changes, the server's own summary.
func TestPlanSetBudgetMakesAPlanOfOneStepWithADiffAndNoConfirmation(t *testing.T) {
	r := newBudgetRig(t)
	out, err := r.call(t, `{"project_id":"00000000-0000-0000-0000-000000000012","monthly_limit":250.5,"soft_alert_pct":75}`)
	if err != nil {
		t.Fatal(err)
	}
	if out["plan_id"] != planID || out["level"] != "none" || out["console_only"] != false || out["console_url"] == "" {
		t.Fatalf("%v", out)
	}
	if len(r.maker.made) != 1 {
		t.Fatalf("%d plans", len(r.maker.made))
	}
	made := r.maker.made[0]
	if made.Tool != ToolPlanSetBudget || len(made.Steps) != 1 || made.Steps[0].Kind != KindBudgetProject || made.Steps[0].GrantsAccess {
		t.Fatalf("%+v", made)
	}
	entry := made.Steps[0].Entries[0]
	if entry.Method != http.MethodPut || entry.Pattern != projectBudgetRoute || entry.Permission != adminaccess.ModelsAdminProjectBudgetsEdit {
		t.Fatalf("the step is on %s %s", entry.Method, entry.Pattern)
	}
	// The body the PUT will be given: the merged values, two decimals.
	var params budgetParams
	if err := json.Unmarshal(made.Steps[0].Params, &params); err != nil || params.ProjectID != p12 {
		t.Fatalf("%s %v", made.Steps[0].Params, err)
	}
	if string(params.Body) != `{"monthly_limit":250.50,"enabled":true,"soft_alert_pct":75}` {
		t.Fatalf("body %s", params.Body)
	}
	fields := map[string]string{}
	for _, field := range made.Diff {
		fields[field.Field] = string(field.Before) + "->" + string(field.After)
		if field.Redaction != plans.RedactNone {
			t.Errorf("%s is redacted", field.Field)
		}
	}
	if fields["monthly_limit"] != "null->250.50" || fields["soft_alert_pct"] != "null->75" || len(fields) != 2 {
		t.Fatalf("diff %v", fields)
	}
	if !strings.Contains(made.Summary, "project "+p12.String()) || strings.Contains(made.Summary, "@") {
		t.Fatalf("summary %q", made.Summary)
	}
	if len(r.budgets.saved) != 0 || len(r.alerts.updates) != 0 {
		t.Fatal("planning wrote")
	}
}

// Planning is read only: whatever the input, nothing is saved and the only
// reads are of the platform's own rows (the doubles are the whole of what the
// tool can reach).
func TestPlanSetBudgetOnlyReadsWhilePlanning(t *testing.T) {
	r := newBudgetRig(t)
	limit := "100.00"
	r.budgets.projects[p12] = budgets.Authored{Exists: true, MonthlyLimit: &limit, Enabled: true, BudgetPeriod: "monthly"}
	for _, arguments := range []string{
		`{"project_id":"00000000-0000-0000-0000-000000000012","monthly_limit":null}`,
		`{"project_id":"00000000-0000-0000-0000-000000000012","user_id":"00000000-0000-0000-0000-000000000034","enabled":false}`,
		`{"alert_defaults":{"enabled":false,"threshold_pct":60}}`,
		`{"project_id":"00000000-0000-0000-0000-000000000012","enabled":false,"alert_defaults":{"threshold_pct":60}}`,
	} {
		if _, err := r.call(t, arguments, readScope(adminaccess.ModelsAdminProjectBudgetsEdit), readScope(adminaccess.LLMAlertsManage)); err != nil {
			t.Fatalf("%s: %v", arguments, err)
		}
	}
	if len(r.budgets.saved) != 0 || len(r.alerts.updates) != 0 {
		t.Fatalf("saved %v updates %v", r.budgets.saved, r.alerts.updates)
	}
}

// A field that is left out keeps what is stored, and null removes the ceiling:
// a call that only moves the threshold must not erase the limit the PUT would
// replace.
func TestAFieldLeftOutKeepsTheStoredValue(t *testing.T) {
	r := newBudgetRig(t)
	limit := "100.00"
	soft := 60
	r.budgets.projects[p12] = budgets.Authored{Exists: true, MonthlyLimit: &limit, Enabled: false, SoftAlertPct: &soft, BudgetPeriod: "monthly"}
	if _, err := r.call(t, `{"project_id":"00000000-0000-0000-0000-000000000012","soft_alert_pct":90}`); err != nil {
		t.Fatal(err)
	}
	var params budgetParams
	_ = json.Unmarshal(r.maker.made[0].Steps[0].Params, &params)
	if string(params.Body) != `{"monthly_limit":100.00,"enabled":false,"soft_alert_pct":90}` {
		t.Fatalf("body %s", params.Body)
	}
	if _, err := r.call(t, `{"project_id":"00000000-0000-0000-0000-000000000012","monthly_limit":null}`); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(r.maker.made[1].Steps[0].Params, &params)
	if string(params.Body) != `{"monthly_limit":null,"enabled":false}` {
		t.Fatalf("body %s", params.Body)
	}
}

// The member and the alert step are on their own entries, in that order, with
// their own kinds; the member step carries no project-only field.
func TestAMemberAndAnAlertStepAreOnTheirOwnEntries(t *testing.T) {
	r := newBudgetRig(t)
	both := []string{readScope(adminaccess.ModelsAdminProjectBudgetsEdit), readScope(adminaccess.LLMAlertsManage)}
	if _, err := r.call(t, `{"project_id":"00000000-0000-0000-0000-000000000012","user_id":"00000000-0000-0000-0000-000000000034","monthly_limit":40,"alert_defaults":{"enabled":false}}`, both...); err != nil {
		t.Fatal(err)
	}
	steps := r.maker.made[0].Steps
	if len(steps) != 2 || steps[0].Kind != KindBudgetMember || steps[1].Kind != KindBudgetAlerts {
		t.Fatalf("%+v", steps)
	}
	if steps[0].Entries[0].Pattern != memberBudgetRoute || steps[1].Entries[0].Pattern != budgetAlertsRoute ||
		steps[1].Entries[0].Permission != adminaccess.LLMAlertsManage {
		t.Fatalf("%+v", steps)
	}
	var params budgetParams
	_ = json.Unmarshal(steps[0].Params, &params)
	if params.UserID != objectids.UserIDFromTestNumber(34) || strings.Contains(string(params.Body), "budget_period") || strings.Contains(string(params.Body), "nats") {
		t.Fatalf("%+v %s", params, params.Body)
	}
	diff := map[int][]string{}
	for _, field := range r.maker.made[0].Diff {
		diff[field.Step] = append(diff[field.Step], field.Field)
	}
	if len(diff[0]) != 1 || diff[0][0] != "monthly_limit" || len(diff[1]) != 1 || diff[1][0] != "alert_defaults.enabled" {
		t.Fatalf("diff %v", diff)
	}
}

// Input that cannot be a plan is refused with the name of the argument, before
// anything is stored.
func TestInputThatCannotBeAPlanIsRefusedNamingTheArgument(t *testing.T) {
	r := newBudgetRig(t)
	both := []string{readScope(adminaccess.ModelsAdminProjectBudgetsEdit), readScope(adminaccess.LLMAlertsManage)}
	cases := map[string]string{
		`{}`: "change",
		`{"project_id":"00000000-0000-0000-0000-000000000012"}`: "change",
		`{"monthly_limit":10}`: "project_id",
		`{"user_id":"00000000-0000-0000-0000-000000000034","alert_defaults":{"enabled":true}}`:                                     "user_id",
		`{"project_id":0,"monthly_limit":1}`:                                                                                       "project_id",
		`{"project_id":12,"monthly_limit":1}`:                                                                                      "project_id",
		`{"project_id":"12","monthly_limit":1}`:                                                                                    "project_id",
		`{"project_id":"00000000-0000-0000-0000-000000000000","monthly_limit":1}`:                                                  "project_id",
		`{"project_id":"00000000-0000-0000-0000-00000000000A","monthly_limit":1}`:                                                  "project_id",
		`{"project_id":"00000000-0000-0000-0000-000000000099","monthly_limit":1}`:                                                  "project_id",
		`{"project_id":"00000000-0000-0000-0000-000000000012","user_id":"00000000-0000-0000-0000-000000000099","monthly_limit":1}`: "user_id",
		`{"project_id":"00000000-0000-0000-0000-000000000012","monthly_limit":-1}`:                                                 "monthly_limit",
		`{"project_id":"00000000-0000-0000-0000-000000000012","monthly_limit":1.234}`:                                              "monthly_limit",
		`{"project_id":"00000000-0000-0000-0000-000000000012","monthly_limit":1e3}`:                                                "monthly_limit",
		`{"project_id":"00000000-0000-0000-0000-000000000012","monthly_limit":12345678901}`:                                        "monthly_limit",
		`{"project_id":"00000000-0000-0000-0000-000000000012","monthly_limit":"10"}`:                                               "monthly_limit",
		`{"project_id":"00000000-0000-0000-0000-000000000012","soft_alert_pct":0}`:                                                 "soft_alert_pct",
		`{"project_id":"00000000-0000-0000-0000-000000000012","soft_alert_pct":101}`:                                               "soft_alert_pct",
		`{"alert_defaults":{}}`:                                                                    "alert_defaults",
		`{"alert_defaults":{"threshold_pct":0}}`:                                                   "alert_defaults",
		`{"project_id":"00000000-0000-0000-0000-000000000012","currency":"EUR"}`:                   "",
		`{"project_id":"00000000-0000-0000-0000-000000000012","budget_period":"weekly"}`:           "",
		`{"project_id":"00000000-0000-0000-0000-000000000012","enabled":true}`:                     "change",
		`{"project_id":"00000000-0000-0000-0000-000000000012","alert_defaults":{"enabled":false}}`: "project_id",
		`{"project_id":"00000000-0000-0000-0000-000000000012","soft_alert_pct":80,"unknown":true}`: "",
		`not json`: "",
	}
	for arguments, want := range cases {
		_, err := r.call(t, arguments, both...)
		if got := argumentOf(err); got != want {
			t.Errorf("%s: refused as %q, want %q", arguments, got, want)
		}
	}
	if len(r.maker.made) != 0 {
		t.Fatalf("%d plans were made from input that is refused", len(r.maker.made))
	}
}

// A call that changes nothing is not a plan.
func TestACallThatChangesNothingIsNotAPlan(t *testing.T) {
	r := newBudgetRig(t)
	limit := "100.00"
	r.budgets.projects[p12] = budgets.Authored{Exists: true, MonthlyLimit: &limit, Enabled: true, BudgetPeriod: "monthly"}
	if _, err := r.call(t, `{"project_id":"00000000-0000-0000-0000-000000000012","monthly_limit":100,"enabled":true}`); argumentOf(err) != "change" {
		t.Fatalf("%v", err)
	}
	if len(r.maker.made) != 0 {
		t.Fatal("a plan was made")
	}
}

// V4, the plan half: a token that holds only the read scope of the area plans.
// A token without even that is not offered the tool, and a person without the
// permission of the step cannot plan it.
func TestAReadScopeIsEnoughToPlanAndAnotherAreasScopeIsNot(t *testing.T) {
	r := newBudgetRig(t)
	if _, err := r.call(t, `{"project_id":"00000000-0000-0000-0000-000000000012","monthly_limit":5}`); err != nil {
		t.Fatalf("the read scope: %v", err)
	}
	if !r.tool.openTo([]string{readScope(adminaccess.ModelsAdminProjectBudgetsEdit)}) {
		t.Error("the read scope of the area does not open the tool")
	}
	people := adminaccess.AgentScopeName(adminaccess.AreaPeopleAccess, adminaccess.ScopeRead)
	if r.tool.openTo([]string{people}) || r.tool.openTo(nil) {
		t.Error("another area's scope opens the tool")
	}
	// The person lacks the alert permission, though the token has the scope: the
	// admission function refuses the step.
	r.resolution.Permissions = []string{adminaccess.ModelsAdminProjectBudgetsEdit}
	_, err := r.call(t, `{"alert_defaults":{"enabled":false}}`, readScope(adminaccess.LLMAlertsManage))
	var refused *steprunner.Refused
	if !errors.As(err, &refused) || refused.Code != "admin.permission_not_held" {
		t.Fatalf("a person without the permission: %v", err)
	}
}

// Writes off: the tool is hidden and its call is refused before it reads.
func TestPlanSetBudgetIsRefusedWhileWritesAreOff(t *testing.T) {
	r := newBudgetRig(t)
	r.writes = false
	_, err := r.call(t, `{"project_id":"00000000-0000-0000-0000-000000000012","monthly_limit":5}`)
	var refused *steprunner.Refused
	if !errors.As(err, &refused) || refused.Code != "admin_mcp.writes_disabled" {
		t.Fatalf("%v", err)
	}
	if r.budgets.reads != 0 || len(r.maker.made) != 0 {
		t.Fatal("the tool read or planned with writes off")
	}
	if !r.tool.Writes {
		t.Fatal("the tool is not marked as a writes tool, so it is listed with writes off")
	}
}

// The plan store's refusals reach the client as registered codes.
func TestPlanSetBudgetAnswersTheStoresRefusalsAsRegisteredCodes(t *testing.T) {
	r := newBudgetRig(t)
	for err, code := range map[error]string{
		plans.ErrNoAccess:                "admin.permission_not_held",
		&plans.CapError{Limit: 20}:       "admin_mcp.plan_cap_reached",
		&plans.RateError{Limit: "plans"}: "admin_mcp.plan_rate_limited",
	} {
		r.maker.err = err
		_, got := r.call(t, `{"project_id":"00000000-0000-0000-0000-000000000012","monthly_limit":5}`)
		var failure *PlanFailure
		if !errors.As(got, &failure) || string(failure.Code) != code {
			t.Errorf("%v: %v", err, got)
		}
	}
}

// The audit row of the call is the tool's, on the project entry, as a plan
// being created; the id of the plan is on it.
func TestThePlanCallWritesOneAuditRowWithThePlanID(t *testing.T) {
	r := newBudgetRig(t)
	r.audit.events = nil
	if _, err := r.call(t, `{"project_id":"00000000-0000-0000-0000-000000000012","monthly_limit":5}`); err != nil {
		t.Fatal(err)
	}
	if len(r.audit.events) != 1 {
		t.Fatalf("%d rows", len(r.audit.events))
	}
	event := r.audit.events[0]
	if event.Tool != ToolPlanSetBudget || event.PlanID != planID || event.Via != "mcp" || event.HTTPMethod != http.MethodPut ||
		event.HTTPRoute != projectBudgetRoute || !strings.Contains(event.Action, "create") {
		t.Fatalf("%+v", event)
	}
}

/* ── the step kinds ─────────────────────────────────────────────────────── */

func kindOf(t *testing.T, deps BudgetDeps, name string) plans.Kind {
	t.Helper()
	for _, kind := range BudgetKinds(deps) {
		if kind.Name == name {
			return kind
		}
	}
	t.Fatalf("no kind %s", name)
	return plans.Kind{}
}

// The state hash covers the stored row, so a budget changed meanwhile makes the
// plan stale, and an unrelated row does not.
func TestTheStateHashChangesWithTheStoredRowOnly(t *testing.T) {
	r := newBudgetRig(t)
	deps := BudgetDeps{Budgets: r.budgets, Alerts: r.alerts}
	params := json.RawMessage(`{"project_id":"00000000-0000-0000-0000-000000000012","body":{"monthly_limit":1}}`)
	hash := func(kind string, raw json.RawMessage) string {
		t.Helper()
		got, err := kindOf(t, deps, kind).State(context.Background(), raw)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	before := hash(KindBudgetProject, params)
	if hash(KindBudgetProject, params) != before {
		t.Fatal("the hash is not stable")
	}
	limit := "9.00"
	r.budgets.projects[p99] = budgets.Authored{Exists: true, MonthlyLimit: &limit}
	if hash(KindBudgetProject, params) != before {
		t.Fatal("another project's row changed the hash")
	}
	for name, change := range map[string]func(*budgets.Authored){
		"the limit":   func(a *budgets.Authored) { a.MonthlyLimit = &limit; a.Exists = true },
		"enabled":     func(a *budgets.Authored) { a.Enabled = false; a.Exists = true },
		"the alert":   func(a *budgets.Authored) { n := 50; a.SoftAlertPct = &n; a.Exists = true },
		"the period":  func(a *budgets.Authored) { a.BudgetPeriod = "weekly"; a.Exists = true },
		"a fail mode": func(a *budgets.Authored) { m := "fail_open"; a.NatsFailMode = &m; a.Exists = true },
	} {
		row := budgets.Authored{BudgetPeriod: "monthly", Enabled: true}
		change(&row)
		r.budgets.projects[p12] = row
		if hash(KindBudgetProject, params) == before {
			t.Errorf("a change of %s did not change the hash", name)
		}
	}
	member := json.RawMessage(`{"project_id":"00000000-0000-0000-0000-000000000012","user_id":"00000000-0000-0000-0000-000000000034","body":{}}`)
	mBefore := hash(KindBudgetMember, member)
	r.budgets.members[memberKey{p12, objectids.UserIDFromTestNumber(34)}] = budgets.Authored{Exists: true, MonthlyLimit: &limit, Enabled: true}
	if hash(KindBudgetMember, member) == mBefore {
		t.Error("a member row change did not change the hash")
	}
	aBefore := hash(KindBudgetAlerts, json.RawMessage(`{}`))
	r.alerts.config.ThresholdPct = 55
	if hash(KindBudgetAlerts, json.RawMessage(`{}`)) == aBefore {
		t.Error("the alert default changed and the hash did not")
	}
}

// A step writes through the budgets package's own validation: a body the route
// would refuse is refused by the step too, and nothing is saved.
func TestAStepWritesOnlyWhatTheRouteValidationAccepts(t *testing.T) {
	r := newBudgetRig(t)
	deps := BudgetDeps{Budgets: r.budgets, Alerts: r.alerts}
	run := func(kind, params string) error {
		_, err := kindOf(t, deps, kind).Run(context.Background(), steprunner.Facts{User: auth.User{}}, json.RawMessage(params))
		return err
	}
	if err := run(KindBudgetProject, `{"project_id":"00000000-0000-0000-0000-000000000012","body":{"monthly_limit":-5,"enabled":true}}`); err == nil {
		t.Error("a negative limit was written")
	}
	if err := run(KindBudgetProject, `{"project_id":"00000000-0000-0000-0000-000000000012","body":{"soft_alert_pct":200}}`); err == nil {
		t.Error("a threshold of 200 was written")
	}
	if err := run(KindBudgetMember, `{"project_id":"00000000-0000-0000-0000-000000000012","user_id":"00000000-0000-0000-0000-000000000034","body":{"budget_period":"monthly"}}`); err == nil {
		t.Error("a project-only field was written to a member")
	}
	if err := run(KindBudgetAlerts, `{"alerts":{"threshold_pct":0}}`); err == nil {
		t.Error("a threshold of 0 was written to the platform")
	}
	if err := run(KindBudgetAlerts, `{}`); err == nil {
		t.Error("an alert step with no change ran")
	}
	if len(r.budgets.saved) != 0 || len(r.alerts.updates) != 0 {
		t.Fatalf("saved %v updates %v", r.budgets.saved, r.alerts.updates)
	}
	projectBase := projectHash(p12, r.budgets.projects[p12])
	memberBase := memberHash(p12, objectids.UserIDFromTestNumber(34), budgets.Authored{Enabled: true})
	alertBase := alertHash(r.alerts.config)
	if err := run(KindBudgetProject, `{"project_id":"00000000-0000-0000-0000-000000000012","base":"`+projectBase+`","body":{"monthly_limit":10,"enabled":true}}`); err != nil {
		t.Fatal(err)
	}
	if err := run(KindBudgetMember, `{"project_id":"00000000-0000-0000-0000-000000000012","user_id":"00000000-0000-0000-0000-000000000034","base":"`+memberBase+`","body":{"monthly_limit":3,"enabled":true}}`); err != nil {
		t.Fatal(err)
	}
	if err := run(KindBudgetAlerts, `{"base":"`+alertBase+`","alerts":{"threshold_pct":60}}`); err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.budgets.saved, ",") != "project,member" || len(r.alerts.updates) != 1 {
		t.Fatalf("saved %v updates %v", r.budgets.saved, r.alerts.updates)
	}
}

// The merged body is checked by the route's validation while planning, so a
// plan that could not be applied is never made.
func TestTheBodyOfAPlanPassesTheRouteValidation(t *testing.T) {
	r := newBudgetRig(t)
	if _, err := r.call(t, `{"project_id":"00000000-0000-0000-0000-000000000012","monthly_limit":99.99,"enabled":false,"soft_alert_pct":100}`); err != nil {
		t.Fatal(err)
	}
	var params budgetParams
	_ = json.Unmarshal(r.maker.made[0].Steps[0].Params, &params)
	if _, err := budgets.ParseWrite(bytes.NewReader(params.Body)); err != nil {
		t.Fatalf("the body of the plan is refused by the route's validation: %v", err)
	}
}

// A change made between the read a plan is built from and the read that stores
// its state hash is not frozen into the hash: the hash is the row the plan was
// built from, so the apply finds the row changed and the plan stale.
func TestAChangeBetweenThePlanReadAndTheStateReadMakesThePlanStale(t *testing.T) {
	r := newBudgetRig(t)
	deps := BudgetDeps{Budgets: r.budgets, Alerts: r.alerts}
	r.maker.stateOf = func(ctx context.Context, kind string, params json.RawMessage) string {
		got, err := kindOf(t, deps, kind).State(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	limit := "7.00"
	r.budgets.afterRead = func() {
		r.budgets.projects[p12] = budgets.Authored{Exists: true, MonthlyLimit: &limit, Enabled: true, BudgetPeriod: "monthly"}
	}
	if _, err := r.call(t, `{"project_id":"00000000-0000-0000-0000-000000000012","soft_alert_pct":60}`); err != nil {
		t.Fatal(err)
	}
	step := r.maker.made[0].Steps[0]
	now, err := kindOf(t, deps, step.Kind).State(context.Background(), step.Params)
	if err != nil {
		t.Fatal(err)
	}
	if now == r.maker.stored[0] {
		t.Fatal("the hash stored with the plan is the row as it is now, so the change made meanwhile would be reverted at apply")
	}
}

// The write is conditional: a row that changed after the hash check, and before
// the statement, is not overwritten, and the step answers the stale code.
func TestAStepDoesNotOverwriteARowThatChangedAfterTheCheck(t *testing.T) {
	r := newBudgetRig(t)
	deps := BudgetDeps{Budgets: r.budgets, Alerts: r.alerts}
	if _, err := r.call(t, `{"project_id":"00000000-0000-0000-0000-000000000012","user_id":"00000000-0000-0000-0000-000000000034","monthly_limit":3,"alert_defaults":{"threshold_pct":55}}`,
		readScope(adminaccess.ModelsAdminProjectBudgetsEdit), readScope(adminaccess.LLMAlertsManage)); err != nil {
		t.Fatal(err)
	}
	// Someone changes all three rows after the plan was made.
	limit := "1.00"
	r.budgets.members[memberKey{p12, objectids.UserIDFromTestNumber(34)}] = budgets.Authored{Exists: true, MonthlyLimit: &limit, Enabled: true}
	r.alerts.config.ThresholdPct = 90
	for _, step := range r.maker.made[0].Steps {
		_, err := kindOf(t, deps, step.Kind).Run(context.Background(), steprunner.Facts{}, step.Params)
		var coded *faults.Error
		if !errors.As(err, &coded) || coded.Code() != faults.AdminMcpPlanStale {
			t.Fatalf("%s: %v", step.Kind, err)
		}
	}
	if len(r.budgets.saved) != 0 || len(r.alerts.updates) != 0 {
		t.Fatalf("saved %v updates %v", r.budgets.saved, r.alerts.updates)
	}
}

// A kind that touches a project says so, for the audit row.
func TestTheBudgetKindsNameTheProjectOfTheirStep(t *testing.T) {
	for _, kind := range BudgetKinds(BudgetDeps{}) {
		var got objectids.ProjectID
		if kind.Project != nil {
			got = kind.Project(json.RawMessage(`{"project_id":"00000000-0000-0000-0000-000000000012"}`))
		}
		if kind.Name != KindBudgetAlerts && got != p12 {
			t.Errorf("%s names project %s", kind.Name, got)
		}
	}
}
