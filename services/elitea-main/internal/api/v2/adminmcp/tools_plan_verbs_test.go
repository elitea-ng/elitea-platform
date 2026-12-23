package adminmcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
)

const planID = "pl_0123456789abcdef0123456789abcdef"

type fakePlans struct {
	mu    sync.Mutex
	plan  plans.Plan
	err   error
	calls []string
	// applyEnded makes Apply answer the plan as it stands, not applied.
	applyEnded bool
}

func (f *fakePlans) record(name string) { f.mu.Lock(); f.calls = append(f.calls, name); f.mu.Unlock() }

func (f *fakePlans) Show(context.Context, steprunner.Person, string) (plans.Plan, error) {
	f.record("show")
	return f.plan, f.err
}

func (f *fakePlans) Discard(context.Context, steprunner.Person, string) (plans.Plan, error) {
	f.record("discard")
	plan := f.plan
	plan.State = plans.StateDiscarded
	return plan, f.err
}

func (f *fakePlans) Apply(context.Context, plans.ApplyInput) (plans.Plan, error) {
	f.record("apply")
	plan := f.plan
	switch {
	case f.applyEnded:
		plan.State, plan.OutcomeCode = plans.StatePartiallyApplied, "admin_mcp.plan_outcome_unknown"
	case f.err == nil:
		plan.State = plans.StateApplied
	}
	return plan, f.err
}

func (f *fakePlans) Confirm(_ context.Context, in plans.ConfirmInput) (plans.Plan, error) {
	f.record("confirm:" + string(in.Method) + ":" + in.TypedName + ":" + in.Reason.Code)
	plan := f.plan
	plan.Confirmation = &plans.Confirmation{Method: in.Method}
	return plan, f.err
}

func (f *fakePlans) Decline(context.Context, steprunner.Person, string) (plans.Plan, error) {
	f.record("decline")
	plan := f.plan
	plan.State = plans.StateDiscarded
	return plan, f.err
}

func (f *fakePlans) SignalDeclined(context.Context, plans.Plan) { f.record("signal") }

type verbRig struct {
	*handRig
	store  *fakePlans
	writes bool
	cfg    Config
	seen   *recorder
}

func newVerbRig(t *testing.T) *verbRig {
	t.Helper()
	row, _ := adminaccess.Lookup(adminaccess.LLMAlertsManage)
	r := &verbRig{handRig: newHandRig(), writes: true}
	r.store = &fakePlans{plan: plans.Plan{
		ID: planID, State: plans.StateReady, Level: plans.LevelNone, Tool: "plan_set_alerts", ConsoleURL: "https://console.test/admin/plans/" + planID,
		ExpiresAt: time.Now().Add(time.Minute), Diff: json.RawMessage(`[]`),
		Steps: []plans.StepInfo{{Index: 0, Kind: "k", Summary: "Set the alerts", Permissions: []string{adminaccess.LLMAlertsManage}}},
	}}
	tools := PlanVerbTools(PlanDeps{Runner: r.runner, Plans: r.store, Writes: func(context.Context) bool { return r.writes }})
	r.cfg, r.seen = testConfig(t, tools...)
	r.cfg.WritesEnabled = func(context.Context) bool { return r.writes }
	read := adminaccess.AgentScopeName(row.Area, adminaccess.ScopeRead)
	r.signIn(read)
	return r
}

func (r *verbRig) signIn(scopes ...string) {
	user := person(scopes...)
	r.cfg.Authenticator = fakeAuthenticator{user: user}
}

func (r *verbRig) call(tool, arguments string) (*httpResponse, answer) {
	body, headers := modern("tools/call", `"name":"`+tool+`","arguments":`+arguments)
	headers["Mcp-Name"] = tool
	response := post(r.cfg, r.seen, body, headers)
	return &httpResponse{response.Code, response.Header().Get("WWW-Authenticate"), response.Body.String()}, decodeBody(response.Body.Bytes())
}

type httpResponse struct {
	code      int
	challenge string
	body      string
}

func decodeBody(raw []byte) answer {
	var a answer
	_ = json.Unmarshal(raw, &a)
	return a
}

func structured(a answer) map[string]any {
	out, _ := a.Result["structuredContent"].(map[string]any)
	return out
}

func idArg() string { return `{"plan_id":"` + planID + `"}` }

