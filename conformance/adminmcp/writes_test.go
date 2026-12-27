//go:build conformance

package adminmcp_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/conformance/adminmcp/mcpclient"
)

// The write journeys (ADR-0064, issue 3828): every built-in role that may do a
// thing does it through the plan tools, and every role that may not gets the
// refusal. What a role may do is read from the administration set whoami
// answers, against what the routes of each tool's steps ask (the action
// table), so the table below is the only place the suite names permissions.

// The plan tools of the journeys.
const (
	toolBudget   = "plan_set_budget"
	toolOnboard  = "plan_onboard_team"
	toolProvider = "plan_add_llm_provider"
)

// needs are the permissions a role must hold for the tool's plan to be
// admitted: the permission of the route of each step the journey's input makes.
var needs = map[string][]string{
	toolBudget:   {"models.admin.project_budgets.edit"},
	toolOnboard:  {"projects.projects.project.create", "projects.members.manage"},
	toolProvider: {"llm.catalogue.manage"},
}

// refusalCodes are the codes of a plan refused because the person may not do
// what its steps do.
var refusalCodes = []string{"admin.permission_not_held", "admin.scope_missing"}

var (
	planIDShape    = regexp.MustCompile(`^pl_[0-9a-f]{32}$`)
	requestIDShape = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// formAndURL is a client that shows forms and opens pages.
var formAndURL = map[string]any{"elicitation": map[string]any{"form": map[string]any{}, "url": map[string]any{}}}

/* ── the run ──────────────────────────────────────────────────────────────── */

// writes is what one run of the write journeys hands from person to person.
type writes struct {
	cfg     config
	agent   *mcpclient.Agent
	found   mcpclient.Discovery
	auditor *console
	nonce   string
	counter int
	// key is the value of the provider key the journeys enter. It is a
	// credential of this run: no answer, page or row may hold it.
	key string
	// project is the project the first onboarding made. Every budget journey
	// writes to it, so none of them touches a project another journey reads.
	project *projectFact
	// other is a live session of a second person, for the check that a plan of
	// one person cannot be applied by another.
	other *wsession
	// ran counts the journeys that reached their end, by name.
	ran map[string]int
	// elapsed is how long each person's journeys took.
	elapsed map[string]time.Duration
}

type projectFact struct{ ID, Name string }

func (w *writes) next() int {
	w.counter++
	return w.counter
}

func randomHex(t *testing.T, bytes int) string {
	t.Helper()
	buffer := make([]byte, bytes)
	if _, err := rand.Read(buffer); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(buffer)
}

func TestAdminMCPWrites(t *testing.T) {
	cfg := loadConfig(t)
	personas := cfg.loadPersonas(t)
	slices.SortStableFunc(personas, func(a, b persona) int {
		return boolRank(b.Role == "super_admin") - boolRank(a.Role == "super_admin")
	})
	if personas[0].Role != "super_admin" {
		t.Fatal("the personas fixture has no super_admin: nobody can make the shared project or read the Audit Trail")
	}
	agent := mcpclient.New(cfg.Origin, cfg.ClientID)
	w := &writes{
		cfg: cfg, agent: agent, nonce: randomHex(t, 4), key: "sk-e2e-conf-" + randomHex(t, 16),
		ran: map[string]int{}, elapsed: map[string]time.Duration{},
	}
	// The key is a credential of this run from the first line: every page and
	// every answer the suite reads is scanned for it.
	agent.Secrets.Add(w.key)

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

	started := time.Now()
	passed := map[string]bool{}
	for _, who := range personas {
		passed[who.Role] = t.Run(who.Role, func(t *testing.T) { w.person(t, who) })
	}
	t.Logf("the write journeys took %s", time.Since(started).Round(time.Second))
	for _, who := range personas {
		t.Logf("  %-22s %s", who.Role, w.elapsed[who.Role].Round(time.Millisecond))
		if !passed[who.Role] {
			t.Errorf("persona %s did not pass", who.Role)
		}
	}
	// The floor: the journeys that some role must have run to the end. A run
	// where nobody could do them proves nothing.
	for _, name := range []string{"onboard", "budget", "provider", "refusal", "explain_refusal", "stale", "second_apply", "other_person", "discard"} {
		if w.ran[name] == 0 {
			t.Errorf("no role ran the %s journey to its end", name)
		}
	}
	if w.other != nil {
		w.other.end(within(t, time.Minute), t)
	}
}

func (w *writes) person(t *testing.T, who persona) {
	began := time.Now()
	defer func() { w.elapsed[who.Role] += time.Since(began) }()
	ctx := within(t, 8*time.Minute)
	person := signInConsole(ctx, t, w.cfg, w.agent.Secrets, who)
	if who.Role == "super_admin" {
		w.auditor = person
	}
	if w.auditor == nil {
		t.Fatal("the reader of the Audit Trail and of the results is not signed in")
	}
	golden, _ := w.cfg.loadGolden(t, "role_"+who.Role)
	if len(golden.GrantedScopes) == 0 {
		// No scope an agent can use: the sign-in is stopped (the reads suite
		// holds that), and there is nothing to write with.
		return
	}
	for index, version := range versions {
		t.Run(version, func(t *testing.T) {
			ctx := within(t, 6*time.Minute)
			j := &wjourney{w: w, who: who, person: person, version: version, heavy: index == 0}
			j.run(ctx, t)
		})
	}
}

/* ── one session ──────────────────────────────────────────────────────────── */

// wsession is a signed-in session with what whoami said of the person.
type wsession struct {
	*mcpclient.Session
	userID string
	held   []string
	listed []string
}

func (s *wsession) end(ctx context.Context, t *testing.T) {
	t.Helper()
	response, err := s.Revoke(ctx)
	if err != nil || response.Status/100 != 2 {
		t.Errorf("revoking the session of the write journeys: %v %v", err, response)
	}
}

type wjourney struct {
	w       *writes
	who     persona
	person  *console
	version string
	// heavy runs the long budget sequence (stale, a second apply, a discard)
	// on the first version only: a person may apply a bounded number of plans
	// in an hour.
	heavy bool

	s *wsession
	// plans are the plans this session made, for the audit check.
	plans []madePlan
	// refused counts the refusals of this session, each explained.
	refused int
}

type madePlan struct {
	ID   string
	Tool string
	View planView
}

func (j *wjourney) name() string { return "conformance writes " + j.who.Role + " " + j.version }

func (j *wjourney) can(tool string) bool {
	for _, permission := range needs[tool] {
		if !slices.Contains(j.s.held, permission) {
			return false
		}
	}
	return true
}

func (j *wjourney) run(ctx context.Context, t *testing.T) {
	j.s = j.signIn(ctx, t)
	t.Run("onboard", func(t *testing.T) { j.onboard(ctx, t) })
	t.Run("budget", func(t *testing.T) { j.budget(ctx, t) })
	t.Run("provider", func(t *testing.T) { j.provider(ctx, t) })
	t.Run("refusals", func(t *testing.T) { j.refusals(ctx, t) })
	t.Run("audit", func(t *testing.T) { j.audit(ctx, t) })
	if j.who.Role == "super_admin" && j.version == mcpclient.Version20260728 {
		// This session stays until the end of the run: it is the other person
		// of every plan check.
		j.w.other = j.s
		return
	}
	j.s.end(ctx, t)
}

func (j *wjourney) signIn(ctx context.Context, t *testing.T) *wsession {
	t.Helper()
	w := j.w
	done, err := w.agent.Authorize(ctx, w.found, mcpclient.SignIn{
		Browser: j.person.b, Persona: j.who.Email, GrantAll: true, SessionName: j.name(),
	})
	if err != nil {
		t.Fatalf("sign-in: %v", err)
	}
	session, err := w.agent.Exchange(ctx, w.found, done, j.version)
	if err != nil {
		t.Fatalf("code exchange: %v", err)
	}
	// The person ticked every box: the session holds the read scopes of the
	// role's golden, and nothing the page did not offer.
	want, _ := w.cfg.loadGolden(t, "role_"+j.who.Role)
	for _, scope := range want.GrantedScopes {
		if !slices.Contains(session.Scopes, scope) {
			t.Fatalf("the session holds %v, which lacks %s of the golden", session.Scopes, scope)
		}
	}
	for _, scope := range session.Scopes {
		if !slices.Contains(done.Offered, scope) {
			t.Fatalf("the session holds %s, which the page did not offer (%v)", scope, done.Offered)
		}
	}
	if j.version == mcpclient.Version20260728 {
		session.Capabilities = formAndURL
	}
	if err := session.Handshake(ctx); err != nil {
		t.Fatalf("handshake on %s: %v", j.version, err)
	}
	live := &wsession{Session: session}
	who, err := session.CallTool(ctx, "whoami", nil)
	if err != nil || who.IsError {
		t.Fatalf("whoami: %v %v", err, who)
	}
	person, _ := who.Structured["person"].(map[string]any)
	live.userID, _ = person["user_id"].(string)
	live.held = stringList(who.Structured["administration_set"])
	if live.userID == "" || len(live.held) == 0 {
		t.Fatalf("whoami names no person or no administration set for %s", j.who.Role)
	}
	tools, err := session.ListTools(ctx)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	for _, tool := range tools {
		name, _ := tool["name"].(string)
		live.listed = append(live.listed, name)
	}
	for _, name := range []string{"apply_plan", "show_plan", "discard_plan", "explain_refusal"} {
		if !slices.Contains(live.listed, name) {
			t.Fatalf("the list of %s lacks %s with writes on: %v", j.who.Role, name, live.listed)
		}
	}
	return live
}

/* ── what a plan looks like ───────────────────────────────────────────────── */

type planView struct {
	PlanID      string `json:"plan_id"`
	State       string `json:"state"`
	Status      string `json:"status"`
	Tool        string `json:"tool"`
	Level       string `json:"level"`
	ConsoleOnly bool   `json:"console_only"`
	ConsoleURL  string `json:"console_url"`
	Outcome     string `json:"outcome"`
	OutcomeCode string `json:"outcome_code"`
	Message     string `json:"message"`
	Steps       []struct {
		Index  int    `json:"index"`
		Kind   string `json:"kind"`
		Danger string `json:"danger"`
		Status string `json:"status"`
	} `json:"steps"`
	Receipts []struct {
		Step     int    `json:"step"`
		Status   string `json:"status"`
		ID       string `json:"id"`
		AuditRef string `json:"audit_ref"`
	} `json:"receipts"`
	Slots []struct {
		Step  int    `json:"step"`
		Label string `json:"label"`
		Set   bool   `json:"set"`
		URL   string `json:"url"`
	} `json:"slots"`
}

func viewOfResult(t *testing.T, result *mcpclient.ToolResult) planView {
	t.Helper()
	var view planView
	encoded, err := json.Marshal(result.Structured)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &view); err != nil {
		t.Fatalf("a plan answer is not a plan: %v", err)
	}
	return view
}

