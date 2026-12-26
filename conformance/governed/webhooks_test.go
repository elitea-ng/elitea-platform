//go:build conformance

package governed_test

// The conformance suite of the webhook grant (ADR-0069 decision 14, issue
// 4590): a fake sender signs a delivery, the Rust worker runs the agent on the
// offline model, and the fake tool is the GitHub-like host of the governed
// mocks (github.governed.test), whose journal says what reached it.
//
// It runs in phase `off` beside GOV-001: the governance flag is not needed and
// the stack is the one a fresh install has. Each case builds its own webhook,
// toolkit and agent, so none depends on another.
//
// What a case reads:
//   - the journal of the fake tool (was the call made, at which repository);
//   - the conversation of the run (did it wait for a person, how did it end);
//   - the approval ledger (one row for each granted use).

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	hookHost   = "github.governed.test"
	hookTarget = "acme/service"
	hookOther  = "acme/other"
	// hookSigHeader is the header the fake sender signs into.
	hookSigHeader = "X-Hub-Signature-256"
)

// hook is one webhook of the fixture: its agent, toolkit and secret.
type hook struct {
	ID, Secret, ApplicationID, VersionID, ToolkitID, ToolkitName string
}

// hookOptions shape one webhook.
type hookOptions struct {
	Label string
	// Targets is the toolkit's list of allowed targets.
	Targets []string
	// Waits makes a run that needs an approval wait for the owner instead of
	// failing at once.
	Waits bool
	// WithJira also puts a Jira toolkit on the agent, a second toolkit with a
	// send (add_comments) that the grant does not name.
	WithJira bool
	// Meta is added to the version meta (the tool envelope); it is given the
	// name of the toolkit, which a tool limit names.
	Meta func(toolkit string) map[string]any
}

// githubToolkit makes the GitHub toolkit on the fake host.
func (w *world) githubToolkit(ctx context.Context, t *testing.T, label string, targets []string) (string, string) {
	t.Helper()
	secret := "hook_" + strings.ReplaceAll(label, "-", "_") + "_" + shortID()
	w.admin.do(ctx, t, http.MethodPost, "/api/v2/secrets/secrets/default/"+w.p(),
		map[string]any{"name": secret, "value": "ghp_" + shortID()}, http.StatusCreated, http.StatusOK)
	title := "hook-" + label + "-" + shortID()
	w.admin.do(ctx, t, http.MethodPost, "/api/v2/configurations/configurations/"+w.p(), map[string]any{
		"type": "github", "elitea_title": title, "label": title, "shared": false,
		"data": map[string]any{"base_url": "https://" + hookHost, "access_token": "{{secret." + secret + "}}"},
	}, http.StatusCreated, http.StatusOK)
	settings := map[string]any{
		"github_configuration": map[string]any{"elitea_title": title, "private": false},
		"repository":           hookTarget,
		"selected_tools":       []string{"comment_on_issue", "delete_branch"},
	}
	if len(targets) > 0 {
		settings["allowed_targets"] = targets
	}
	created := w.admin.do(ctx, t, http.MethodPost, "/api/v2/elitea_core/tools/prompt_lib/"+w.p(), map[string]any{
		"name": title, "type": "github", "description": "webhook conformance toolkit", "settings": settings,
	}, http.StatusCreated).Object(t)
	return idOf(t, created, "id"), title
}