// The annotations are those of the ADR (section 2): show_plan reads only,
// discard_plan and the other plan tools are not read only and not destructive,
// apply_plan is destructive and idempotent; none of them touches the open
// world.
func TestThePlanVerbsHaveTheAnnotationsOfTheADR(t *testing.T) {
	want := map[string]Annotations{
		ToolShowPlan:    {ReadOnly: true, Idempotent: true},
		ToolDiscardPlan: {Idempotent: true},
		ToolApplyPlan:   {Destructive: true, Idempotent: true},
	}
	for _, tool := range PlanVerbTools(PlanDeps{}) {
		got, ok := want[tool.Name]
		if !ok || *tool.Annotations != got || !tool.Writes {
			t.Errorf("%s: %+v writes=%v, want %+v", tool.Name, tool.Annotations, tool.Writes, got)
		}
	}
	if len(PlanVerbTools(PlanDeps{})) != 3 {
		t.Fatal("the verbs are show_plan, discard_plan and apply_plan")
	}
}

// V10: with writes off, the plan tools are not listed, and a call by name is
// refused with its own code and reaches the store not at all.
func TestWithWritesOffThePlanToolsAreHiddenAndRefused(t *testing.T) {
	r := newVerbRig(t)
	body, headers := modern("tools/list", "")
	listed := func() []string {
		var names []string
		tools, _ := decodeBody(post(r.cfg, r.seen, body, headers).Body.Bytes()).Result["tools"].([]any)
		for _, tool := range tools {
			names = append(names, tool.(map[string]any)["name"].(string))
		}
		return names
	}
	if got := listed(); len(got) != 3 {
		t.Fatalf("writes on: %v", got)
	}
	r.writes = false
	if got := listed(); len(got) != 0 {
		t.Fatalf("writes off: %v", got)
	}
	for _, tool := range []string{ToolShowPlan, ToolDiscardPlan, ToolApplyPlan} {
		_, a := r.call(tool, idArg())
		if got := structured(a)["code"]; got != "admin_mcp.writes_disabled" || a.Result["isError"] != true {
			t.Fatalf("%s: %v", tool, a.Result)
		}
	}
	if len(r.store.calls) != 0 {
		t.Fatalf("the store was called: %v", r.store.calls)
	}
	// Each refusal is audited, and raises the signal of an agent refusal.
	if len(r.seen.refusals) != 3 {
		t.Fatalf("refusals %d", len(r.seen.refusals))
	}
}

// Every result carries the console URL.
func TestEveryPlanResultCarriesTheConsoleURL(t *testing.T) {
	r := newVerbRig(t)
	row, _ := adminaccess.Lookup(adminaccess.LLMAlertsManage)
	r.signIn(adminaccess.AgentScopeName(row.Area, adminaccess.ScopeRead), adminaccess.AgentScopeName(row.Area, adminaccess.ScopeWrite))
	for _, tool := range []string{ToolShowPlan, ToolDiscardPlan, ToolApplyPlan} {
		_, a := r.call(tool, idArg())
		out := structured(a)
		if out["console_url"] != "https://console.test/admin/plans/"+planID || out["plan_id"] != planID {
			t.Fatalf("%s: %v", tool, a.Result)
		}
	}
	if strings.Join(r.store.calls, ",") != "show,discard,show,apply" {
		t.Fatalf("calls %v", r.store.calls)
	}
}

// apply_plan, branch 1: a token that lacks the write scope of a step's area
// is answered 403 insufficient_scope naming the scope, and nothing is applied.
func TestApplyPlanWithoutTheAreaWriteScopeIsAnInsufficientScopeChallenge(t *testing.T) {
	r := newVerbRig(t)
	row, _ := adminaccess.Lookup(adminaccess.LLMAlertsManage)
	write := adminaccess.AgentScopeName(row.Area, adminaccess.ScopeWrite)
	response, a := r.call(ToolApplyPlan, idArg())
	if response.code != http.StatusForbidden || !strings.Contains(response.challenge, `error="insufficient_scope", scope="`+write+`"`) {
		t.Fatalf("%d %q %s", response.code, response.challenge, response.body)
	}
	if a.Error == nil || a.Error.Data["code"] != "admin.scope_missing" {
		t.Fatalf("%s", response.body)
	}
	if strings.Join(r.store.calls, ",") != "show" {
		t.Fatalf("calls %v", r.store.calls)
	}
}

