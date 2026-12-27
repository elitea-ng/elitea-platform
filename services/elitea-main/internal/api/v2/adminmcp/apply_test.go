package adminmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/elicitation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
)

// fakeStates holds one state; the rules of the real store are tested over
// Postgres (agenticadmin/plans).
type fakeStates struct {
	bound elicitation.Binding
	mode  elicitation.Mode
	open  bool
}

func (f *fakeStates) Open(_ context.Context, b elicitation.Binding, mode elicitation.Mode, _ string) (string, error) {
	f.bound, f.mode, f.open = b, mode, true
	return "opaque", nil
}

func (f *fakeStates) Answer(_ context.Context, ref string, b elicitation.Binding, _ elicitation.Decision) (elicitation.State, error) {
	if !f.open || ref != "opaque" || b != f.bound {
		return elicitation.State{}, elicitation.ErrInvalid
	}
	f.open = false
	return elicitation.State{Mode: f.mode, PlanDigest: "seen"}, nil
}

type applyRig struct {
	*verbRig
	states *fakeStates
}

func newApplyRig(t *testing.T, change func(*plans.Plan)) *applyRig {
	t.Helper()
	r := &applyRig{verbRig: newVerbRig(t), states: &fakeStates{}}
	row, _ := adminaccess.Lookup(adminaccess.LLMAlertsManage)
	catalogue, err := NewTools(PlanVerbTools(PlanDeps{
		Runner: r.runner, Plans: r.store, Writes: func(context.Context) bool { return true }, Elicitations: r.states,
	})...)
	if err != nil {
		t.Fatal(err)
	}
	r.cfg.Tools = catalogue
	r.signIn(adminaccess.AgentScopeName(row.Area, adminaccess.ScopeRead), adminaccess.AgentScopeName(row.Area, adminaccess.ScopeWrite))
	three := 3
	r.store.plan.Summary, r.store.plan.Target = "Remove example-1.", plans.Target{Name: "example-1", Projects: &three}
	change(&r.store.plan)
	return r
}

