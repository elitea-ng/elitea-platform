package plans_test

// The elicitation of apply_plan end to end (ADR-0064 sections 1 and 5; issue
// 3823): the MCP endpoint, the plan store and the state rows over PostgreSQL.

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/elicitation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// signedIn answers the person of a test bearer.
type signedIn map[string]auth.User

func (s signedIn) Authenticate(_ context.Context, token string) (auth.User, error) {
	user, ok := s[token]
	if !ok {
		return auth.User{}, auth.ErrCredentialRejected
	}
	return user, nil
}

type endpoint struct {
	h       *harness
	handler http.Handler
	tokens  signedIn
}

func (h *harness) endpoint() *endpoint {
	h.t.Helper()
	on := func(context.Context) bool { return true }
	runner := steprunner.New(steprunner.Config{
		Resolver: legacyrbac.NewPostgresResolver(h.pool), Audit: h.audit,
		Elevation:    func(context.Context, objectids.UserID, time.Time) (bool, error) { return h.elevated.Load(), nil },
		ReadsPerHour: func(context.Context) int { return 600 },
	})
	tools, err := adminmcp.NewTools(adminmcp.PlanVerbTools(adminmcp.PlanDeps{
		Runner: runner, Plans: h.svc, Writes: on, Elicitations: elicitation.Store{Pool: h.pool},
	})...)
	if err != nil {
		h.t.Fatal(err)
	}
	e := &endpoint{h: h, tokens: signedIn{}}
	e.handler = adminmcp.New(adminmcp.Config{
		PublicOrigin: "https://platform.test", Enabled: on, Authenticator: e.tokens, WritesEnabled: on, Tools: tools, Audit: h.audit,
		Admit: func(context.Context, nativeauth.ResourcePerson) error { return nil },
	})
	return e
}

// bearer signs a person in under a new access token.
func (e *endpoint) bearer(token string, p person) string {
	e.h.t.Helper()
	user, err := p.User()
	if err != nil {
		e.h.t.Fatal(err)
	}
	e.tokens[token] = user
	return token
}

type mcpAnswer struct {
	Result struct {
		Type          string                                     `json:"resultType"`
		State         string                                     `json:"requestState"`
		InputRequests map[string]struct{ Params map[string]any } `json:"inputRequests"`
		Structured    map[string]any                             `json:"structuredContent"`
	} `json:"result"`
	body string
}

func (e *endpoint) apply(token, plan string, retry map[string]any) mcpAnswer {
	e.h.t.Helper()
	return e.call("apply_plan", token, plan, retry)
}

func (e *endpoint) call(tool, token, plan string, retry map[string]any) mcpAnswer {
	e.h.t.Helper()
	params := map[string]any{
		"name": tool, "arguments": map[string]any{"plan_id": plan},
		"_meta": map[string]any{
			"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
			"io.modelcontextprotocol/clientCapabilities": map[string]any{"elicitation": map[string]any{"form": map[string]any{}, "url": map[string]any{}}},
		},
	}
	for key, value := range retry {
		params[key] = value
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params})
	r := httptest.NewRequest(http.MethodPost, nativeauth.AdminMCPPath, strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("MCP-Protocol-Version", "2026-07-28")
	r.Header.Set("Mcp-Method", "tools/call")
	r.Header.Set("Mcp-Name", tool)
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	answer := mcpAnswer{body: w.Body.String()}
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		e.h.t.Fatalf("%v: %s", err, w.Body.String())
	}
	return answer
}

func retry(state, plan, action string, content map[string]any) map[string]any {
	response := map[string]any{"action": action}
	if content != nil {
		response["content"] = content
	}
	return map[string]any{"requestState": state, "inputResponses": map[string]any{plan: response}}
}

func theForm(name string) map[string]any {
	return map[string]any{"target_name": name, "reason_code": maintenance.Code, "reason": maintenance.Text}
}

const stateInvalid = "admin_mcp.request_state_invalid"