// apply_plan, branch 2: level none applies. Every other level, and a console
// only plan, gets the console link until the plan page and elicitation land:
// the answer says the plan is waiting, and nothing is applied.
func TestApplyPlanAppliesLevelNoneAndLinksTheConsoleForTheRest(t *testing.T) {
	r := newVerbRig(t)
	row, _ := adminaccess.Lookup(adminaccess.LLMAlertsManage)
	r.signIn(adminaccess.AgentScopeName(row.Area, adminaccess.ScopeRead), adminaccess.AgentScopeName(row.Area, adminaccess.ScopeWrite))

	_, a := r.call(ToolApplyPlan, idArg())
	if out := structured(a); out["state"] != "applied" || a.Result["isError"] == true {
		t.Fatalf("level none: %v", a.Result)
	}
	if r.store.calls[len(r.store.calls)-1] != "apply" {
		t.Fatalf("calls %v", r.store.calls)
	}

	for name, change := range map[string]func(*plans.Plan){
		"access":    func(p *plans.Plan) { p.Level = plans.LevelAccess },
		"dangerous": func(p *plans.Plan) { p.Level = plans.LevelDangerous },
		"critical":  func(p *plans.Plan) { p.Level = plans.LevelCritical },
		"console":   func(p *plans.Plan) { p.ConsoleOnly = true },
	} {
		t.Run(name, func(t *testing.T) {
			r.store.calls = nil
			r.store.plan.Level, r.store.plan.ConsoleOnly = plans.LevelNone, false
			change(&r.store.plan)
			_, a := r.call(ToolApplyPlan, idArg())
			out := structured(a)
			if out["status"] != "confirmation_required" || out["console_url"] == "" || out["state"] != "ready" || a.Result["isError"] == true {
				t.Fatalf("%v", a.Result)
			}
			if strings.Join(r.store.calls, ",") != "show" {
				t.Fatalf("calls %v: a plan that needs confirmation reached apply", r.store.calls)
			}
		})
	}
}

// The failures of the store reach the client as registered codes, with the
// plan, and a retry time for a rate limit.
func TestThePlanStoreFailuresAreRegisteredCodes(t *testing.T) {
	r := newVerbRig(t)
	row, _ := adminaccess.Lookup(adminaccess.LLMAlertsManage)
	r.signIn(adminaccess.AgentScopeName(row.Area, adminaccess.ScopeRead), adminaccess.AgentScopeName(row.Area, adminaccess.ScopeWrite))
	for err, code := range map[error]string{
		plans.ErrNotFound:                 "admin_mcp.plan_not_found",
		plans.ErrStale:                    "admin_mcp.plan_stale",
		plans.ErrTerminal:                 "admin_mcp.plan_terminal",
		plans.ErrApplying:                 "admin_mcp.plan_applying",
		plans.ErrNotReady:                 "admin_mcp.plan_not_ready",
		plans.ErrOtherClient:              "admin_mcp.plan_other_client",
		plans.ErrConfirmationRequired:     "admin_mcp.plan_confirmation_required",
		&plans.CapError{Limit: 20}:        "admin_mcp.plan_cap_reached",
		&plans.RateError{Limit: "x"}:      "admin_mcp.plan_rate_limited",
		errors.New("password=hunter2-db"): "admin_mcp.tool_failed",
	} {
		r.store.err = err
		_, a := r.call(ToolShowPlan, idArg())
		out := structured(a)
		if out["code"] != code || a.Result["isError"] != true || strings.Contains(a.Result["content"].([]any)[0].(map[string]any)["text"].(string), "hunter2") {
			t.Fatalf("%v: %v", err, a.Result)
		}
	}
	// An apply that ended early answers the plan and its code.
	r.store.err = nil
	r.store.applyEnded = true
	_, a := r.call(ToolApplyPlan, idArg())
	out := structured(a)
	if out["code"] != "admin_mcp.plan_outcome_unknown" || a.Result["isError"] != true || out["plan"] == nil {
		t.Fatalf("%v", a.Result)
	}
}

// A plan id that does not have the shape of one never reaches the store or an
// audit row.
func TestAMalformedPlanIDIsAnArgumentError(t *testing.T) {
	r := newVerbRig(t)
	for _, arguments := range []string{`{}`, `{"plan_id":"pl_x"}`, `{"plan_id":"pl_0123456789abcdef0123456789abcdef","x":1}`, `{"plan_id":"../../etc"}`} {
		for _, tool := range []string{ToolShowPlan, ToolDiscardPlan, ToolApplyPlan} {
			_, a := r.call(tool, arguments)
			if structured(a)["code"] != "admin_mcp.arguments_invalid" {
				t.Fatalf("%s %s: %v", tool, arguments, a.Result)
			}
		}
	}
	if len(r.store.calls) != 0 {
		t.Fatalf("calls %v", r.store.calls)
	}
	for _, event := range r.audit.events {
		if strings.Contains(event.PlanID, "etc") {
			t.Fatalf("a malformed id reached the audit row: %q", event.PlanID)
		}
	}
}