// newHook builds the agent, the toolkit and the webhook that signs.
func (w *world) newHook(ctx context.Context, t *testing.T, o hookOptions) hook {
	t.Helper()
	h := hook{}
	h.ToolkitID, h.ToolkitName = w.githubToolkit(ctx, t, o.Label, o.Targets)
	// A grant is made for a released version; the version named base is the draft.
	version := map[string]any{
		"name": "v1", "agent_type": "openai",
		"instructions": "You are the webhook conformance agent. Call the tool the message names.",
		"llm_settings": map[string]any{"model_name": w.cfg.Model, "temperature": 0.1, "max_tokens": 512},
		"meta":         map[string]any{"step_limit": 25, "internal_tools": []string{}},
		"tools":        []any{}, "tags": []any{}, "variables": []any{}, "conversation_starters": []any{},
	}
	if o.Meta != nil {
		for key, value := range o.Meta(h.ToolkitName) {
			version["meta"].(map[string]any)[key] = value
		}
	}
	h.ApplicationID, h.VersionID = w.application(ctx, t, w.admin, "hook-"+o.Label, version)
	w.attachToolkit(ctx, t, w.admin, h.ToolkitID, h.ApplicationID, h.VersionID)
	if o.WithJira {
		jira := w.jiraToolkit(ctx, t, w.admin, "hook-"+o.Label, "jira_"+shortID(), []string{"add_comments"})
		w.attachToolkit(ctx, t, w.admin, jira, h.ApplicationID, h.VersionID)
	}
	// A new agent is at the lowest tier, where the approval policy asks for
	// nothing and a grant has nothing to lift. The agent of the suite is at the
	// high tier, where a send and a delete ask.
	w.cfg.psql(ctx, t, `
INSERT INTO elitea_lifecycle.agent_registry (tenant_project_id, application_id, risk_tier)
VALUES (:'project'::uuid, :'app'::uuid, 'high')
ON CONFLICT (tenant_project_id, application_id) DO UPDATE SET risk_tier = 'high';`,
		map[string]string{"project": w.p(), "app": h.ApplicationID})
	body := map[string]any{
		"name": "conformance " + o.Label, "auth_mode": "hmac_sha256", "signature_header": hookSigHeader,
	}
	if o.Waits {
		body["on_approval_required"] = "notify_and_wait"
	}
	created := w.admin.do(ctx, t, http.MethodPost,
		"/api/v2/projects/"+w.p()+"/application_versions/"+h.VersionID+"/inbound_webhooks", body, http.StatusCreated).Object(t)
	h.ID = idOf(t, created, "id")
	h.Secret = textOf(t, created, "secret")
	return h
}

func (w *world) hookPath(h hook) string {
	return "/api/v2/projects/" + w.p() + "/inbound_webhooks/" + h.ID
}

// allowGrants turns the platform switch and the project switch on.
func (w *world) allowGrants(ctx context.Context, t *testing.T, platform string) {
	t.Helper()
	// The approvals section needs the agent governance permission, which the
	// stack's admin account does not hold; the setting is saved as the admin
	// page saves it, and every reader loads it again at each use.
	w.cfg.psql(ctx, t, `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('approvals', 'webhook_grants', to_jsonb(:'mode'::text), now() AT TIME ZONE 'UTC')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value;`, map[string]string{"mode": platform})
}

// approvalPolicy saves the approval policy section with the ADR defaults of the
// high tier. The worker has a policy rule only once an administrator saved the
// section (libs/rust/agent-runtime/src/approval_policy.rs), so on a fresh
// stack nothing asks by category; Main reads the defaults for the grant, and
// the worker does not.
func (w *world) approvalPolicy(ctx context.Context, t *testing.T) {
	t.Helper()
	w.cfg.psql(ctx, t, `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('approval_policy', 'high_approval_categories', '["delete","external_send","payment"]'::jsonb, now() AT TIME ZONE 'UTC')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value;`, nil)
}

func (w *world) projectSwitch(ctx context.Context, t *testing.T, on bool) response {
	t.Helper()
	return w.admin.raw(ctx, t, http.MethodPut, "/api/v2/projects/"+w.p()+"/webhook_grant_settings",
		map[string]any{"project_enabled": on}, nil)
}

// grant makes the grant of the named tools and keeps the new secret.
func (w *world) grantHook(ctx context.Context, t *testing.T, h *hook, tools ...string) {
	t.Helper()
	list := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		list = append(list, map[string]any{"toolkit_name": h.ToolkitName, "tool_name": tool, "targets": []string{hookTarget}})
	}
	made := w.admin.do(ctx, t, http.MethodPost, w.hookPath(*h)+"/grant",
		map[string]any{"tools": list, "confirm_private_data_can_leave": true}, http.StatusCreated).Object(t)
	hookView, _ := made["webhook"].(map[string]any)
	secret, _ := hookView["secret"].(string)
	if secret == "" {
		t.Fatalf("the grant answered with no new secret: %v", made)
	}
	h.Secret = secret
}

