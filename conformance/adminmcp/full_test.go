//go:build conformance

package adminmcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/conformance/adminmcp/mcpclient"
)

// The legs of the per-role journey that the other suites do not hold (ADR-0064,
// story 3839). What the others hold, by role: conformance_test.go connects,
// lists against the golden and reads; writes_test.go plans, applies a plain
// plan (budget), confirms an access plan on its page (onboarding) and applies a
// critical plan in the console (provider). Here: a dangerous plan confirmed by
// a form of the client, and a refusal burst. The critical plan applied by the
// client after the approval page is the browser's (admin.agent-mcp-full.spec.ts).
//
// What a role may plan is not written here. The entries a tool's plan can hold,
// the level each asks for, the permission of each and the built-in roles that
// hold it are the endpoint's own golden (plan_entries.golden.json, made from the
// tool declarations, the action table and the built-in roles), and each role's
// administration set (whoami) is held to it.

const (
	toolUsers = "plan_user_lifecycle"
	// suspendFixture is a person no journey signs in as (the seed makes it).
	suspendFixture = "e2e-suspend-mcp@autotest.local"
	// burstClientID is a second registered client, so the refusals of the burst
	// leg share no person-and-client group with those of the other suites.
	burstClientID = "e2e.admin.agent.burst"
)

type planEntry struct {
	Tool       string   `json:"tool"`
	Entry      string   `json:"entry"`
	Name       string   `json:"name"`
	Level      string   `json:"level"`
	Permission string   `json:"permission"`
	Roles      []string `json:"roles"`
}

// loadPlanEntries reads the golden of the plan entries.
func (cfg config) loadPlanEntries(t *testing.T) []planEntry {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(cfg.GoldenDir, "plan_entries.golden.json"))
	if err != nil {
		t.Fatalf("read the plan entries golden: %v", err)
	}
	var loaded struct {
		Entries []planEntry `json:"entries"`
	}
	if err := json.Unmarshal(raw, &loaded); err != nil {
		t.Fatalf("parse the plan entries golden: %v", err)
	}
	return loaded.Entries
}

func entryNamed(t *testing.T, entries []planEntry, tool, name string) planEntry {
	t.Helper()
	for _, entry := range entries {
		if entry.Tool == tool && entry.Name == name {
			return entry
		}
	}
	t.Fatalf("the plan entries golden has no entry %q of %s", name, tool)
	return planEntry{}
}