// call calls a tool and fails the test on a transport error.
func (j *wjourney) call(ctx context.Context, t *testing.T, tool string, args map[string]any) *mcpclient.ToolResult {
	t.Helper()
	result, err := j.s.CallTool(ctx, tool, args)
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return result
}

// plan makes a plan and holds it to the shape every plan has.
func (j *wjourney) plan(ctx context.Context, t *testing.T, tool string, args map[string]any) planView {
	t.Helper()
	result := j.call(ctx, t, tool, args)
	if result.IsError || result.Input != nil {
		t.Fatalf("%s was not planned: %v", tool, result.Structured)
	}
	view := viewOfResult(t, result)
	if !planIDShape.MatchString(view.PlanID) || view.Tool != tool {
		t.Fatalf("%s answered plan %q of tool %q", tool, view.PlanID, view.Tool)
	}
	if want := j.w.cfg.Origin + "/admin/app/plans/" + view.PlanID; view.ConsoleURL != want {
		t.Fatalf("the plan names the page %q, want %q", view.ConsoleURL, want)
	}
	j.plans = append(j.plans, madePlan{ID: view.PlanID, Tool: tool, View: view})
	return view
}

func (j *wjourney) apply(ctx context.Context, t *testing.T, id string) *mcpclient.ToolResult {
	t.Helper()
	result := j.call(ctx, t, "apply_plan", map[string]any{"plan_id": id})
	// The receipts of a plan that ran are what the audit check looks the rows up by.
	if !result.IsError && result.Input == nil {
		if view := viewOfResult(t, result); view.State == "applied" {
			for i := range j.plans {
				if j.plans[i].ID == id {
					j.plans[i].View = view
				}
			}
		}
	}
	return result
}