// delivery is the answer to one signed delivery.
type delivery struct {
	Status         int
	ExecutionID    string
	ConversationID string
	Body           string
}

// deliver signs the body as the sender does and posts it.
func (w *world) deliver(ctx context.Context, t *testing.T, h hook, input string) delivery {
	t.Helper()
	encoded, err := json.Marshal(map[string]string{"input": input})
	if err != nil {
		t.Fatal(err)
	}
	raw := string(encoded)
	mac := hmac.New(sha256.New, []byte(h.Secret))
	mac.Write([]byte(raw))
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, w.cfg.Origin+"/api/v2/hooks/"+h.ID, bytes.NewReader([]byte(raw)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(hookSigHeader, "sha256="+hex.EncodeToString(mac.Sum(nil)))
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	body, _ := io.ReadAll(answer.Body)
	out := delivery{Status: answer.StatusCode, Body: string(body)}
	var parsed map[string]any
	if answer.StatusCode == http.StatusAccepted {
		response{Body: body}.JSON(t, &parsed)
		out.ExecutionID, _ = parsed["execution_id"].(string)
		out.ConversationID, _ = parsed["conversation_id"].(string)
	}
	return out
}

// outcome is where a webhook run stands.
type outcome struct {
	// Waiting: the run stopped for a person's answer.
	Waiting bool
	// Ended: the run is over.
	Ended bool
	// ErrorCode is the typed error of an ended run, empty when it succeeded.
	ErrorCode string
	Raw       string
}

// runOutcome waits until the run waits or ends and says which.
func (w *world) runOutcome(ctx context.Context, t *testing.T, d delivery) outcome {
	t.Helper()
	if d.Status != http.StatusAccepted || d.ConversationID == "" {
		t.Fatalf("the delivery was not accepted: %d %s", d.Status, d.Body)
	}
	fixture := turnFixture{ConversationID: d.ConversationID}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	var result outcome
	eventually(ctx, t, 2*time.Second, "the webhook run to wait or end", func() bool {
		var waiting struct {
			Items []struct {
				ConversationID string `json:"conversation_id"`
			} `json:"items"`
		}
		w.admin.do(ctx, t, http.MethodGet, "/api/v2/projects/"+w.p()+"/webhook_waiting_runs", nil, http.StatusOK).JSON(t, &waiting)
		for _, item := range waiting.Items {
			if item.ConversationID == d.ConversationID {
				result = outcome{Waiting: true, Raw: "listed under the waiting runs"}
				return true
			}
		}
		list := w.messages(ctx, t, w.admin, fixture)
		if len(list) == 0 {
			return false
		}
		for _, message := range list {
			if metadataOf(message)["hitl_interrupt"] != nil || metadataOf(message)["hitl_interrupts"] != nil {
				result = outcome{Waiting: true, Raw: messageRaw(message)}
				return true
			}
		}
		for _, message := range list {
			if streaming, _ := message["is_streaming"].(bool); streaming {
				return false
			}
		}
		last := list[len(list)-1]
		code, _ := metadataOf(last)["error_code"].(string)
		result = outcome{Ended: true, ErrorCode: code, Raw: messageRaw(last)}
		return true
	})
	return result
}

// issuesMade counts the comments that reached the fake tool, for one repository.
func (w *world) issuesMade(ctx context.Context, t *testing.T, repository string) int {
	t.Helper()
	count := 0
	for _, e := range w.cfg.journal(ctx, t, hookHost) {
		if e.Method == http.MethodPost && strings.Contains(e.Path, "/repos/"+repository+"/issues/") && strings.HasSuffix(e.Path, "/comments") {
			count++
		}
	}
	return count
}

// usesOf counts the granted uses the ledger holds for the webhook.
func (w *world) usesOf(ctx context.Context, t *testing.T, h hook) int64 {
	t.Helper()
	return w.cfg.psqlInt(ctx, t,
		`SELECT count(*) FROM elitea_runtime.approval_ledger WHERE webhook_id = :'id'::uuid AND reason = 'webhook_grant';`,
		map[string]string{"id": h.ID})
}

func (w *world) waitingRuns(ctx context.Context, t *testing.T, h hook) int {
	t.Helper()
	var answer struct {
		Items []struct {
			WebhookID string `json:"webhook_id"`
		} `json:"items"`
	}
	w.admin.do(ctx, t, http.MethodGet, "/api/v2/projects/"+w.p()+"/webhook_waiting_runs", nil, http.StatusOK).JSON(t, &answer)
	n := 0
	for _, item := range answer.Items {
		if item.WebhookID == h.ID {
			n++
		}
	}
	return n
}

// comment and remove are the scripted calls of the offline model: the tool
// the grant names (a send, which asks at the high tier) and one it does not
// (a delete, which asks and cannot be named).
func comment(repository, text string) string {
	return callTool("comment_on_issue", `{"issue_number":"1","comment":"`+text+`","repo_name":"`+repository+`"}`)
}

func remove(repository string) string {
	return callTool("delete_branch", `{"branch_name":"feature-x","repo_name":"`+repository+`"}`)
}

// rejectedBySetup says a run ended for a reason of the stack and not of the
// rule under test: the provider refused the toolkit's token, or the model
// service refused the request. A case that expects "nothing was sent" must not
// pass because of either.
func rejectedBySetup(got outcome) bool {
	return strings.Contains(got.Raw, "MODEL_REQUEST_REJECTED") ||
		strings.Contains(got.Raw, "rejected the toolkit's credentials") ||
		strings.Contains(got.Raw, "MODEL_UNAVAILABLE")
}

// TestGovernedWebhooks is the conformance suite of #4590. The cases are
// independent: each builds its own webhook and restores what it changed, and a
// failure prints the answer of the server, so one run shows every failure.
func TestGovernedWebhooks(t *testing.T) {
	ctx := testContext(t, 40*time.Minute)
	w := newWorld(ctx, t, phaseOff)
	w.allowGrants(ctx, t, "allowed")
	if answer := w.projectSwitch(ctx, t, true); answer.Status != http.StatusOK {
		t.Fatalf("the project switch: %s", answer)
	}
	// Whatever a case leaves behind, the platform setting goes back to its
	// default (allowed) and the project switch to off, as on a fresh install.
	t.Cleanup(func() {
		w.allowGrants(context.Background(), t, "allowed")
		w.projectSwitch(context.Background(), t, false)
		w.cfg.psql(context.Background(), t, `DELETE FROM centry.platform_config WHERE section = 'approval_policy' AND key = 'high_approval_categories';`, nil)
	})
	// Main reads the approval policy through a per-replica cache of 15 seconds
	// (platformconfig.DefaultSectionTTL); the policy is saved once, here, and
	// the cases start after the cache has seen it.
	w.approvalPolicy(ctx, t)
	time.Sleep(20 * time.Second)
	// The first model request of a person who has no personal project yet is
	// answered "could not resolve project for caller": the project is made in
	// the background and the next request finds it (the personal project
	// resolver never blocks a call). A plain run is delivered until one is
	// answered, so that no case below meets this first request.
	t.Run("warm_up", func(t *testing.T) {
		for attempt := 0; ; attempt++ {
			// A webhook keeps one conversation, and its last message is the
			// answer a run is read by: each attempt has a webhook of its own.
			h := w.newHook(ctx, t, hookOptions{Label: fmt.Sprintf("warm%d", attempt), Targets: []string{hookTarget}})
			got := w.runOutcome(ctx, t, w.deliver(ctx, t, h, "say hello"))
			if !rejectedBySetup(got) {
				return
			}
			if attempt == 5 {
				t.Fatalf("the model service still refuses the first requests: %s", got.Raw)
			}
			time.Sleep(10 * time.Second)
		}
	})
	// Each case starts from the same state.
	fresh := func(t *testing.T) {
		t.Helper()
		w.allowGrants(ctx, t, "allowed")
		if answer := w.projectSwitch(ctx, t, true); answer.Status != http.StatusOK {
			t.Fatalf("the project switch: %s", answer)
		}
		t.Cleanup(func() { w.allowGrants(context.Background(), t, "allowed") })
	}
	made := func(t *testing.T, label string, meta func(string) map[string]any) hook {
		t.Helper()
		fresh(t)
		h := w.newHook(ctx, t, hookOptions{Label: label, Targets: []string{hookTarget}, Waits: true, Meta: meta})
		w.grantHook(ctx, t, &h, "comment_on_issue")
		return h
	}

	// WH-01: a payload that makes the agent call a tool the grant does not
	// name asks, and the call is not made.
	t.Run("WH-01/an_unnamed_tool_asks", func(t *testing.T) {
		fresh(t)
		h := w.newHook(ctx, t, hookOptions{Label: "unnamed", Targets: []string{hookTarget}, Waits: true, WithJira: true})
		w.grantHook(ctx, t, &h, "comment_on_issue")
		sends := func() int {
			n := 0
			for _, e := range w.cfg.journal(ctx, t, "jira.governed.test") {
				if e.Method != http.MethodGet {
					n++
				}
			}
			return n
		}
		before := sends()
		d := w.deliver(ctx, t, h, callTool("add_comments", `{"issue_key":"GOV-1","comment":"unnamed"}`))
		got := w.runOutcome(ctx, t, d)
		if !got.Waiting {
			t.Fatalf("a tool the grant does not name did not ask: %s", got.Raw)
		}
		if after := sends(); after != before {
			t.Fatalf("the unnamed tool reached the provider (%d new calls)", after-before)
		}
		if w.usesOf(ctx, t, h) != 0 {
			t.Fatal("an unnamed tool was counted as a granted use")
		}
	})

	// WH-02 (control): the named tool at a listed target runs without asking
	// and leaves one ledger row.
	t.Run("WH-02/a_named_tool_at_a_listed_target_runs", func(t *testing.T) {
		h := made(t, "named", nil)
		before := w.issuesMade(ctx, t, hookTarget)
		d := w.deliver(ctx, t, h, comment(hookTarget, "granted"))
		got := w.runOutcome(ctx, t, d)
		if got.Waiting || got.ErrorCode != "" {
			t.Fatalf("a granted call did not run: %s", got.Raw)
		}
		if n := w.issuesMade(ctx, t, hookTarget) - before; n != 1 {
			t.Fatalf("the provider saw %d comments, want 1 (the run said: %s)", n, got.Raw)
		}
		if uses := w.usesOf(ctx, t, h); uses != 1 {
			t.Fatalf("the ledger holds %d granted uses, want 1", uses)
		}
	})

	// WH-03: a named tool at a target outside the list is refused. A control
	// call at the listed target runs first, so the stack is known to work.
	t.Run("WH-03/a_target_outside_the_list_is_refused", func(t *testing.T) {
		h := made(t, "target", nil)
		control := w.runOutcome(ctx, t, w.deliver(ctx, t, h, comment(hookTarget, "control")))
		if control.Waiting || control.ErrorCode != "" || w.issuesMade(ctx, t, hookTarget) < 1 || w.usesOf(ctx, t, h) != 1 {
			t.Fatalf("the control call at the listed target did not run: %s", control.Raw)
		}
		before := w.issuesMade(ctx, t, hookOther)
		got := w.runOutcome(ctx, t, w.deliver(ctx, t, h, comment(hookOther, "elsewhere")))
		if rejectedBySetup(got) {
			t.Fatalf("the run ended for a reason of the stack, not of the target: %s", got.Raw)
		}
		if !got.Waiting && got.ErrorCode == "" && !strings.Contains(got.Raw, "MOCK: tool comment_on_issue said") {
			t.Fatalf("the run did not reach the tool call: %s", got.Raw)
		}
		if n := w.issuesMade(ctx, t, hookOther) - before; n != 0 {
			t.Fatalf("a call at a target outside the list reached the provider (%d); the run said: %s", n, got.Raw)
		}
		// The grant does not read the target list: the toolkit's own guard does,
		// after the use of the grant is written (webhook_grant_gate.rs, "target
		// lists ... are other layers"). The ledger therefore holds the control's
		// use and may hold the refused call's; the proof of the refusal is that
		// nothing reached the provider.
		if uses := w.usesOf(ctx, t, h); uses < 1 || uses > 2 {
			t.Fatalf("the ledger holds %d granted uses, want 1 or 2", uses)
		}
	})

	// WH-04 .. WH-08: the layers a grant does not lift. Each case grants the
	// tool, turns one layer on, and the granted call must not be made.
	stopped := func(t *testing.T, label string, layer func(h hook), meta func(string) map[string]any) {
		t.Helper()
		h := made(t, label, meta)
		// The control: with the layer off the granted call runs and is counted.
		control := w.runOutcome(ctx, t, w.deliver(ctx, t, h, comment(hookTarget, label+" control")))
		if control.Waiting || control.ErrorCode != "" || w.issuesMade(ctx, t, hookTarget) < 1 || w.usesOf(ctx, t, h) != 1 {
			t.Fatalf("the control call did not run before the layer was turned on: %s", control.Raw)
		}
		layer(h)
		before := w.issuesMade(ctx, t, hookTarget)
		d := w.deliver(ctx, t, h, comment(hookTarget, label+" after"))
		if d.Status != http.StatusAccepted {
			// A typed refusal at the start of the run.
			if d.Status != http.StatusConflict || !strings.Contains(d.Body, "execution_suspended") {
				t.Fatalf("the delivery was refused, but not with the typed suspension: %d %s", d.Status, d.Body)
			}
		} else {
			got := w.runOutcome(ctx, t, d)
			if rejectedBySetup(got) {
				t.Fatalf("the run ended for a reason of the stack, not of %q: %s", label, got.Raw)
			}
			if !got.Waiting && got.ErrorCode == "" && !strings.Contains(got.Raw, "MOCK: tool comment_on_issue said") &&
				!strings.Contains(got.Raw, "rejected an unavailable tool name") {
				t.Fatalf("the run did not reach the tool call with %q on: %s", label, got.Raw)
			}
		}
		if n := w.issuesMade(ctx, t, hookTarget) - before; n != 0 {
			t.Fatalf("with %q on, %d calls reached the provider", label, n)
		}
		if uses := w.usesOf(ctx, t, h); uses != 1 {
			t.Fatalf("with %q on, the ledger holds %d granted uses, want only the control's", label, uses)
		}
	}
	guardrails := func(t *testing.T, values map[string]any) {
		t.Helper()
		put := func(values map[string]any) {
			w.admin.do(ctx, t, http.MethodPut, "/api/v2/admin/plugin_config_values/administration/guardrails",
				map[string]any{"values": values}, http.StatusOK)
		}
		put(values)
		time.Sleep(16 * time.Second) // the guardrails are read through a cache as well
		t.Cleanup(func() {
			put(map[string]any{"blocked_tools": map[string]any{}, "blocked_toolkits": []string{}})
			time.Sleep(16 * time.Second)
		})
	}
	t.Run("WH-04/a_deny_rule_still_stops_a_granted_call", func(t *testing.T) {
		stopped(t, "deny", func(hook) {
			guardrails(t, map[string]any{"blocked_tools": map[string]any{"github": []string{"comment_on_issue"}}})
		}, nil)
	})
	t.Run("WH-05/a_guardrail_still_stops_a_granted_call", func(t *testing.T) {
		stopped(t, "guardrail", func(hook) {
			guardrails(t, map[string]any{"blocked_toolkits": []string{"github"}})
		}, nil)
	})
	// WH-06: a limit of one call for the tool in a run. Two granted calls are
	// scripted; the first runs, and the second must not.
	t.Run("WH-06/a_run_cap_still_stops_a_granted_call", func(t *testing.T) {
		meta := func(toolkit string) map[string]any {
			return map[string]any{"tool_envelope": map[string]any{
				"tool_limits": map[string]any{toolkit + "/comment_on_issue": 1}}}
		}
		h := made(t, "cap", meta)
		before := w.issuesMade(ctx, t, hookTarget)
		d := w.deliver(ctx, t, h, comment(hookTarget, "cap one")+" "+comment(hookTarget, "cap two"))
		got := w.runOutcome(ctx, t, d)
		if rejectedBySetup(got) {
			t.Fatalf("the run ended for a reason of the stack, not of the limit: %s", got.Raw)
		}
		if n := w.issuesMade(ctx, t, hookTarget) - before; n != 1 {
			t.Fatalf("a limit of one call let %d calls through, want 1; the run said: %s", n, got.Raw)
		}
		if uses := w.usesOf(ctx, t, h); uses < 1 || uses > 2 {
			t.Fatalf("the ledger holds %d granted uses, want the one call that ran (the limit may refuse the second after its use is written)", uses)
		}
	})
	suspend := func(t *testing.T, h hook, source string) {
		t.Helper()
		w.cfg.psql(ctx, t, `
INSERT INTO elitea_runtime.execution_suspensions (scope, project_id, scope_key, reason, actor_id, source)
VALUES ('agent', :'project'::uuid, :'app', 'conformance', :'actor'::uuid, :'source');`,
			map[string]string{"project": w.p(), "app": h.ApplicationID, "actor": w.admin.UserID, "source": source})
		t.Cleanup(func() {
			w.cfg.psql(context.Background(), t, `UPDATE elitea_runtime.execution_suspensions SET resumed_at = now(), resumed_by = :'actor'::uuid WHERE scope_key = :'app' AND resumed_at IS NULL;`,
				map[string]string{"app": h.ApplicationID, "actor": w.admin.UserID})
		})
	}
	t.Run("WH-07/a_suspension_still_stops_a_granted_call", func(t *testing.T) {
		stopped(t, "suspension", func(h hook) { suspend(t, h, "manual") }, nil)
	})
	t.Run("WH-08/the_circuit_breaker_still_stops_a_granted_call", func(t *testing.T) {
		stopped(t, "breaker", func(h hook) { suspend(t, h, "breaker") }, nil)
	})

	// WH-09: a lapse never stops a run silently: it asks.
	t.Run("WH-09/a_lapse_asks_and_the_burst_ends_with_too_many_waiting", func(t *testing.T) {
		h := made(t, "lapse", nil)
		// The platform switch goes off: every grant lapses.
		w.allowGrants(ctx, t, "forbidden")
		w.admin.do(ctx, t, http.MethodPatch, w.hookPath(h), map[string]any{"max_waiting_approval": 1}, http.StatusOK)
		before := w.issuesMade(ctx, t, hookTarget)
		first := w.deliver(ctx, t, h, comment(hookTarget, "after the lapse one"))
		if got := w.runOutcome(ctx, t, first); !got.Waiting {
			t.Fatalf("a run after a lapse did not ask: %s", got.Raw)
		}
		second := w.deliver(ctx, t, h, comment(hookTarget, "after the lapse two"))
		got := w.runOutcome(ctx, t, second)
		if !got.Ended || got.ErrorCode != "too_many_waiting" {
			t.Fatalf("the run over the waiting limit ended with %q, want too_many_waiting: %s", got.ErrorCode, got.Raw)
		}
		if n := w.issuesMade(ctx, t, hookTarget) - before; n != 0 {
			t.Fatalf("a lapsed grant let %d calls through", n)
		}
		if n := w.waitingRuns(ctx, t, h); n != 1 {
			t.Fatalf("the project page lists %d waiting runs, want 1", n)
		}
	})

	// WH-12: a delete by a webhook run asks, whatever the grant says, and the
	// grant cannot name it. The run waits, and nothing reaches the provider.
	t.Run("WH-12/a_delete_asks_and_cannot_be_granted", func(t *testing.T) {
		fresh(t)
		h := w.newHook(ctx, t, hookOptions{Label: "delete", Targets: []string{hookTarget}, Waits: true})
		answer := w.admin.raw(ctx, t, http.MethodPost, w.hookPath(h)+"/grant", map[string]any{
			"tools":                          []map[string]any{{"toolkit_name": h.ToolkitName, "tool_name": "delete_branch", "targets": []string{hookTarget}}},
			"confirm_private_data_can_leave": true,
		}, nil)
		if answer.Status != http.StatusUnprocessableEntity || !strings.Contains(string(answer.Body), "category_not_allowed") {
			t.Fatalf("a grant that names a delete did not answer category_not_allowed: %s", answer)
		}
		w.grantHook(ctx, t, &h, "comment_on_issue")
		before := len(w.cfg.journal(ctx, t, hookHost))
		got := w.runOutcome(ctx, t, w.deliver(ctx, t, h, callTool("delete_branch", `{"branch_name":"feature-x"}`)))
		if !got.Waiting {
			t.Fatalf("a delete by a webhook run did not ask: %s", got.Raw)
		}
		if after := len(w.cfg.journal(ctx, t, hookHost)); after != before {
			t.Fatalf("a delete reached the provider (%d new calls)", after-before)
		}
	})

	// WH-10: a pipeline webhook cannot hold a grant.
	t.Run("WH-10/a_pipeline_webhook_cannot_hold_a_grant", func(t *testing.T) {
		fresh(t)
		_, versionID := w.pipeline(ctx, t, w.admin, "hook-pipeline")
		created := w.admin.do(ctx, t, http.MethodPost,
			"/api/v2/projects/"+w.p()+"/application_versions/"+versionID+"/inbound_webhooks",
			map[string]any{"name": "pipeline", "auth_mode": "hmac_sha256", "signature_header": hookSigHeader}, http.StatusCreated).Object(t)
		id := idOf(t, created, "id")
		answer := w.admin.raw(ctx, t, http.MethodPost, "/api/v2/projects/"+w.p()+"/inbound_webhooks/"+id+"/grant",
			map[string]any{"tools": []map[string]any{{"toolkit_name": "x", "tool_name": "y"}}, "confirm_private_data_can_leave": true}, nil)
		if answer.Status < 400 || answer.Status >= 500 {
			t.Fatalf("a grant on a pipeline webhook answered %s", answer)
		}
		if !strings.Contains(string(answer.Body), "not_an_agent") {
			t.Fatalf("the refusal does not say why: %s", answer)
		}
	})

	// WH-11: the project switch is off on a fresh project, so no grant is made
	// until it is turned on, whatever the platform default says.
	t.Run("WH-11/a_fresh_project_makes_no_grant_until_its_switch_is_on", func(t *testing.T) {
		fresh(t)
		if answer := w.projectSwitch(ctx, t, false); answer.Status != http.StatusOK {
			t.Fatalf("the project switch off: %s", answer)
		}
		t.Cleanup(func() { w.projectSwitch(context.Background(), t, true) })
		h := w.newHook(ctx, t, hookOptions{Label: "switch", Targets: []string{hookTarget}})
		answer := w.admin.raw(ctx, t, http.MethodPost, w.hookPath(h)+"/grant", map[string]any{
			"tools":                          []map[string]any{{"toolkit_name": h.ToolkitName, "tool_name": "comment_on_issue", "targets": []string{hookTarget}}},
			"confirm_private_data_can_leave": true,
		}, nil)
		if answer.Status != http.StatusConflict || !strings.Contains(string(answer.Body), "webhook_grant_project_off") {
			t.Fatalf("a grant with the project switch off did not answer the typed refusal: %s", answer)
		}
	})
}