func TestAdminMCPFull(t *testing.T) {
	cfg := loadConfig(t)
	personas := cfg.loadPersonas(t)
	slices.SortStableFunc(personas, func(a, b persona) int {
		return boolRank(b.Role == "super_admin") - boolRank(a.Role == "super_admin")
	})
	if personas[0].Role != "super_admin" {
		t.Fatal("the personas fixture has no super_admin: nobody can read the people list")
	}
	entries := cfg.loadPlanEntries(t)
	suspend := entryNamed(t, entries, toolUsers, "suspend")
	reactivate := entryNamed(t, entries, toolUsers, "unsuspend")
	if suspend.Level != "dangerous" || reactivate.Level != "none" {
		t.Fatalf("the golden says suspending is %q and reactivating %q; the journey is built on dangerous and none", suspend.Level, reactivate.Level)
	}
	// The refusal check of the write journeys asks the permissions of the tool.
	needs[toolUsers] = []string{suspend.Permission, reactivate.Permission}

	agent := mcpclient.New(cfg.Origin, cfg.ClientID)
	w := &writes{cfg: cfg, agent: agent, nonce: randomHex(t, 4), ran: map[string]int{}, elapsed: map[string]time.Duration{}}
	t.Run("discovery", func(t *testing.T) {
		found, err := agent.Discover(within(t, time.Minute))
		if err != nil {
			t.Fatalf("discovery: %v", err)
		}
		w.found = found
	})
	if w.found.TokenEndpoint == "" {
		t.Fatal("discovery did not finish: nothing after it can run")
	}
	// What the browser's journey of the critical plan reads: the roles that may
	// plan a provider, from the golden and not from a list of its own.
	var provider planEntry
	for _, entry := range entries {
		if entry.Tool == "plan_add_llm_provider" && entry.Level == "critical" {
			provider = entry
		}
	}
	if provider.Tool == "" {
		t.Fatal("the golden has no critical entry of plan_add_llm_provider; the browser journey is built on one")
	}
	if cfg.Evidence != "" {
		writeFullEvidence(t, cfg.Evidence, provider)
	}
	passed := map[string]bool{}
	for _, who := range personas {
		passed[who.Role] = t.Run(who.Role, func(t *testing.T) {
			ctx := within(t, 8*time.Minute)
			person := signInConsole(ctx, t, cfg, agent.Secrets, who)
			if who.Role == "super_admin" {
				w.auditor = person
			}
			golden, _ := cfg.loadGolden(t, "role_"+who.Role)
			if len(golden.GrantedScopes) == 0 {
				return // nothing an agent can use; the reads suite holds the stop
			}
			for _, version := range versions {
				t.Run(version, func(t *testing.T) {
					ctx := within(t, 6*time.Minute)
					j := &wjourney{w: w, who: who, person: person, version: version}
					j.s = j.signIn(ctx, t)
					defer j.s.end(ctx, t)
					// The server's own role data and the role's live set agree.
					for _, entry := range []planEntry{suspend, reactivate} {
						if want, got := slices.Contains(entry.Roles, who.Role), slices.Contains(j.s.held, entry.Permission); want != got {
							t.Fatalf("the golden says %s holding %s is %v; whoami says %v (set %v)", who.Role, entry.Permission, want, got, j.s.held)
						}
					}
					j.dangerous(ctx, t, suspend, reactivate)
				})
			}
		})
	}
	for _, who := range personas {
		if !passed[who.Role] {
			t.Errorf("persona %s did not pass", who.Role)
		}
	}
	if w.ran["dangerous"] == 0 {
		t.Error("no role ran the dangerous journey to its end")
	}
	if w.ran["dangerous_refused"] == 0 {
		t.Error("no role was refused the dangerous journey")
	}
}