func (j *wjourney) show(ctx context.Context, t *testing.T, id string) planView {
	t.Helper()
	result := j.call(ctx, t, "show_plan", map[string]any{"plan_id": id})
	if result.IsError {
		t.Fatalf("show_plan %s: %v", id, result.Structured)
	}
	return viewOfResult(t, result)
}

// failed expects a tool error with one of the codes.
func failed(t *testing.T, what string, result *mcpclient.ToolResult, codes ...string) {
	t.Helper()
	code, _ := result.Structured["code"].(string)
	if !result.IsError || !slices.Contains(codes, code) {
		t.Fatalf("%s: isError %v, code %q (answer %v), want one of %v", what, result.IsError, code, result.Structured, codes)
	}
}

// applied holds the answer of an apply that ran: every step committed, with
// the audit reference of its row.
func applied(t *testing.T, what string, result *mcpclient.ToolResult) planView {
	t.Helper()
	if result.IsError || result.Input != nil {
		t.Fatalf("%s did not apply: isError %v, input %v, answer %v", what, result.IsError, result.Input != nil, result.Structured)
	}
	view := viewOfResult(t, result)
	if view.State != "applied" {
		t.Fatalf("%s answered state %q (%s), want applied", what, view.State, view.Message)
	}
	if len(view.Receipts) == 0 || len(view.Receipts) != len(view.Steps) {
		t.Fatalf("%s: %d receipts for %d steps", what, len(view.Receipts), len(view.Steps))
	}
	for _, receipt := range view.Receipts {
		if receipt.Status != "committed" || receipt.AuditRef == "" {
			t.Fatalf("%s: step %d is %q with audit ref %q", what, receipt.Step, receipt.Status, receipt.AuditRef)
		}
	}
	return view
}

/* ── the console ──────────────────────────────────────────────────────────── */

var reasonHeaders = http.Header{
	"Elitea-Reason-Code": {"maintenance"},
	"Elitea-Reason":      {url.PathEscape("conformance run of the write journeys")},
}

// send is one request of the person's console session, scanned for credentials.
func (c *console) send(ctx context.Context, t *testing.T, method, path string, body any, header http.Header) (int, []byte) {
	t.Helper()
	response, err := c.api.Do(ctx, method, path, body, header)
	if err != nil {
		t.Fatalf("console %s %s: %v", method, strings.SplitN(path, "?", 2)[0], err)
	}
	if err := c.secrets.Scan("console "+method+" "+strings.SplitN(path, "?", 2)[0], response.Body); err != nil {
		t.Fatal(err)
	}
	return response.Status, response.Body
}

// planPage is the plan as its page reads it.
type planPage struct {
	ID           string `json:"id"`
	State        string `json:"state"`
	Decision     string `json:"decision"`
	Level        string `json:"level"`
	ConsoleOnly  bool   `json:"console_only"`
	Target       string `json:"target"`
	Client       string `json:"client"`
	Via          string `json:"via"`
	Digest       string `json:"digest"`
	OutcomeCode  string `json:"outcome_code"`
	Confirmation *struct {
		Method string `json:"method"`
	} `json:"confirmation"`
	Steps []struct {
		Index   int    `json:"index"`
		Kind    string `json:"kind"`
		Status  string `json:"status"`
		Created string `json:"created_id"`
	} `json:"steps"`
	Slots []struct {
		Step        int    `json:"step"`
		Filled      bool   `json:"filled"`
		Fingerprint string `json:"fingerprint"`
	} `json:"slots"`
}

func (c *console) planPage(ctx context.Context, t *testing.T, id string) planPage {
	t.Helper()
	status, body := c.send(ctx, t, http.MethodGet, "/api/v2/admin/plans/"+id, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("the page of plan %s answered %d: %s", id, status, body)
	}
	var page planPage
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("the page of plan %s: %v", id, err)
	}
	return page
}

// decide is a POST of the plan page: confirm or apply.
func (c *console) decide(ctx context.Context, t *testing.T, id, verb string, page planPage) planPage {
	t.Helper()
	status, body := c.send(ctx, t, http.MethodPost, "/api/v2/admin/plans/"+id+"/"+verb,
		map[string]string{"digest": page.Digest, "typed_name": page.Target}, reasonHeaders)
	if status != http.StatusOK {
		t.Fatalf("%s of plan %s answered %d: %s", verb, id, status, body)
	}
	var after planPage
	if err := json.Unmarshal(body, &after); err != nil {
		t.Fatalf("%s of plan %s: %v", verb, id, err)
	}
	return after
}