// send calls apply_plan in a version, with the capabilities and the extra
// params of 2026-07-28, and answers the raw body too.
func (r *applyRig) send(version, capabilities, extra string) (answer, string) {
	params := `"name":"apply_plan","arguments":` + idArg() + extra
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{` + params + `}}`
	headers := map[string]string{"MCP-Protocol-Version": version}
	if version == Version20260728 {
		body, headers = modern("tools/call", params)
		body = strings.Replace(body, `Capabilities":{}`, `Capabilities":`+capabilities, 1)
		headers["Mcp-Name"] = ToolApplyPlan
	}
	response := post(r.cfg, r.seen, body, headers)
	return decodeBody(response.Body.Bytes()), response.Body.String()
}

func answerWith(action, content string) string {
	if content != "" {
		content = `,"content":` + content
	}
	return `,"requestState":"opaque","inputResponses":{"` + planID + `":{"action":"` + action + `"` + content + `}}`
}

var (
	accessPlan    = func(p *plans.Plan) { p.Level = plans.LevelAccess }
	dangerousPlan = func(p *plans.Plan) { p.Level = plans.LevelDangerous }
	criticalPlan  = func(p *plans.Plan) { p.Level = plans.LevelCritical }
	consolePlan   = func(p *plans.Plan) { p.ConsoleOnly = true }
	// slotPlan is a plan of a level whose second step still waits for a secret.
	slotPlan = func(level plans.Level) func(*plans.Plan) {
		return func(p *plans.Plan) {
			p.Level, p.State = level, plans.StatePendingSlots
			p.Slots = []plans.SlotState{
				{Step: 0, Label: "API key", Filled: true, Fingerprint: "fp_0123456789abcdef", URL: slotURL + "0"},
				{Step: 1, Label: "API key", URL: slotURL + "1"},
			}
		}
	}
)

const slotURL = "https://platform.test/admin/app/plans/" + planID + "/slots/"

// outcomeOf names the form of an answer.
func outcomeOf(a answer) string {
	if a.Error != nil {
		return fmt.Sprint(a.Error.Code)
	}
	if requests, ok := a.Result["inputRequests"].(map[string]any); ok {
		request, _ := requests[planID].(map[string]any)
		params, _ := request["params"].(map[string]any)
		return fmt.Sprint(params["mode"])
	}
	if out := structured(a); (out["status"] == "confirmation_required" || out["status"] == "value_required") && out["console_url"] != "" {
		return "link"
	}
	return "other"
}

// ADR-0064 section 5: branches 3, 4 and 7 for each version and capability.
func TestEachVersionGetsItsOwnWayToThePerson(t *testing.T) {
	const both = `{"elicitation":{"form":{},"url":{}}}`
	for _, tc := range []struct {
		branch       string
		change       func(*plans.Plan)
		version      string
		capabilities string
		want         string
	}{
		{"3", accessPlan, Version20260728, both, "url"},
		{"3", accessPlan, Version20260728, `{"elicitation":{"url":{}}}`, "url"},
		{"3", accessPlan, Version20260728, `{"elicitation":{}}`, "link"},
		{"3", accessPlan, Version20260728, `{}`, "link"},
		{"3", accessPlan, Version20251125, "", "-32042"},
		{"3", accessPlan, Version20250618, "", "link"},
		{"4", dangerousPlan, Version20260728, both, "form"},
		{"4", dangerousPlan, Version20260728, `{"elicitation":{}}`, "form"},
		{"4", dangerousPlan, Version20260728, `{"elicitation":{"url":{}}}`, "link"},
		{"4", dangerousPlan, Version20260728, `{}`, "link"},
		{"4", dangerousPlan, Version20251125, "", "link"},
		{"4", dangerousPlan, Version20250618, "", "link"},
		{"7", criticalPlan, Version20260728, both, "url"},
		{"7", criticalPlan, Version20260728, `{"elicitation":{"form":{}}}`, "link"},
		{"7", criticalPlan, Version20251125, "", "-32042"},
		{"7", criticalPlan, Version20250618, "", "link"},
		{"7, console only", consolePlan, Version20260728, both, "url"},
		{"7, console only", consolePlan, Version20251125, "", "-32042"},
		{"7, console only", consolePlan, Version20250618, "", "link"},
		// A secret is never asked in a form, whatever the level and the client.
		{"slot, none", slotPlan(plans.LevelNone), Version20260728, both, "url"},
		{"slot, dangerous", slotPlan(plans.LevelDangerous), Version20260728, both, "url"},
		{"slot, dangerous", slotPlan(plans.LevelDangerous), Version20260728, `{"elicitation":{"form":{}}}`, "link"},
		{"slot, critical", slotPlan(plans.LevelCritical), Version20260728, both, "url"},
		{"slot, dangerous", slotPlan(plans.LevelDangerous), Version20251125, "", "-32042"},
		{"slot, dangerous", slotPlan(plans.LevelDangerous), Version20250618, "", "link"},
	} {
		t.Run(tc.branch+" "+tc.version+" "+tc.capabilities, func(t *testing.T) {
			r := newApplyRig(t, tc.change)
			got, body := r.send(tc.version, tc.capabilities, "")
			if outcomeOf(got) != tc.want {
				t.Fatalf("got %s, want %s: %s", outcomeOf(got), tc.want, body)
			}
			if tc.version == Version20260728 && strings.Contains(body, "-32042") {
				t.Fatalf("-32042 reached a 2026-07-28 client: %s", body)
			}
			page := r.store.plan.ConsoleURL
			if slot, empty := r.store.plan.OpenSlot(); empty {
				page = slot.URL
			}
			if !strings.Contains(body, page) {
				t.Fatalf("the answer does not name the page: %s", body)
			}
			if slices.Contains(r.store.calls, "apply") {
				t.Fatal("the plan was applied without its person")
			}
			if elicited := tc.want == "url" || tc.want == "form"; elicited != (got.Result["requestState"] == "opaque") || elicited != r.states.open {
				t.Fatalf("the state does not go with the elicitation: %s", body)
			}
		})
	}
}

// A form asks for the name and the reason, and for nothing else: a secret is
// never one of its fields.
func TestTheFormAsksForTheNameAndTheReasonOnly(t *testing.T) {
	r := newApplyRig(t, dangerousPlan)
	got, body := r.send(Version20260728, `{"elicitation":{"form":{}}}`, "")
	params := got.Result["inputRequests"].(map[string]any)[planID].(map[string]any)["params"].(map[string]any)
	properties := params["requestedSchema"].(map[string]any)["properties"].(map[string]any)
	var names []string
	for name, property := range properties {
		names = append(names, name)
		if property.(map[string]any)["type"] != "string" {
			t.Errorf("%s is not a flat string", name)
		}
	}
	slices.Sort(names)
	if strings.Join(names, ",") != "reason,reason_code,target_name" {
		t.Fatalf("the form asks for %v", names)
	}
	message := params["message"].(string)
	for _, want := range []string{"Remove example-1.", "Projects reached: 3", "People reached: unknown", `"example-1"`} {
		if !strings.Contains(message, want) {
			t.Errorf("the message lacks %q: %s", want, body)
		}
	}
}

// What the client answers is a decision only where the person gave one.
func TestTheAnswerOfAnElicitation(t *testing.T) {
	const both = `{"elicitation":{"form":{},"url":{}}}`
	form := `{"target_name":"example-1","reason_code":"request","reason":"clean-up"}`

	t.Run("an accepted form is confirmed by the server and applied", func(t *testing.T) {
		r := newApplyRig(t, dangerousPlan)
		r.send(Version20260728, both, "")
		got, body := r.send(Version20260728, both, answerWith("accept", form))
		if structured(got)["state"] != "applied" || strings.Join(r.store.calls, ",") != "show,show,confirm:form:example-1:request,apply" {
			t.Fatalf("%v %s", r.store.calls, body)
		}
	})
	t.Run("accept of a URL is no confirmation", func(t *testing.T) {
		r := newApplyRig(t, accessPlan)
		r.send(Version20260728, both, "")
		got, body := r.send(Version20260728, both, answerWith("accept", form))
		if outcomeOf(got) != "url" || slices.ContainsFunc(r.store.calls, func(c string) bool { return c == "apply" || strings.HasPrefix(c, "confirm") }) {
			t.Fatalf("%v %s", r.store.calls, body)
		}
	})
	t.Run("the page recorded the confirmation", func(t *testing.T) {
		r := newApplyRig(t, accessPlan)
		r.send(Version20260728, both, "")
		r.store.plan.Confirmation = &plans.Confirmation{Method: plans.ConfirmedOnPage}
		got, body := r.send(Version20260728, both, answerWith("accept", ""))
		if structured(got)["state"] != "applied" {
			t.Fatal(body)
		}
	})
	t.Run("a critical plan is never applied by a client", func(t *testing.T) {
		r := newApplyRig(t, criticalPlan)
		r.store.plan.Confirmation = &plans.Confirmation{Method: plans.ConfirmedOnPage}
		r.send(Version20260728, both, "")
		if got, body := r.send(Version20260728, both, answerWith("accept", form)); outcomeOf(got) != "url" || slices.Contains(r.store.calls, "apply") {
			t.Fatal(body)
		}
	})
	t.Run("decline ends the plan", func(t *testing.T) {
		r := newApplyRig(t, dangerousPlan)
		r.send(Version20260728, both, "")
		got, body := r.send(Version20260728, both, answerWith("decline", ""))
		if structured(got)["state"] != "discarded" || r.store.calls[len(r.store.calls)-1] != "decline" {
			t.Fatalf("%v %s", r.store.calls, body)
		}
	})
	t.Run("cancel signals and asks again", func(t *testing.T) {
		r := newApplyRig(t, dangerousPlan)
		r.send(Version20260728, both, "")
		got, body := r.send(Version20260728, both, answerWith("cancel", ""))
		if outcomeOf(got) != "form" || r.store.calls[len(r.store.calls)-1] != "signal" {
			t.Fatalf("%v %s", r.store.calls, body)
		}
	})
}

// A retry that is not the answer to an open question of this plan is refused,
// audited and signalled, and says nothing about what did not match.
func TestAnAnswerWithoutItsStateIsRefused(t *testing.T) {
	const both = `{"elicitation":{"form":{},"url":{}}}`
	form := `{"target_name":"example-1","reason_code":"request"}`
	good := answerWith("accept", form)
	for name, extra := range map[string]string{
		"tampered":        strings.Replace(good, "opaque", "opaquf", 1),
		"no state":        strings.Replace(good, `,"requestState":"opaque"`, "", 1),
		"no answer":       `,"requestState":"opaque"`,
		"another request": strings.Replace(good, planID+`":{`, `other":{`, 1),
		"two answers":     strings.Replace(good, `"inputResponses":{`, `"inputResponses":{"x":{"action":"accept"},`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			r := newApplyRig(t, dangerousPlan)
			r.send(Version20260728, both, "")
			before := len(r.seen.refusals)
			got, body := r.send(Version20260728, both, extra)
			if structured(got)["code"] != "admin_mcp.request_state_invalid" || got.Result["isError"] != true {
				t.Fatal(body)
			}
			if len(r.seen.refusals) != before+1 || r.seen.refusals[before].Reason != ReasonStateInvalid {
				t.Fatalf("refusals %+v", r.seen.refusals)
			}
			if last := r.store.calls[len(r.store.calls)-1]; last != "show" {
				t.Fatalf("calls %v", r.store.calls)
			}
		})
	}
	t.Run("another access token", func(t *testing.T) {
		r := newApplyRig(t, dangerousPlan)
		r.send(Version20260728, both, "")
		r.states.bound.AccessToken = elicitation.AccessTokenRef("elnat_other")
		if got, body := r.send(Version20260728, both, good); structured(got)["code"] != "admin_mcp.request_state_invalid" {
			t.Fatal(body)
		}
	})
	t.Run("an older version has no state", func(t *testing.T) {
		r := newApplyRig(t, dangerousPlan)
		r.send(Version20260728, both, "")
		for _, version := range []string{Version20251125, Version20250618} {
			if got, body := r.send(version, "", good); outcomeOf(got) != "link" {
				t.Fatalf("%s: %s", version, body)
			}
		}
	})
}

func TestACapabilityIsAnObject(t *testing.T) {
	for raw, want := range map[string][2]bool{ // form, url
		`{}`:                             {false, false},
		`{"elicitation":null}`:           {false, false},
		`{"elicitation":true}`:           {false, false},
		`{"elicitation":{}}`:             {true, false},
		`{"elicitation":{"form":false}}`: {false, false},
		`{"elicitation":{"url":{}}}`:     {false, true},
		`{"elicitation":{"form":{}}}`:    {true, false},
	} {
		if got := [2]bool{declaresFormElicitation(json.RawMessage(raw)), declaresURLElicitation(json.RawMessage(raw))}; got != want {
			t.Errorf("%s: %v, want %v", raw, got, want)
		}
	}
}

// ADR-0064 section 5, branches 5, 6 and 7 for a critical plan.
var (
	// approvalOf is a critical plan of a client whose person may approve it on its
	// page: `critical_in_client` is on, and no step is `console_only`.
	approvalOf = func(status plans.ApprovalStatus, available bool) func(*plans.Plan) {
		return func(p *plans.Plan) {
			p.Level = plans.LevelCritical
			p.Approval = &plans.ApprovalState{Available: available, Status: status, ClientName: "Coding agent"}
		}
	}
)

func TestACriticalPlanWithoutApprovalSendsThePersonToItsPage(t *testing.T) {
	const both = `{"elicitation":{"form":{},"url":{}}}`
	for _, tc := range []struct {
		version, capabilities, want string
	}{
		{Version20260728, both, "url"},
		{Version20260728, `{"elicitation":{"form":{}}}`, "link"},
		{Version20251125, "", "-32042"},
		{Version20250618, "", "link"},
	} {
		r := newApplyRig(t, approvalOf(plans.ApprovalNone, true))
		got, body := r.send(tc.version, tc.capabilities, "")
		if outcomeOf(got) != tc.want || slices.Contains(r.store.calls, "apply") {
			t.Fatalf("%s: got %s, want %s: %s", tc.version, outcomeOf(got), tc.want, body)
		}
		if !strings.Contains(body, "approval") && !strings.Contains(body, "approve") {
			t.Fatalf("the answer does not ask for the approval: %s", body)
		}
	}
	// A request that was made and not answered asks the same; it applies nothing.
	r := newApplyRig(t, approvalOf(plans.ApprovalRequested, true))
	if got, body := r.send(Version20250618, "", ""); outcomeOf(got) != "link" || slices.Contains(r.store.calls, "apply") {
		t.Fatalf("a requested approval: %s", body)
	}
}

func TestAnApprovedCriticalPlanIsAppliedByTheCallAndTheLeaseDecides(t *testing.T) {
	r := newApplyRig(t, approvalOf(plans.ApprovalApproved, true))
	got, body := r.send(Version20250618, "", "")
	if out := structured(got); out["state"] != "applied" || !slices.Contains(r.store.calls, "apply") {
		t.Fatalf("an approved plan: %s", body)
	}
}

func TestACriticalPlanTheConsoleAppliesIsNeverAppliedByACall(t *testing.T) {
	// `critical_in_client` off or a `console_only` step: Available is false, and
	// an approval row that stands makes no difference.
	for name, change := range map[string]func(*plans.Plan){
		"setting off":  approvalOf(plans.ApprovalApproved, false),
		"console only": func(p *plans.Plan) { approvalOf(plans.ApprovalApproved, false)(p); p.ConsoleOnly = true },
		"no approval":  criticalPlan,
	} {
		r := newApplyRig(t, change)
		got, body := r.send(Version20250618, "", "")
		if outcomeOf(got) != "link" || slices.Contains(r.store.calls, "apply") {
			t.Fatalf("%s: %s", name, body)
		}
		if strings.Contains(body, "sign in again") {
			t.Fatalf("%s: the answer offers an approval: %s", name, body)
		}
	}
}

func TestARefusedApprovalAtTheLeaseIsAnErrorTheModelReads(t *testing.T) {
	for reason, code := range map[string]string{
		"approval_expired":       "admin_mcp.plan_approval_expired",
		"approval_used":          "admin_mcp.plan_approval_used",
		"approval_changed":       "admin_mcp.plan_approval_changed",
		"approval_other_grant":   "admin_mcp.plan_approval_other_grant",
		"critical_in_client_off": "admin_mcp.plan_approval_off",
		"console_only_step":      "admin_mcp.plan_console_only",
		"approval_required":      "admin_mcp.plan_approval_required",
	} {
		r := newApplyRig(t, approvalOf(plans.ApprovalApproved, true))
		r.store.err = plans.ApprovalRefusal(reason)
		got, body := r.send(Version20250618, "", "")
		if got.Result["isError"] != true || !strings.Contains(body, code) {
			t.Fatalf("%s: want %s: %s", reason, code, body)
		}
	}
}