// writeFullEvidence writes, beside the reads evidence, what the browser journey
// of the critical plan needs: the tool, its permission and the built-in roles
// that hold it. No credential is in it.
func writeFullEvidence(t *testing.T, readsEvidence string, provider planEntry) {
	t.Helper()
	body, err := json.MarshalIndent(map[string]any{
		"tool": provider.Tool, "permission": provider.Permission, "roles": provider.Roles,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(readsEvidence), "admin-mcp-full-evidence.json")
	if err := os.WriteFile(path, append(body, '\n'), 0o644); err != nil {
		t.Fatalf("write the evidence of the full journey: %v", err)
	}
}

/* ── the users the plan acts on ───────────────────────────────────────────── */

// suspendedState reads the fixture as the Users page lists it.
func (w *writes) suspendedState(ctx context.Context, t *testing.T) (id string, suspended bool) {
	t.Helper()
	status, body := w.auditor.send(ctx, t, http.MethodGet,
		"/api/v2/console/auth_users/console?limit=100&offset=0&search="+url.QueryEscape(suspendFixture), nil, nil)
	if status != http.StatusOK {
		t.Fatalf("the people list answered %d: %s", status, body)
	}
	var listed struct {
		Rows []struct {
			ID        string `json:"id"`
			Email     string `json:"email"`
			Suspended bool   `json:"suspended"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatal(err)
	}
	for _, row := range listed.Rows {
		if strings.EqualFold(row.Email, suspendFixture) {
			return row.ID, row.Suspended
		}
	}
	t.Fatalf("the seed has no person %s", suspendFixture)
	return "", false
}

// ensureActive puts the fixture back, as the people list would, when an earlier
// run stopped between the suspension and the reactivation.
func (w *writes) ensureActive(ctx context.Context, t *testing.T) {
	t.Helper()
	id, suspended := w.suspendedState(ctx, t)
	if !suspended {
		return
	}
	status, body := w.auditor.send(ctx, t, http.MethodPut, "/api/v2/console/user_suspend/console/"+id,
		map[string]any{"suspended": false}, reasonHeaders)
	if status != http.StatusOK {
		t.Fatalf("putting the fixture back answered %d: %s", status, body)
	}
}

/* ── a dangerous plan, confirmed in the client ────────────────────────────── */

// dangerous plans the suspension of a person: a dangerous plan with nothing that
// grants access, so a client that shows forms is asked in a form, and any other
// is sent to the page. A role that does not hold the permission is refused at
// the plan.
func (j *wjourney) dangerous(ctx context.Context, t *testing.T, suspend, reactivate planEntry) {
	t.Helper()
	w := j.w
	args := map[string]any{"action": "suspend", "users": []map[string]any{{"email": suspendFixture}}}
	if !slices.Contains(suspend.Roles, j.who.Role) || !slices.Contains(reactivate.Roles, j.who.Role) {
		j.mustBeRefused(ctx, t, toolUsers, args)
		if _, suspended := w.suspendedState(ctx, t); suspended {
			t.Fatal("a refused plan suspended the person")
		}
		w.ran["dangerous_refused"]++
		return
	}
	w.ensureActive(ctx, t)
	view := j.plan(ctx, t, toolUsers, args)
	if view.Level != suspend.Level || view.State != "ready" || len(view.Steps) != 1 {
		t.Fatalf("the suspension plan is level %q, state %q with %d steps, want %s, ready, 1", view.Level, view.State, len(view.Steps), suspend.Level)
	}
	if _, suspended := w.suspendedState(ctx, t); suspended {
		t.Fatal("planning suspended the person: a plan changes nothing")
	}
	page := j.person.planPage(ctx, t, view.PlanID)
	if page.Level != "dangerous" || page.Target == "" || page.Confirmation != nil {
		t.Fatalf("the page shows level %q, target %q, confirmation %+v, want an unconfirmed dangerous plan", page.Level, page.Target, page.Confirmation)
	}

	first := j.apply(ctx, t, view.PlanID)
	if j.version == mcpclient.Version20260728 {
		j.confirmedInAForm(ctx, t, view, page, first)
	} else {
		// A client of an older version cannot be asked: the answer is the link,
		// and the person confirms on the page.
		link := viewOfResult(t, first)
		if first.IsError || link.Status != "confirmation_required" || link.ConsoleURL != view.ConsoleURL {
			t.Fatalf("apply_plan answered %v, want the link of the page", first.Structured)
		}
		confirmed := j.person.decide(ctx, t, view.PlanID, "confirm", page)
		if confirmed.Confirmation == nil || confirmed.Confirmation.Method != "page" {
			t.Fatalf("the page did not record its confirmation: %+v", confirmed.Confirmation)
		}
		applied(t, "the suspension", j.apply(ctx, t, view.PlanID))
	}
	if _, suspended := w.suspendedState(ctx, t); !suspended {
		t.Fatal("the suspension applied and the person is active")
	}
	w.ran["dangerous"]++

	// The person is put back by a plan of the lowest level, which applies at once.
	back := j.plan(ctx, t, toolUsers, map[string]any{"action": "reactivate", "users": []map[string]any{{"email": suspendFixture}}})
	if back.Level != reactivate.Level {
		t.Fatalf("the reactivation plan is level %q, the golden says %q", back.Level, reactivate.Level)
	}
	applied(t, "the reactivation", j.apply(ctx, t, back.PlanID))
	if _, suspended := w.suspendedState(ctx, t); suspended {
		t.Fatal("the reactivation applied and the person is suspended")
	}
}

// confirmedInAForm answers the question of a dangerous plan as a client that
// shows forms does: a wrong name confirms nothing, the right name and a reason do.
func (j *wjourney) confirmedInAForm(ctx context.Context, t *testing.T, view planView, page planPage, first *mcpclient.ToolResult) {
	t.Helper()
	question := j.askedAbout(t, first, view)
	if question.Mode() != "form" {
		t.Fatalf("apply_plan asked mode %q, want a form", question.Mode())
	}
	schema, _ := question.Params["requestedSchema"].(map[string]any)
	properties, _ := schema["properties"].(map[string]any)
	var fields []string
	for name := range properties {
		fields = append(fields, name)
	}
	slices.Sort(fields)
	if !slices.Equal(fields, []string{"reason", "reason_code", "target_name"}) {
		t.Fatalf("the form asks %v: it asks the name and a reason, and no secret", fields)
	}
	reasonCode := "maintenance"
	if reason, _ := properties["reason_code"].(map[string]any); reason != nil {
		if offered := stringList(reason["enum"]); len(offered) > 0 && !slices.Contains(offered, reasonCode) {
			reasonCode = offered[0]
		}
	}

	// A name that is not the plan's confirms nothing.
	wrong, err := j.s.CallToolAfter(ctx, "apply_plan", map[string]any{"plan_id": view.PlanID}, mcpclient.Retry{
		State: first.Input.State, Answers: map[string]map[string]any{view.PlanID: {"action": "accept", "content": map[string]any{
			"target_name": page.Target + " (not it)", "reason_code": reasonCode,
		}}},
	})
	if err == nil && !wrong.IsError && wrong.Input == nil && viewOfResult(t, wrong).State == "applied" {
		t.Fatal("a form with the wrong name applied the plan")
	}
	if _, suspended := j.w.suspendedState(ctx, t); suspended {
		t.Fatal("a form with the wrong name suspended the person")
	}
	if shown := j.show(ctx, t, view.PlanID); shown.State != "ready" {
		t.Fatalf("after the wrong name the plan is %q, want ready", shown.State)
	}
	if after := j.person.planPage(ctx, t, view.PlanID); after.Confirmation != nil {
		t.Fatalf("a form with the wrong name confirmed the plan: %+v", after.Confirmation)
	}

	// The right name and a reason confirm it, and the same call applies it.
	again := j.apply(ctx, t, view.PlanID)
	j.askedAbout(t, again, view)
	right, err := j.s.CallToolAfter(ctx, "apply_plan", map[string]any{"plan_id": view.PlanID}, mcpclient.Retry{
		State: again.Input.State, Answers: map[string]map[string]any{view.PlanID: {"action": "accept", "content": map[string]any{
			"target_name": page.Target, "reason_code": reasonCode, "reason": "conformance run of the full journey",
		}}},
	})
	if err != nil {
		t.Fatalf("apply_plan after the right form: %v", err)
	}
	// The plan was unconfirmed a call ago and the page recorded none: what applied it
	// is the form.
	applied(t, "the suspension confirmed in a form", right)
}

/* ── a burst of refusals ──────────────────────────────────────────────────── */

type signalRow struct {
	Type   string `json:"type"`
	Target *struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"target"`
}

// signalsOf counts the signals of one type that name the client as their target.
func signalsOf(ctx context.Context, t *testing.T, reader *console, signalType, clientID string) int {
	t.Helper()
	status, body := reader.send(ctx, t, http.MethodGet,
		"/api/v2/console/security_signals?type="+url.QueryEscape(signalType)+"&limit=200", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("the signal list answered %d: %s", status, body)
	}
	var listed struct {
		Signals []signalRow `json:"signals"`
	}
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, row := range listed.Signals {
		if row.Target != nil && row.Target.Type == "mcp_client" && row.Target.ID == clientID {
			count++
		}
	}
	return count
}

// TestAdminMCPRefusalBurst: ten refused calls of one person from one client in
// five minutes raise derived.agent_admin_refusal_burst once. The client is
// registered for this leg alone, so no other suite's refusals are in its group.
func TestAdminMCPRefusalBurst(t *testing.T) {
	cfg := loadConfig(t)
	personas := cfg.loadPersonas(t)
	entries := cfg.loadPlanEntries(t)
	// The reader of the signals is the super_admin. The subject is a role that has
	// scopes for an agent and, by the golden, may not plan a budget: its calls of
	// the budget tool are refused.
	var budget planEntry
	for _, entry := range entries {
		if entry.Tool == "plan_set_budget" && entry.Permission == "models.admin.project_budgets.edit" {
			budget = entry
			break
		}
	}
	var reader, subject persona
	for _, who := range personas {
		if who.Role == "super_admin" {
			reader = who
		}
		if golden, _ := cfg.loadGolden(t, "role_"+who.Role); len(golden.GrantedScopes) > 0 && !slices.Contains(budget.Roles, who.Role) && subject.Role == "" {
			subject = who
		}
	}
	if reader.Role == "" || subject.Role == "" {
		t.Fatalf("the personas fixture lacks super_admin, or the golden gives every role with scopes the right to plan a budget (%v)", budget.Roles)
	}
	agent := mcpclient.New(cfg.Origin, burstClientID)
	ctx := within(t, 8*time.Minute)
	found, err := agent.Discover(ctx)
	if err != nil {
		t.Fatalf("discovery: %v", err)
	}
	auditor := signInConsole(ctx, t, cfg, agent.Secrets, reader)
	person := signInConsole(ctx, t, cfg, agent.Secrets, subject)
	// The sign-in ticks the read scopes only, so no plan tool is open to it.
	done, err := agent.Authorize(ctx, found, mcpclient.SignIn{Browser: person.b, Persona: subject.Email, SessionName: "conformance burst"})
	if err != nil {
		t.Fatalf("sign-in: %v", err)
	}
	session, err := agent.Exchange(ctx, found, done, mcpclient.Version20250618)
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if err := session.Handshake(ctx); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	defer func() {
		if response, err := session.Revoke(ctx); err != nil || response.Status/100 != 2 {
			t.Errorf("revoking the burst session: %v %v", err, response)
		}
	}()

	const refused, burst = "access.agent_admin_refused", "derived.agent_admin_refusal_burst"
	// The refusal of a plan the person's role may not make: a tool the scopes do
	// not open answers 403 insufficient_scope, one they open answers the refusal
	// of the permission. Either is a refused call and raises the signal.
	// The refusal of a plan the person's role may not make: a tool the scopes do
	// not open answers 403 insufficient_scope, one they open answers the refusal
	// of the permission. Either is a refused call and raises the signal.
	refuse := func(count int) {
		for range count {
			reply, err := session.Post(ctx, "tools/call", map[string]any{
				"name": "plan_set_budget", "arguments": map[string]any{"project_id": "00000000-0000-4000-8000-000000000001", "monthly_limit": 1000.5},
			})
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case reply.Status == http.StatusForbidden && strings.Contains(reply.Header.Get("WWW-Authenticate"), "insufficient_scope"):
			case reply.Status == http.StatusOK && reply.Result != nil && reply.Result["isError"] == true:
			default:
				t.Fatalf("a budget plan of %s answered %d (%v), want a refusal", subject.Role, reply.Status, reply.Result)
			}
		}
	}
	waitForCount := func(signalType string, want int) {
		t.Helper()
		if err := waitFor(ctx, "the signals of type "+signalType, 90*time.Second, func() error {
			if got := signalsOf(ctx, t, auditor, signalType, burstClientID); got != want {
				return &countError{got: got, want: want}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	// The client is new to the stack, so its group starts empty.
	if got := signalsOf(ctx, t, auditor, burst, burstClientID) + signalsOf(ctx, t, auditor, refused, burstClientID); got != 0 {
		t.Fatalf("the burst client has %d signals before its first call", got)
	}
	refuse(9)
	waitForCount(refused, 9)
	if got := signalsOf(ctx, t, auditor, burst, burstClientID); got != 0 {
		t.Fatalf("nine refusals raised %d bursts, want none", got)
	}
	refuse(1)
	waitForCount(refused, 10)
	waitForCount(burst, 1)
	// More refusals in the same window raise no second burst.
	refuse(3)
	waitForCount(refused, 13)
	if got := signalsOf(ctx, t, auditor, burst, burstClientID); got != 1 {
		t.Fatalf("thirteen refusals raised %d bursts, want one", got)
	}
}

type countError struct{ got, want int }

func (e *countError) Error() string {
	return fmt.Sprintf("counted %d, want %d", e.got, e.want)
}