/* ── reading back what a plan did ─────────────────────────────────────────── */

type budgetListed struct {
	Rows []struct {
		ProjectID string `json:"project_id"`
		Name      string `json:"name"`
	} `json:"rows"`
}

// projectNamed finds a project by its exact name through the budget list of
// the administration: the id, "" when there is none.
func (w *writes) projectNamed(ctx context.Context, t *testing.T, name string) string {
	t.Helper()
	status, body := w.auditor.send(ctx, t, http.MethodGet,
		"/api/v2/elitea_core/project_budgets/administration?limit=50&search="+url.QueryEscape(name), nil, nil)
	if status != http.StatusOK {
		t.Fatalf("the budget list answered %d: %s", status, body)
	}
	var listed budgetListed
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatal(err)
	}
	for _, row := range listed.Rows {
		if row.Name == name {
			return row.ProjectID
		}
	}
	return ""
}

// budgetOf is the monthly limit stored for a project, NaN for none.
func (w *writes) budgetOf(ctx context.Context, t *testing.T, projectID string) float64 {
	t.Helper()
	status, body := w.auditor.send(ctx, t, http.MethodGet,
		"/api/v2/elitea_core/project_budget/administration/"+projectID+"/budget", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("the budget of project %s answered %d: %s", projectID, status, body)
	}
	var stored struct {
		MonthlyLimit *json.Number `json:"monthly_limit"`
	}
	if err := json.Unmarshal(body, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.MonthlyLimit == nil {
		return math.NaN()
	}
	value, err := stored.MonthlyLimit.Float64()
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func sameMoney(a, b float64) bool { return math.Abs(a-b) < 0.005 }

/* ── onboarding a team ────────────────────────────────────────────────────── */

// teamMembers are two people the stack already has, so the journey invites
// nobody new.
var teamMembers = []map[string]any{
	{"email": "e2e-member@autotest.local", "role": "viewer"},
	{"email": "e2e-viewer@autotest.local", "role": "editor"},
}

func (j *wjourney) onboard(ctx context.Context, t *testing.T) {
	w := j.w
	name := fmt.Sprintf("e2e-conf-%s-%s-%s", strings.ReplaceAll(j.who.Role, "_", "-"), j.version, w.nonce)
	args := map[string]any{"project_name": name, "members": teamMembers}
	if !j.can(toolOnboard) {
		j.mustBeRefused(ctx, t, toolOnboard, args)
		return
	}
	view := j.plan(ctx, t, toolOnboard, args)
	// A plan that adds people to a project grants access: the person confirms
	// it on its page, whoever the client is.
	if view.Level != "access" || view.State != "ready" || len(view.Steps) < 2 {
		t.Fatalf("the onboarding plan is level %q, state %q with %d steps, want access, ready, 2 or more", view.Level, view.State, len(view.Steps))
	}
	if id := w.projectNamed(ctx, t, name); id != "" {
		t.Fatalf("planning created project %s: a plan changes nothing", id)
	}
	j.waitsForThePage(ctx, t, view, name)

	page := j.person.planPage(ctx, t, view.PlanID)
	if page.State != "ready" || page.Decision != "confirm" || page.Level != "access" || !strings.Contains(page.Target, name) || page.Digest == "" {
		t.Fatalf("the page shows state %q, decision %q, level %q, target %q", page.State, page.Decision, page.Level, page.Target)
	}
	if page.Client != w.cfg.ClientID || page.Via != "mcp" {
		t.Fatalf("the page names client %q via %q, want %s via mcp", page.Client, page.Via, w.cfg.ClientID)
	}
	confirmed := j.person.decide(ctx, t, view.PlanID, "confirm", page)
	if confirmed.Confirmation == nil || confirmed.Confirmation.Method != "page" {
		t.Fatalf("the plan is not confirmed on the page after the person confirmed it: %+v", confirmed.Confirmation)
	}
	if id := w.projectNamed(ctx, t, name); id != "" {
		t.Fatalf("confirming created project %s: the client applies the plan, the page does not", id)
	}

	done := applied(t, "the onboarding", j.apply(ctx, t, view.PlanID))
	// The result: the project exists under its name, and the people are in it
	// with their roles.
	projectID := w.projectNamed(ctx, t, name)
	if projectID == "" {
		t.Fatalf("the onboarding applied and no project is named %s", name)
	}
	if done.Receipts[0].ID != "project:"+projectID {
		t.Fatalf("the receipt of the first step names %q, the project is project:%s", done.Receipts[0].ID, projectID)
	}
	members := j.membersOf(ctx, t, projectID)
	for _, want := range teamMembers {
		email, role := want["email"].(string), want["role"].(string)
		if roles, has := members[email]; !has || !slices.Contains(roles, role) {
			t.Fatalf("the project %s holds %v, want %s with role %s", name, members, email, role)
		}
	}
	w.ran["onboard"]++
	if w.project == nil {
		w.project = &projectFact{ID: projectID, Name: name}
	}
}

// waitsForThePage drives the first apply of a plan that needs its person, in the
// way the session's version has: a question on 2026-07-28, the link on the
// older. Nothing in it confirms the plan.
func (j *wjourney) waitsForThePage(ctx context.Context, t *testing.T, view planView, name string) {
	t.Helper()
	first := j.apply(ctx, t, view.PlanID)
	if j.version != mcpclient.Version20260728 {
		if first.IsError || first.Input != nil {
			t.Fatalf("apply_plan on %s answered %v (input %v), want the link", j.version, first.Structured, first.Input != nil)
		}
		link := viewOfResult(t, first)
		if link.Status != "confirmation_required" || link.ConsoleURL != view.ConsoleURL || link.State != "ready" {
			t.Fatalf("apply_plan answered status %q, state %q, page %q: want the link of a plan that waits for confirmation", link.Status, link.State, link.ConsoleURL)
		}
		return
	}
	// 2026-07-28 with a client that shows forms and opens pages: a plan that
	// grants access is asked on its page, never in a form.
	question := j.askedAbout(t, first, view)
	if question.Mode() != "url" || question.URL() != view.ConsoleURL {
		t.Fatalf("apply_plan asked mode %q at %q, want a url question at the page %s", question.Mode(), question.URL(), view.ConsoleURL)
	}
	// "accept" of a url question is the consent to open the page, not the
	// confirmation. A form answer with the right name and a reason, given to
	// that question, confirms nothing either.
	second, err := j.s.CallToolAfter(ctx, "apply_plan", map[string]any{"plan_id": view.PlanID}, mcpclient.Retry{
		State: first.Input.State, Answers: map[string]map[string]any{view.PlanID: {"action": "accept"}},
	})
	if err != nil {
		t.Fatalf("apply_plan after accepting the page: %v", err)
	}
	j.askedAbout(t, second, view)
	third, err := j.s.CallToolAfter(ctx, "apply_plan", map[string]any{"plan_id": view.PlanID}, mcpclient.Retry{
		State: second.Input.State, Answers: map[string]map[string]any{view.PlanID: {"action": "accept", "content": map[string]any{
			"target_name": name, "reason_code": "maintenance", "reason": "answered in a form",
		}}},
	})
	if err != nil {
		t.Fatalf("apply_plan after a form answer: %v", err)
	}
	j.askedAbout(t, third, view)
	if shown := j.show(ctx, t, view.PlanID); shown.State != "ready" {
		t.Fatalf("after the client answered the question and the form, the plan is %q, want ready and unconfirmed", shown.State)
	}
	if page := j.person.planPage(ctx, t, view.PlanID); page.Confirmation != nil || page.Decision != "confirm" {
		t.Fatalf("a client's answer confirmed the plan: confirmation %+v, decision %q", page.Confirmation, page.Decision)
	}
}

// askedAbout expects the answer to be the question about the plan.
func (j *wjourney) askedAbout(t *testing.T, result *mcpclient.ToolResult, view planView) mcpclient.InputRequest {
	t.Helper()
	if result.Input == nil || result.Input.State == "" {
		t.Fatalf("apply_plan did not ask the person (isError %v, answer %v)", result.IsError, result.Structured)
	}
	question, has := result.Input.Requests[view.PlanID]
	if !has || len(result.Input.Requests) != 1 {
		t.Fatalf("apply_plan asked %d questions, want one about %s", len(result.Input.Requests), view.PlanID)
	}
	return question
}

// membersOf reads the members of a project as the console lists them.
func (j *wjourney) membersOf(ctx context.Context, t *testing.T, projectID string) map[string][]string {
	t.Helper()
	status, body := j.w.auditor.send(ctx, t, http.MethodGet, "/api/v2/admin/users/administration/"+projectID+"?limit=100", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("the members of project %s answered %d: %s", projectID, status, body)
	}
	var listed struct {
		Rows []struct {
			Email string   `json:"email"`
			Roles []string `json:"roles"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatal(err)
	}
	members := map[string][]string{}
	for _, row := range listed.Rows {
		members[strings.ToLower(row.Email)] = row.Roles
	}
	return members
}

/* ── a budget ─────────────────────────────────────────────────────────────── */

func (j *wjourney) budget(ctx context.Context, t *testing.T) {
	w := j.w
	project := w.project
	if project == nil {
		project = &projectFact{ID: "00000000-0000-4000-8000-000000000001"}
	}
	limit := func() float64 { return float64(1000+7*w.next()) + 0.5 }
	if !j.can(toolBudget) {
		j.mustBeRefused(ctx, t, toolBudget, map[string]any{"project_id": project.ID, "monthly_limit": limit()})
		return
	}
	if w.project == nil {
		t.Fatal("no role made the shared project, so there is nothing to set a budget on")
	}
	plan := func(value float64) planView {
		view := j.plan(ctx, t, toolBudget, map[string]any{"project_id": project.ID, "monthly_limit": value})
		if view.Level != "none" || view.State != "ready" || len(view.Steps) != 1 {
			t.Fatalf("the budget plan is level %q, state %q, %d steps, want none, ready, 1", view.Level, view.State, len(view.Steps))
		}
		return view
	}
	before := w.budgetOf(ctx, t, project.ID)

	if j.heavy {
		first, second := limit(), limit()
		stale, current := plan(first), plan(second)
		if shown := j.show(ctx, t, current.PlanID); shown.State != "ready" {
			t.Fatalf("show_plan answers state %q for a plan nobody applied", shown.State)
		}
		j.otherPersonCannotApply(ctx, t, current.PlanID)
		if now := w.budgetOf(ctx, t, project.ID); !equalOrBothNaN(now, before) {
			t.Fatalf("another person's apply changed the budget from %v to %v", before, now)
		}
		done := applied(t, "the budget", j.apply(ctx, t, current.PlanID))
		if now := w.budgetOf(ctx, t, project.ID); !sameMoney(now, second) {
			t.Fatalf("the budget plan applied and the stored limit is %v, want %v", now, second)
		}
		w.ran["budget"]++

		// The plan made before the other change is stale now, and applies nothing.
		failed(t, "a plan after another change", j.apply(ctx, t, stale.PlanID), "admin_mcp.plan_stale", "admin_mcp.plan_changed")
		if now := w.budgetOf(ctx, t, project.ID); !sameMoney(now, second) {
			t.Fatalf("a stale plan changed the budget to %v", now)
		}
		w.ran["stale"]++

		// A plan that ran answers what it did and changes nothing: a later change
		// is not undone by applying the first plan again.
		third := limit()
		applied(t, "the second budget", j.apply(ctx, t, plan(third).PlanID))
		again := applied(t, "the second apply of a used plan", j.apply(ctx, t, current.PlanID))
		if len(again.Receipts) != len(done.Receipts) || again.Receipts[0].ID != done.Receipts[0].ID {
			t.Fatalf("the second apply answers other receipts than the first: %v and %v", again.Receipts, done.Receipts)
		}
		if now := w.budgetOf(ctx, t, project.ID); !sameMoney(now, third) {
			t.Fatalf("applying a used plan again changed the budget to %v, want %v", now, third)
		}
		w.ran["second_apply"]++

		// A discarded plan cannot be applied.
		doomed := plan(limit())
		discarded := j.call(ctx, t, "discard_plan", map[string]any{"plan_id": doomed.PlanID})
		if discarded.IsError || viewOfResult(t, discarded).State != "discarded" {
			t.Fatalf("discard_plan answered %v", discarded.Structured)
		}
		failed(t, "an apply of a discarded plan", j.apply(ctx, t, doomed.PlanID), "admin_mcp.plan_terminal")
		if now := w.budgetOf(ctx, t, project.ID); !sameMoney(now, third) {
			t.Fatalf("a discarded plan changed the budget to %v", now)
		}
		w.ran["discard"]++
		return
	}
	value := limit()
	view := plan(value)
	applied(t, "the budget", j.apply(ctx, t, view.PlanID))
	if now := w.budgetOf(ctx, t, project.ID); !sameMoney(now, value) {
		t.Fatalf("the budget plan applied and the stored limit is %v, want %v", now, value)
	}
	w.ran["budget"]++
}

func equalOrBothNaN(a, b float64) bool {
	return math.IsNaN(a) && math.IsNaN(b) || sameMoney(a, b)
}

// otherPersonCannotApply applies the plan with the session of another person.
func (j *wjourney) otherPersonCannotApply(ctx context.Context, t *testing.T, planID string) {
	t.Helper()
	other := j.w.other
	if other == nil || other.userID == j.s.userID {
		return
	}
	result, err := other.CallTool(ctx, "apply_plan", map[string]any{"plan_id": planID})
	if err != nil {
		t.Fatalf("another person's apply_plan: %v", err)
	}
	failed(t, "the apply of a plan by another person", result, "admin_mcp.plan_not_found", "admin_mcp.plan_other_client")
	j.w.ran["other_person"]++
}

/* ── a provider ───────────────────────────────────────────────────────────── */

// The provider of the journey points at an address no deployment serves: the
// stack runs no gateway and no model server, and nothing of the plan calls it.
const providerEndpoint = "http://autotest.invalid/v1"

func (j *wjourney) provider(ctx context.Context, t *testing.T) {
	w := j.w
	n := w.next()
	label := fmt.Sprintf("e2e-conf-%s-%s-%s", strings.ReplaceAll(j.who.Role, "_", "-"), j.version, w.nonce)
	model := fmt.Sprintf("e2e-conf-model-%s-%d", w.nonce, n)
	args := map[string]any{
		"name": label, "provider_type": "open_ai", "api_base": providerEndpoint,
		"models": []map[string]any{{
			"title": model, "name": model, "kind": "llm", "context_window": 8192, "max_output_tokens": 1024,
			"input_price_per_1m_tokens": 1.25, "output_price_per_1m_tokens": 2.5,
		}},
	}
	if !j.can(toolProvider) {
		j.mustBeRefused(ctx, t, toolProvider, args)
		return
	}
	view := j.plan(ctx, t, toolProvider, args)
	if view.Level != "critical" || view.State != "pending_slots" || len(view.Slots) != 1 || view.Slots[0].Set {
		t.Fatalf("the provider plan is level %q, state %q with slots %+v, want critical, pending_slots, one empty slot", view.Level, view.State, view.Slots)
	}
	slot := view.Slots[0]
	if want := w.cfg.Origin + "/admin/app/plans/" + view.PlanID + "/slots/" + strconv.Itoa(slot.Step); slot.URL != want {
		t.Fatalf("the slot is at %q, want %q", slot.URL, want)
	}
	if got := w.providerNamed(ctx, t, label); got != nil {
		t.Fatal("planning created the provider")
	}

	// The key is not in the plan, and apply_plan sends the person to the page of
	// its slot: by a question on 2026-07-28, by the link on the older version.
	first := j.apply(ctx, t, view.PlanID)
	if j.version == mcpclient.Version20260728 {
		question := j.askedAbout(t, first, view)
		if question.Mode() != "url" || question.URL() != slot.URL {
			t.Fatalf("apply_plan asked mode %q at %q, want a url question at the slot %s", question.Mode(), question.URL(), slot.URL)
		}
	} else {
		link := viewOfResult(t, first)
		if first.IsError || link.Status != "value_required" || len(link.Slots) != 1 || link.Slots[0].URL != slot.URL {
			t.Fatalf("apply_plan answered %v, want the link of the slot", first.Structured)
		}
	}

	// The person enters the key on the slot page. Nothing the page answers holds it.
	slotPath := fmt.Sprintf("/api/v2/admin/plans/%s/slots/%d", view.PlanID, slot.Step)
	if status, body := j.person.send(ctx, t, http.MethodGet, slotPath, nil, nil); status != http.StatusOK {
		t.Fatalf("the slot page answered %d: %s", status, body)
	}
	if status, body := j.person.send(ctx, t, http.MethodPut, slotPath, map[string]string{"secret": w.key}, nil); status != http.StatusOK {
		t.Fatalf("entering the key answered %d: %s", status, body)
	}
	page := j.person.planPage(ctx, t, view.PlanID)
	if page.State != "ready" || len(page.Slots) != 1 || !page.Slots[0].Filled || page.Slots[0].Fingerprint == "" {
		t.Fatalf("after the key was entered the plan is %q with slots %+v, want ready with a filled slot and its fingerprint", page.State, page.Slots)
	}
	if page.Level != "critical" || page.Decision != "apply" {
		t.Fatalf("the page of a critical plan offers %q at level %q, want apply at critical", page.Decision, page.Level)
	}

	// No call of a client applies a critical plan: the answer is the page.
	waiting := j.apply(ctx, t, view.PlanID)
	if waiting.Input != nil {
		if question := j.askedAbout(t, waiting, view); question.Mode() != "url" || question.URL() != view.ConsoleURL {
			t.Fatalf("apply_plan of a critical plan asked mode %q at %q, want the page %s", question.Mode(), question.URL(), view.ConsoleURL)
		}
	} else if link := viewOfResult(t, waiting); waiting.IsError || link.Status != "confirmation_required" || link.State != "ready" {
		t.Fatalf("apply_plan of a critical plan answered %v, want the page", waiting.Structured)
	}
	if got := w.providerNamed(ctx, t, label); got != nil {
		t.Fatal("a client's apply_plan created the provider of a critical plan")
	}

	// The person applies it in the console.
	after := j.person.decide(ctx, t, view.PlanID, "apply", page)
	if after.State != "applied" {
		t.Fatalf("the console apply left the plan %q (%s)", after.State, after.OutcomeCode)
	}
	shown := j.show(ctx, t, view.PlanID)
	if shown.State != "applied" || len(shown.Receipts) != len(shown.Steps) {
		t.Fatalf("show_plan answers state %q with %d receipts for %d steps", shown.State, len(shown.Receipts), len(shown.Steps))
	}
	for _, receipt := range shown.Receipts {
		if receipt.Status != "committed" || receipt.AuditRef == "" {
			t.Fatalf("step %d of the provider plan is %q", receipt.Step, receipt.Status)
		}
	}
	j.plans[len(j.plans)-1].View = shown

	// The result: the provider with its address and a sealed key, its model, and
	// the prices of the model.
	provider := w.providerNamed(ctx, t, label)
	if provider == nil {
		t.Fatalf("the provider plan applied and no provider is named %s", label)
	}
	if provider.Type != "open_ai" || provider.Endpoint != providerEndpoint {
		t.Fatalf("the provider is type %q at %q, want open_ai at %s", provider.Type, provider.Endpoint, providerEndpoint)
	}
	if !slices.ContainsFunc(provider.Secrets, func(s providerSecret) bool { return s.Set && s.Sealed }) {
		t.Fatalf("the provider holds no sealed key: %+v", provider.Secrets)
	}
	stored := w.modelNamed(ctx, t, model)
	if stored == nil || stored.ModelName != model || stored.CredentialName != label || stored.Type != "llm_model" {
		t.Fatalf("the model %s is stored as %+v, want an llm of provider %s", model, stored, label)
	}
	input, output := w.pricesOf(ctx, t, model)
	if input == nil || output == nil || !sameMoney(*input, 1.25) || !sameMoney(*output, 2.5) {
		t.Fatalf("the prices of %s are %v and %v, want 1.25 and 2.5", model, input, output)
	}
	w.ran["provider"]++
}

type providerSecret struct {
	Field  string `json:"field"`
	Set    bool   `json:"set"`
	Sealed bool   `json:"sealed"`
}

type providerFact struct {
	Name     string           `json:"elitea_title"`
	Type     string           `json:"type"`
	Endpoint string           `json:"endpoint"`
	Secrets  []providerSecret `json:"secrets"`
}

func (w *writes) providerNamed(ctx context.Context, t *testing.T, name string) *providerFact {
	t.Helper()
	status, body := w.auditor.send(ctx, t, http.MethodGet, "/api/v2/admin/gateway/providers", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("the provider list answered %d: %s", status, body)
	}
	var listed struct {
		Items []providerFact `json:"items"`
	}
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatal(err)
	}
	for i := range listed.Items {
		if listed.Items[i].Name == name {
			return &listed.Items[i]
		}
	}
	return nil
}

type modelFact struct {
	Name           string `json:"elitea_title"`
	ModelName      string `json:"model_name"`
	Type           string `json:"type"`
	CredentialName string `json:"credential_name"`
}

func (w *writes) modelNamed(ctx context.Context, t *testing.T, title string) *modelFact {
	t.Helper()
	status, body := w.auditor.send(ctx, t, http.MethodGet, "/api/v2/admin/gateway/platform_models", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("the platform model list answered %d: %s", status, body)
	}
	var listed struct {
		Items []modelFact `json:"items"`
	}
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatal(err)
	}
	for i := range listed.Items {
		if listed.Items[i].Name == title {
			return &listed.Items[i]
		}
	}
	return nil
}

// pricesOf is the stored input and output price per million tokens of a model.
func (w *writes) pricesOf(ctx context.Context, t *testing.T, model string) (input, output *float64) {
	t.Helper()
	status, body := w.auditor.send(ctx, t, http.MethodGet, "/api/v2/admin/gateway/models?limit=50&q="+url.QueryEscape(model), nil, nil)
	if status != http.StatusOK {
		t.Fatalf("the model catalogue answered %d: %s", status, body)
	}
	var listed struct {
		Items []struct {
			ModelName string   `json:"model_name"`
			Input     *float64 `json:"input_cost_per_1m_tokens"`
			Output    *float64 `json:"output_cost_per_1m_tokens"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatal(err)
	}
	for _, item := range listed.Items {
		if item.ModelName == model {
			return item.Input, item.Output
		}
	}
	return nil, nil
}

/* ── refusals ─────────────────────────────────────────────────────────────── */

// mustBeRefused calls a plan tool the role may not use. The list the role was
// offered is what predicts the refusal: a tool the scopes do not open answers
// 403 insufficient_scope, one they open answers the refusal of the permission,
// and explain_refusal then says why.
func (j *wjourney) mustBeRefused(ctx context.Context, t *testing.T, tool string, args map[string]any) {
	t.Helper()
	if !slices.Contains(j.s.listed, tool) {
		reply, err := j.s.Post(ctx, "tools/call", map[string]any{"name": tool, "arguments": args})
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		if reply.Status != http.StatusForbidden || !strings.Contains(reply.Header.Get("WWW-Authenticate"), "insufficient_scope") {
			t.Fatalf("%s is not in the list of %s and answered %d, want 403 insufficient_scope", tool, j.who.Role, reply.Status)
		}
		j.refused++
		j.w.ran["refusal"]++
		return
	}
	result := j.call(ctx, t, tool, args)
	failed(t, tool+" by a role that does not hold "+strings.Join(needs[tool], ", "), result, refusalCodes...)
	code, _ := result.Structured["code"].(string)
	requestID, _ := result.Structured["request_id"].(string)
	if !requestIDShape.MatchString(requestID) {
		t.Fatalf("the refusal of %s names the request id %q: explain_refusal has nothing to take", tool, requestID)
	}
	j.refused++
	j.w.ran["refusal"]++
	// The refusal explains itself. Its row is written by the recorder, so the
	// first answers may find none.
	var explained map[string]any
	err := waitFor(ctx, "the refusal of "+tool+" in the audit row explain_refusal reads", 30*time.Second, func() error {
		answer := j.call(ctx, t, "explain_refusal", map[string]any{"request_id": requestID})
		if answer.IsError {
			return fmt.Errorf("explain_refusal answered %v", answer.Structured["code"])
		}
		explained = answer.Structured
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if explained["refused"] != true || explained["code"] != code || explained["request_id"] != requestID {
		t.Fatalf("explain_refusal answered %v for the refusal %s of %s", explained, code, tool)
	}
	allow, _ := explained["what_would_allow"].(map[string]any)
	if code == "admin.permission_not_held" {
		permissions := stringList(allow["permissions"])
		if !slices.Contains(permissions, needs[tool][0]) && !slices.ContainsFunc(needs[tool], func(p string) bool { return slices.Contains(permissions, p) }) {
			t.Fatalf("explain_refusal names permissions %v, none of them one of %v that the plan asks", permissions, needs[tool])
		}
	}
	j.w.ran["explain_refusal"]++
}

func (j *wjourney) refusals(ctx context.Context, t *testing.T) {
	t.Helper()
	// Every tool a role cannot use was called in its own journey and refused:
	// the count of refusals is the count of tools the role does not hold.
	cannot := 0
	for _, tool := range []string{toolBudget, toolOnboard, toolProvider} {
		if !j.can(tool) {
			cannot++
		}
	}
	if j.refused != cannot {
		t.Fatalf("the role %s cannot use %d plan tools and was refused %d times", j.who.Role, cannot, j.refused)
	}
}

/* ── the audit rows of the plans ──────────────────────────────────────────── */

// audit holds the Audit Trail to every plan this session made: the rows of the
// plan carry the way in, the client and the plan, and each step that ran has
// its own row, found by the reference its receipt names.
func (j *wjourney) audit(ctx context.Context, t *testing.T) {
	t.Helper()
	if len(j.plans) == 0 {
		return
	}
	client := j.w.cfg.ClientID
	err := waitFor(ctx, "the rows of the plans in the Audit Trail", 45*time.Second, func() error {
		page := j.w.auditor.agentRows(ctx, t, j.s.userID)
		for _, made := range j.plans {
			var mine []auditRow
			for _, row := range page.Rows {
				if row.PlanID != nil && *row.PlanID == made.ID {
					mine = append(mine, row)
				}
			}
			if !slices.ContainsFunc(mine, func(row auditRow) bool { return row.Tool != nil && *row.Tool == made.Tool }) {
				return fmt.Errorf("no row of plan %s made by tool %s (%d rows carry the plan)", made.ID, made.Tool, len(mine))
			}
			for _, row := range mine {
				if row.Via == nil || *row.Via != "mcp" || row.MCPClient == nil || *row.MCPClient != client {
					return fmt.Errorf("a row of plan %s has via %v and client %v, want mcp and %s", made.ID, deref(row.Via), deref(row.MCPClient), client)
				}
			}
			for _, receipt := range made.View.Receipts {
				if receipt.Status != "committed" {
					continue
				}
				if !slices.ContainsFunc(mine, func(row auditRow) bool { return row.TraceID != nil && *row.TraceID == receipt.AuditRef }) {
					return fmt.Errorf("step %d of plan %s ran and no row of the plan has the trace %s its receipt names", receipt.Step, made.ID, receipt.AuditRef)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func deref(value *string) string {
	if value == nil {
		return "<none>"
	}
	return *value
}