func TestADangerousPlanIsConfirmedInAFormAndTheServerChecksTheName(t *testing.T) {
	h := newHarness(t)
	e := h.endpoint()
	p := h.newPerson(adminaccess.RoleLLMManager)
	token := e.bearer("one", p)
	plan := h.create(p, stepSpec{label: "a", dangerous: true})

	asked := e.apply(token, plan.ID, nil)
	if asked.Result.Type != "input_required" || asked.Result.InputRequests[plan.ID].Params["mode"] != "form" || asked.Result.State == "" {
		t.Fatal(asked.body)
	}
	wrong := e.apply(token, plan.ID, retry(asked.Result.State, plan.ID, "accept", theForm("Team Red")))
	if wrong.Result.Structured["code"] != "admin_mcp.plan_name_mismatch" || h.effects("a") != 0 ||
		!strings.Contains(h.signals.text(), plans.ReasonNameMismatch) {
		t.Fatalf("a wrong name: %s", wrong.body)
	}
	asked = e.apply(token, plan.ID, nil)
	noReason := theForm(targetName)
	delete(noReason, "reason_code")
	if got := e.apply(token, plan.ID, retry(asked.Result.State, plan.ID, "accept", noReason)); got.Result.Structured["code"] != adminaccess.CodeReasonRequired || h.effects("a") != 0 {
		t.Fatalf("no reason: %s", got.body)
	}
	asked = e.apply(token, plan.ID, nil)
	done := e.apply(token, plan.ID, retry(asked.Result.State, plan.ID, "accept", theForm(targetName)))
	if done.Result.Structured["state"] != "applied" || h.effects("a") != 1 {
		t.Fatal(done.body)
	}
	rows := h.audit.withPlan(plan.ID)
	if row := rows[len(rows)-1]; row.ReasonCode != maintenance.Code || row.Reason != maintenance.Text {
		t.Fatalf("the row of the step: %+v", row)
	}
	if n := h.scalar(`SELECT count(*) FROM elitea_auth.admin_elicitation_states`); n != 0 {
		t.Fatalf("%d states outlived their plan", n)
	}
}

func TestAnAccessPlanIsAppliedOnlyAfterItsPageRecordedTheConfirmation(t *testing.T) {
	h := newHarness(t)
	e := h.endpoint()
	p := h.newPerson(adminaccess.RoleLLMManager)
	token := e.bearer("one", p)
	plan := h.createWith(p, grantsAccess, stepSpec{label: "a"})

	asked := e.apply(token, plan.ID, nil)
	params := asked.Result.InputRequests[plan.ID].Params
	if params["mode"] != "url" || params["url"] != plan.ConsoleURL {
		t.Fatal(asked.body)
	}
	// `accept`, even with the content of a form, confirms nothing.
	again := e.apply(token, plan.ID, retry(asked.Result.State, plan.ID, "accept", theForm(targetName)))
	if again.Result.Type != "input_required" || h.confirmed(plan.ID) != 0 || h.effects("a") != 0 {
		t.Fatal(again.body)
	}
	if _, err := h.svc.Confirm(context.Background(), h.confirmation(p, plan)); err != nil {
		t.Fatal(err)
	}
	if done := e.apply(token, plan.ID, retry(again.Result.State, plan.ID, "accept", nil)); done.Result.Structured["state"] != "applied" || h.effects("a") != 1 {
		t.Fatal(done.body)
	}
}

