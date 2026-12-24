package llmproxy

// ADR-0058 E7.5 (#2685): the gateway copies the step reference of the
// envelope that holds a finding into the signal's locator, with the range in
// that envelope's neutralised inner text; a finding outside every envelope
// has no step.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/policy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

const (
	stepA      = "11111111-1111-4111-8111-111111111111:outputs"
	stepB      = "22222222-2222-4222-8222-222222222222:outputs"
	stepNeedle = "STEP-NEEDLE-7731"
)

// stepEnvelope is what the worker writes for a tool result with a stored
// step: the content's delimiters neutralised.
func stepEnvelope(step, inner string) string {
	return `<untrusted source="fetch" step="` + step + `">` + "\n" + inner + "\n</untrusted>"
}

// The second result's stored content holds a delimiter before the needle;
// the worker wrote its '<' as "&lt;", 3 bytes more than the stored text.
var (
	firstInner  = `{"page":"nothing here"}`
	secondInner = `{"page":"&lt;untrusted x> then ` + stepNeedle + ` and ` + guardTestSecret + `"}`
)

func stepRow() policy.Row {
	return guardRow("steps", map[string]any{
		"stage": "input",
		"detectors": []any{
			map[string]any{"name": "needle", "type": "regex", "action": "flag", "terms": []any{stepNeedle}, "content": "all"},
			map[string]any{"name": "secret", "type": "secrets", "action": "flag", "content": "all"},
		},
	})
}

func quoteJSON(t *testing.T, s string) string {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func stepDialects(t *testing.T, user string) []trustDialect {
	first, second := quoteJSON(t, stepEnvelope(stepA, firstInner)), quoteJSON(t, stepEnvelope(stepB, secondInner))
	u := quoteJSON(t, user)
	return []trustDialect{
		{"chat", "/llm/v1/chat/completions", func(h *Handler) http.HandlerFunc { return h.Chat }, `{"model":"openai/gpt-4o","messages":[
			{"role":"user","content":` + u + `},
			{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"fetch","arguments":"{}"}},{"id":"c2","type":"function","function":{"name":"fetch","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"c1","content":` + first + `},
			{"role":"tool","tool_call_id":"c2","content":` + second + `}]}`},
		{"messages", "/llm/v1/messages", func(h *Handler) http.HandlerFunc { return h.Messages }, `{"model":"anthropic/claude-3-5-sonnet","max_tokens":10,"messages":[
			{"role":"user","content":` + u + `},
			{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"fetch","input":{}},{"type":"tool_use","id":"t2","name":"fetch","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":` + first + `},{"type":"tool_result","tool_use_id":"t2","content":` + second + `}]}]}`},
	}
}

func serveSteps(t *testing.T, d trustDialect) ([]guardrail.Part, []guardrail.Verdict) {
	t.Helper()
	router := &trackingRouter{}
	router.chatResp = &schemas.BifrostChatResponse{ID: "ok"}
	router.respResp = &schemas.BifrostResponsesResponse{ID: strPtr("resp-1")}
	h := newTestHandler(router, nil, trustSecret,
		WithBudgetGate(allowingGate(), &fakeCostEstimator{}),
		WithEgressPolicy(fakeEgressPolicy{allow: true, privateNetwork: true}),
		WithGovernancePolicy(fixedPolicy{snapshotOf(t, stepRow())}, nil, nil))
	var parts []guardrail.Part
	h.observeInputParts = func(p []guardrail.Part) { parts = p }
	req := guardPost(d.path, d.body)
	SignIdentityHeadersWithAssembler(req.Header, trustSecret, "42", "00000000-0000-0000-0000-000000000007", "", "exec-1", "worker")
	_, verdicts := serveLogged(t, d.serve(h), req)
	if parts == nil {
		t.Fatal("the input stage did not run")
	}
	return parts, verdicts
}

func TestLocatorCarriesTheStepOfTheEnvelopeWithTheFinding(t *testing.T) {
	for _, d := range stepDialects(t, "summarise the two pages") {
		t.Run(d.name, func(t *testing.T) {
			parts, verdicts := serveSteps(t, d)
			second := -1
			for i, p := range parts {
				if p.Kind == guardrail.PartToolResult && p.Header != nil && p.Header.Step == stepB {
					second = i
				}
			}
			if second < 0 {
				t.Fatalf("no tool-result part with the second step: %+v", parts)
			}
			for name, needle := range map[string]string{"needle": stepNeedle, "secret": guardTestSecret} {
				v := verdictOf(t, verdicts, name)
				if v == nil || v.Locator == nil {
					t.Fatalf("%s verdict = %+v", name, v)
				}
				// The range is in the neutralised inner text, never past it.
				start := strings.Index(secondInner, needle)
				want := guardrail.Locator{Part: second, Start: start, End: start + len(needle), Step: stepB}
				if *v.Locator != want || v.Locator.End > len(secondInner) {
					t.Fatalf("%s locator = %+v, want %+v", name, *v.Locator, want)
				}
				wire := signalLocator(*v.Locator)
				if wire == nil || *wire != (signalpub.Locator{PartIndex: second, Start: start, End: start + len(needle), Step: stepB}) {
					t.Fatalf("%s wire locator = %+v", name, wire)
				}
				raw, err := json.Marshal(wire)
				if err != nil || strings.Contains(string(raw), needle[:8]) {
					t.Fatalf("%s wire locator %s, %v", name, raw, err)
				}
			}
		})
	}
}

func TestAFindingOutsideEveryEnvelopeHasNoStep(t *testing.T) {
	for _, d := range stepDialects(t, "my own "+stepNeedle+" text") {
		t.Run(d.name, func(t *testing.T) {
			parts, verdicts := serveSteps(t, d)
			v := verdictOf(t, verdicts, "needle")
			if v == nil || v.Locator == nil {
				t.Fatalf("needle verdict = %+v", v)
			}
			if v.Locator.Step != "" || parts[v.Locator.Part].Kind != guardrail.PartUserTurn {
				t.Fatalf("locator = %+v in part %+v", *v.Locator, parts[v.Locator.Part])
			}
			if wire := signalLocator(*v.Locator); wire == nil || wire.Step != "" {
				t.Fatalf("wire locator = %+v", wire)
			}
		})
	}
}

// TestALocatorWithAnInvalidStepIsDropped: a step the wire cannot carry
// takes the inner range with it.
func TestALocatorWithAnInvalidStepIsDropped(t *testing.T) {
	if got := signalLocator(guardrail.Locator{Part: 1, Start: 2, End: 3, Step: "bad step"}); got != nil {
		t.Fatalf("locator = %+v", got)
	}
}