func TestDeclineAndCancelRaiseTheSignal(t *testing.T) {
	h := newHarness(t)
	e := h.endpoint()
	p := h.newPerson(adminaccess.RoleLLMManager)
	token := e.bearer("one", p)
	plan := h.create(p, stepSpec{label: "a", dangerous: true})

	asked := e.apply(token, plan.ID, nil)
	cancelled := e.apply(token, plan.ID, retry(asked.Result.State, plan.ID, "cancel", nil))
	if h.signals.count(accesssignal.KindAgentAdminConfirmationDeclined) != 1 || h.state0(plan.ID) != "ready" {
		t.Fatalf("cancel: %s", cancelled.body)
	}
	declined := e.apply(token, plan.ID, retry(cancelled.Result.State, plan.ID, "decline", nil))
	if h.signals.count(accesssignal.KindAgentAdminConfirmationDeclined) != 2 || h.state0(plan.ID) != "discarded" ||
		declined.Result.Structured["state"] != "discarded" || h.effects("a") != 0 {
		t.Fatalf("decline: %s", declined.body)
	}
}

func TestAStateHoldsForItsPlanPersonClientAndTokenOnceAndForAWhile(t *testing.T) {
	h := newHarness(t)
	e := h.endpoint()
	p := h.newPerson(adminaccess.RoleLLMManager)
	token := e.bearer("one", p)
	plan := h.create(p, stepSpec{label: "a", dangerous: true})
	other := h.create(p, stepSpec{label: "b", dangerous: true})
	refused := func(name string, got mcpAnswer) {
		t.Helper()
		if got.Result.Structured["code"] != stateInvalid || h.effects("a")+h.effects("b") != 0 {
			t.Fatalf("%s: %s", name, got.body)
		}
	}
	state := e.apply(token, plan.ID, nil).Result.State
	accept := func(state string, id string) map[string]any { return retry(state, id, "accept", theForm(targetName)) }

	last := "A"
	if strings.HasSuffix(state, last) {
		last = "B"
	}
	refused("tampered", e.apply(token, plan.ID, accept(state[:len(state)-1]+last, plan.ID)))
	refused("another plan", e.apply(token, other.ID, accept(state, other.ID)))
	refused("another access token of the same grant", e.apply(e.bearer("two", p), plan.ID, accept(state, plan.ID)))

	// Each field of the row on its own, whatever the caller shows otherwise.
	store := elicitation.Store{Pool: h.pool}
	good := elicitation.Binding{
		PlanID: plan.ID, PersonID: p.UserID, ClientID: p.ClientID, TokenID: p.TokenID, AccessToken: elicitation.AccessTokenRef(token),
	}
	for name, change := range map[string]func(*elicitation.Binding){
		"plan":         func(b *elicitation.Binding) { b.PlanID = other.ID },
		"approval":     func(b *elicitation.Binding) { b.ApprovalID = "ap_1" },
		"person":       func(b *elicitation.Binding) { b.PersonID = objectids.UserIDFromTestNumber(987651) },
		"client":       func(b *elicitation.Binding) { b.ClientID = "another.client" },
		"grant":        func(b *elicitation.Binding) { b.TokenID += "1" },
		"access token": func(b *elicitation.Binding) { b.AccessToken = elicitation.AccessTokenRef("two") },
	} {
		b := good
		change(&b)
		if _, err := store.Answer(context.Background(), state, b, elicitation.Accept); err != elicitation.ErrInvalid {
			t.Errorf("another %s: %v", name, err)
		}
	}

	h.exec(`UPDATE elitea_auth.admin_elicitation_states SET expires_at = now() - interval '1 second'`)
	refused("expired", e.apply(token, plan.ID, accept(state, plan.ID)))

	state = e.apply(token, plan.ID, nil).Result.State
	if _, err := store.Answer(context.Background(), state, good, elicitation.Cancel); err != nil {
		t.Fatal(err)
	}
	refused("used twice", e.apply(token, plan.ID, accept(state, plan.ID)))
	if h.signals.count(accesssignal.KindAgentAdminConfirmationDeclined) != 0 {
		t.Error("a refused state raised the signal of a person who declined")
	}
	stored := h.text(`SELECT string_agg(s::text, ' ') FROM elitea_auth.admin_elicitation_states AS s`)
	if strings.Contains(stored, state) || strings.Contains(stored, fmt.Sprintf("%q", token)) {
		t.Error("the row holds the reference or the token")
	}
}
